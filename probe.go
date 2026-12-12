package clash

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"hash/fnv"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Absent marks a function that does not exist (or has another signature) in
// one of the four versions.
const Absent = "<absent>"

// ProbeSpec is one function to exercise with generated inputs.
type ProbeSpec struct {
	Key     string
	Pkg     string
	PkgName string
	Name    string
	Sig     string
	Calls   []string // one Go call expression per input, identical in every version
	Inputs  []string // human-readable argument lists, parallel to Calls
	nres    int
	types   []string // named types the call depends on (must match per version)

	Lang       string // "go" or "ts"
	File       string // TS: repo-relative module path
	Export     string // TS: export name
	Seeded     int    // inputs that came from call-site seeding (they come first)
	CondSeeded int    // inputs that came from condition seeding (next)

	// Go methods. Each call gets a receiver of type *RecvType, built the way
	// feedback-directed test generators build objects (Randoop, Pacheco et
	// al., ICSE 2007): the zero value, a generated literal, or the result of
	// one of the package's own constructors. After the call the probe also
	// records the receiver's State fields, so methods that only change
	// their receiver can be compared too.
	RecvType string
	Recvs    []string // receiver expression per call, parallel to Calls

	// Observation is limited to what all four versions have: for each
	// struct type of the package, the fields every version declares. A
	// field a branch adds or removes is a change of shape, not behaviour.
	ImportPath string
	Shared     map[string][]string
	State      []string // receiver fields to record ("*" = the whole value)
	Deps       []string // constructors the receivers call: signatures must match
}

// rk is the key a probe's results are stored under.
// group is the unit probes are run in together: a Go package, or all of
// the TypeScript (one Node process).
func (p *ProbeSpec) group() string {
	if p.Lang == "ts" {
		return "ts"
	}
	return "go:" + p.Pkg
}

func (p *ProbeSpec) rk() string {
	if p.Lang == "ts" {
		return p.Key
	}
	if p.RecvType != "" {
		return p.RecvType + "." + p.Name
	}
	return p.Name
}

var basicTypes = map[string]bool{
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"float32": true, "float64": true, "string": true, "bool": true, "byte": true, "rune": true,
}

// gen builds Go literals for parameter types, seeded with literals found in
// the package itself (country codes, coupon names, thresholds…), which is
// what makes random probes reach interesting branches.
type gen struct {
	rnd     *rand.Rand
	code    *Code
	pkg     string
	strs    []string
	ints    []int64
	floats  []float64
	usedTys map[string]bool
}

func (g *gen) unsupported(t ast.Expr) bool { _, ok := g.lit(t, 0); return !ok }

func (g *gen) basic(name string) string {
	switch name {
	case "string":
		pool := append([]string{"", "a", "x", "hello world", "  padded  ", "UPPER", "ünïcødé", "123", "a,b,c"}, g.strs...)
		return strconv.Quote(pool[g.rnd.Intn(len(pool))])
	case "bool":
		return strconv.FormatBool(g.rnd.Intn(2) == 0)
	case "float32", "float64":
		pool := append([]float64{0, 1, -1, 0.5, 2.5, 9.99, 19.99, 100, 1e6, -0.01}, g.floats...)
		v := pool[g.rnd.Intn(len(pool))]
		if g.rnd.Intn(3) == 0 {
			v = float64(g.rnd.Intn(20000))/100 - 20
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	default: // integers
		unsigned := strings.HasPrefix(name, "u") || name == "byte"
		pool := append([]int64{0, 1, 2, 3, 5, 10, 99, 100, 101, 999, 1000, 4999, 5000, 5001, -1, -100}, g.ints...)
		v := pool[g.rnd.Intn(len(pool))]
		if g.rnd.Intn(3) == 0 {
			v = int64(g.rnd.Intn(20000)) - 1000
		}
		if unsigned && v < 0 {
			v = -v
		}
		if name == "int8" || name == "uint8" || name == "byte" {
			v %= 100
		}
		return strconv.FormatInt(v, 10)
	}
}

// lit returns a literal of type t, or false if t is not supported.
func (g *gen) lit(t ast.Expr, depth int) (string, bool) {
	if depth > 3 {
		return "", false
	}
	switch t := t.(type) {
	case *ast.Ident:
		if basicTypes[t.Name] {
			return g.basic(t.Name), true
		}
		s := g.code.Symbols[g.pkg+"."+t.Name]
		if s == nil || s.Type == nil || s.Type.TypeParams != nil {
			return "", false
		}
		g.usedTys[s.Key] = true
		switch u := s.Type.Type.(type) {
		case *ast.Ident:
			if !basicTypes[u.Name] {
				return "", false
			}
			return t.Name + "(" + g.basic(u.Name) + ")", true
		case *ast.StructType:
			var parts []string
			for _, f := range u.Fields.List {
				for _, n := range f.Names {
					v, ok := g.lit(f.Type, depth+1)
					if !ok {
						return "", false
					}
					parts = append(parts, n.Name+": "+v)
				}
				if len(f.Names) == 0 {
					return "", false // embedded field
				}
			}
			return t.Name + "{" + strings.Join(parts, ", ") + "}", true
		case *ast.ArrayType, *ast.MapType:
			inner, ok := g.lit(u, depth+1)
			if !ok {
				return "", false
			}
			return t.Name + "(" + inner + ")", true
		}
		return "", false
	case *ast.ArrayType:
		if t.Len != nil {
			return "", false
		}
		et := exprString(t.Elt)
		n := g.rnd.Intn(4)
		if depth > 0 {
			n = g.rnd.Intn(3)
		}
		var items []string
		for i := 0; i < n; i++ {
			v, ok := g.lit(t.Elt, depth+1)
			if !ok {
				return "", false
			}
			items = append(items, v)
		}
		if _, ok := g.lit(t.Elt, depth+1); !ok {
			return "", false
		}
		return "[]" + et + "{" + strings.Join(items, ", ") + "}", true
	case *ast.MapType:
		kt, vt := exprString(t.Key), exprString(t.Value)
		var items []string
		for i := 0; i < g.rnd.Intn(3); i++ {
			k, ok1 := g.lit(t.Key, depth+1)
			v, ok2 := g.lit(t.Value, depth+1)
			if !ok1 || !ok2 {
				return "", false
			}
			items = append(items, k+": "+v)
		}
		if _, ok := g.lit(t.Key, depth+1); !ok {
			return "", false
		}
		if _, ok := g.lit(t.Value, depth+1); !ok {
			return "", false
		}
		return "map[" + kt + "]" + vt + "{" + strings.Join(items, ", ") + "}", true
	}
	return "", false
}

func exprString(e ast.Expr) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, token.NewFileSet(), e)
	return b.String()
}

// resultsOK counts a function's results and rejects those whose values
// cannot be compared across runs (funcs and channels). Pointers and
// interfaces are printed by value, deeply, so they are fine.
func resultsOK(ft *ast.FuncType) (int, bool) {
	if ft.Results == nil {
		return 0, true
	}
	n := 0
	for _, f := range ft.Results.List {
		switch f.Type.(type) {
		case *ast.FuncType, *ast.ChanType:
			return 0, false
		}
		k := len(f.Names)
		if k == 0 {
			k = 1
		}
		n += k
	}
	return n, true
}

// packageLiterals collects string and number literals from a package's
// source files in a module checkout.
func packageLiterals(dir, pkg string) (strs []string, ints []int64, floats []float64) {
	seenS, seenI, seenF := map[string]bool{}, map[int64]bool{}, map[float64]bool{}
	files, _ := filepath.Glob(filepath.Join(dir, pkg, "*.go"))
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		ast.Inspect(af, func(n ast.Node) bool {
			if _, ok := n.(*ast.ImportSpec); ok {
				return false
			}
			bl, ok := n.(*ast.BasicLit)
			if !ok {
				return true
			}
			switch bl.Kind {
			case token.STRING:
				if s, err := strconv.Unquote(bl.Value); err == nil && len(s) < 40 && !seenS[s] {
					seenS[s] = true
					strs = append(strs, s)
				}
			case token.INT:
				if v, err := strconv.ParseInt(bl.Value, 0, 64); err == nil {
					for _, x := range []int64{v, v - 1, v + 1} {
						if !seenI[x] {
							seenI[x] = true
							ints = append(ints, x)
						}
					}
				}
			case token.FLOAT:
				if v, err := strconv.ParseFloat(bl.Value, 64); err == nil && !seenF[v] {
					seenF[v] = true
					floats = append(floats, v)
				}
			}
			return true
		})
	}
	sort.Strings(strs)
	sort.Slice(ints, func(i, j int) bool { return ints[i] < ints[j] })
	sort.Float64s(floats)
	return
}

// underlying names the basic type behind a parameter type ("int" for a
// type Cents int), or the type's own text.
func (g *gen) underlying(t ast.Expr) string {
	if id, ok := t.(*ast.Ident); ok && !basicTypes[id.Name] {
		if s := g.code.Symbols[g.pkg+"."+id.Name]; s != nil && s.Type != nil {
			if u, ok := s.Type.Type.(*ast.Ident); ok && basicTypes[u.Name] {
				return u.Name
			}
		}
	}
	return exprString(t)
}

// receiver is one way to build a method's receiver: new() returns a Go
// expression of type *T and a description for witnesses ("" for zero).
type receiver struct {
	dep  string // constructor symbol key, if any
	make func() (expr, show string)
}

// ctorForm reports how a function returns a T, if it is a constructor of T:
// "*T", "T", "*T,error" or "T,error".
func ctorForm(s *Symbol, t string) string {
	if s.Kind != "func" || s.Decl.Type.TypeParams != nil || s.Decl.Type.Results == nil {
		return ""
	}
	var res []string
	for _, f := range s.Decl.Type.Results.List {
		n := len(f.Names)
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			switch e := exprString(f.Type); e {
			case t:
				res = append(res, "T")
			case "*" + t:
				res = append(res, "*T")
			default:
				res = append(res, e)
			}
		}
	}
	switch f := strings.Join(res, ","); f {
	case "*T", "T", "*T,error", "T,error":
		return f
	}
	return ""
}

// receivers lists ways to build a T: its zero value, the package's
// constructors (functions returning T or *T, optionally with an error,
// whose arguments can be generated), and a generated literal when there is
// no constructor and T is declared the same in every version (a literal
// of a changed struct would not compile everywhere).
func (g *gen) receivers(t string, literalOK bool) []receiver {
	out := []receiver{{make: func() (string, string) { return "new(" + t + ")", "" }}}
	var keys []string
	for k, s := range g.code.Symbols {
		if s.Pkg == g.pkg && ctorForm(s, t) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := g.code.Symbols[k]
		var params []ast.Expr
		ok := true
		for _, f := range s.Decl.Type.Params.List {
			if _, isVar := f.Type.(*ast.Ellipsis); isVar {
				continue // a variadic tail may be left empty
			}
			n := len(f.Names)
			if n == 0 {
				n = 1
			}
			for i := 0; i < n; i++ {
				if g.unsupported(f.Type) {
					ok = false
				}
				params = append(params, f.Type)
			}
		}
		if !ok {
			continue
		}
		form, name := ctorForm(s, t), s.Name
		out = append(out, receiver{dep: k, make: func() (string, string) {
			var args []string
			for _, p := range params {
				v, _ := g.lit(p, 1)
				args = append(args, v)
			}
			call := name + "(" + strings.Join(args, ", ") + ")"
			switch form {
			case "T":
				return "func() *" + t + " { v := " + call + "; return &v }()", call
			case "*T,error":
				return "func() *" + t + " { v, _ := " + call + "; return v }()", call
			case "T,error":
				return "func() *" + t + " { v, _ := " + call + "; return &v }()", call
			}
			return call, call
		}})
		if len(out) >= 4 {
			break
		}
	}
	if len(out) == 1 && literalOK {
		saved := map[string]bool{}
		for k := range g.usedTys {
			saved[k] = true
		}
		if _, ok := g.lit(&ast.Ident{Name: t}, 0); ok {
			out = append(out, receiver{make: func() (string, string) {
				v, _ := g.lit(&ast.Ident{Name: t}, 0)
				return "func() *" + t + " { v := " + v + "; return &v }()", v
			}})
		} else {
			g.usedTys = saved
		}
	}
	return out
}

// BuildProbe prepares inputs for one function of the merged code, or
// returns nil if the function cannot be probed automatically.
func BuildProbe(merged *Code, key string, cfg ProbeConfig) *ProbeSpec {
	n := cfg.Inputs
	s := merged.Symbols[key]
	if s == nil || (s.Kind != "func" && s.Kind != "method") || s.Decl.Type.TypeParams != nil || s.Name == "main" || s.Name == "init" {
		return nil
	}
	nres, ok := resultsOK(s.Decl.Type)
	if !ok || (nres == 0 && s.Kind == "func") {
		return nil // nothing to observe
	}
	recvT := ""
	if s.Kind == "method" {
		rt := s.Decl.Recv.List[0].Type
		if st, ok := rt.(*ast.StarExpr); ok {
			rt = st.X
		}
		id, ok := rt.(*ast.Ident)
		if !ok {
			return nil // generic receiver
		}
		if ts := merged.Symbols[s.Pkg+"."+id.Name]; ts == nil || ts.Type == nil || ts.Type.TypeParams != nil {
			return nil
		}
		recvT = id.Name
	}
	h := fnv.New64a()
	h.Write([]byte(key))
	g := &gen{rnd: rand.New(rand.NewSource(int64(h.Sum64()) ^ cfg.Seed)), code: merged, pkg: s.Pkg, usedTys: map[string]bool{}}
	if cfg.Literals {
		for _, d := range cfg.Dirs {
			ss, ii, ff := packageLiterals(d, s.Pkg)
			g.strs = append(g.strs, ss...)
			g.ints = append(g.ints, ii...)
			g.floats = append(g.floats, ff...)
		}
	}
	var params []ast.Expr
	variadic := false
	for _, f := range s.Decl.Type.Params.List {
		t := f.Type
		if el, ok := t.(*ast.Ellipsis); ok {
			t, variadic = &ast.ArrayType{Elt: el.Elt}, true
		}
		k := len(f.Names)
		if k == 0 {
			k = 1
		}
		for i := 0; i < k; i++ {
			if g.unsupported(t) {
				return nil
			}
			params = append(params, t)
		}
	}
	p := &ProbeSpec{Key: key, Pkg: s.Pkg, PkgName: s.PkgName, Name: s.Name, Sig: s.Signature(), nres: nres, Lang: "go", RecvType: recvT,
		ImportPath: merged.Module}
	if s.Pkg != "." {
		p.ImportPath = merged.Module + "/" + s.Pkg
	}
	var recvs []receiver
	if recvT != "" {
		recvs = g.receivers(recvT, cfg.Stable == nil || cfg.Stable(s.Pkg+"."+recvT))
		for _, r := range recvs {
			if r.dep != "" {
				p.Deps = append(p.Deps, r.dep)
			}
		}
	}
	seen := map[string]bool{}
	addCall := func(args []string) {
		a := strings.Join(args, ", ")
		recv := ""
		if recvT != "" {
			var show string
			recv, show = recvs[len(p.Calls)%len(recvs)].make()
			if show != "" {
				a = "on " + show + ": " + a
			}
		}
		if seen[recv+"\x00"+a] {
			return
		}
		seen[recv+"\x00"+a] = true
		call := s.Name + "(" + strings.Join(args, ", ")
		if variadic {
			call += "..."
		}
		p.Calls = append(p.Calls, call+")")
		p.Inputs = append(p.Inputs, a)
		if recvT != "" {
			p.Recvs = append(p.Recvs, recv)
		}
	}
	var observed [][]string
	if cfg.CallSites && !variadic {
		observed = goCallSites(cfg.Dirs, merged.Module, s.Pkg, s.Name, params, recvT != "")
		for _, args := range seedInputs(observed, len(params), n, g.rnd) {
			addCall(args)
		}
		p.Seeded = len(p.Calls)
	}
	if cfg.Conditions && !variadic {
		vals := conditionValues(cfg.Codes, key, params, g.underlying)
		before := len(p.Calls)
		// A parameter no condition constrains takes the values real calls
		// pass for it, when there are any.
		pools := make([][]string, len(params))
		for _, args := range observed {
			if len(args) == len(params) {
				for i, a := range args {
					pools[i] = append(pools[i], a)
				}
			}
		}
		fill := func(i int) string {
			if len(pools[i]) > 0 {
				return pools[i][g.rnd.Intn(len(pools[i]))]
			}
			v, _ := g.lit(params[i], 0)
			return v
		}
		for _, args := range combine(vals, n/4, g.rnd, fill) {
			addCall(args)
		}
		p.CondSeeded = len(p.Calls) - before
	}
	for tries := 0; len(p.Calls) < n && tries < n*6; tries++ {
		var args []string
		for _, t := range params {
			v, _ := g.lit(t, 0)
			args = append(args, v)
		}
		addCall(args)
	}
	sort.Strings(p.Deps)
	// Named parameter types must match across versions for any input.
	for _, t := range params {
		if id, ok := t.(*ast.Ident); ok && merged.Symbols[s.Pkg+"."+id.Name] != nil {
			g.usedTys[s.Pkg+"."+id.Name] = true
		}
	}
	p.types = sortedSet(g.usedTys)
	return p
}

// compat dispatches the per-language compatibility check.
func (p *ProbeSpec) compat(c, merged *Code) bool {
	if p.Lang == "ts" {
		return p.compatibleTS(c, merged)
	}
	return p.compatible(c, merged)
}

// compatible reports whether a probe compiles against a given version: the
// function must exist with the same signature and every named type the
// inputs use must be unchanged.
func (p *ProbeSpec) compatible(c *Code, merged *Code) bool {
	s := c.Symbols[p.Key]
	if s == nil || (s.Kind != "func" && s.Kind != "method") || s.Signature() != p.Sig {
		return false
	}
	if p.RecvType != "" && c.Symbols[p.Pkg+"."+p.RecvType] == nil {
		return false
	}
	for _, d := range p.Deps {
		a, b := c.Symbols[d], merged.Symbols[d]
		if a == nil || b == nil || a.Signature() != b.Signature() {
			return false
		}
	}
	for _, t := range p.types {
		a, b := c.Symbols[t], merged.Symbols[t]
		if a == nil || b == nil || a.Hash != b.Hash {
			return false
		}
	}
	return true
}

func probeFile(pkgName string, probes []*ProbeSpec) []byte {
	b, _ := probeFileLines(pkgName, probes)
	return b
}

// probeFileLines also reports which probe each generated line belongs to,
// so a compile error can be traced to the probe that caused it.
func probeFileLines(pkgName string, probes []*ProbeSpec) ([]byte, map[int]int) {
	owner := map[int]int{}
	var b, table strings.Builder
	// Imports and helpers carry a clash prefix so they cannot collide with
	// the package's own names, and the file avoids language features newer
	// than Go 1.13 so it compiles in modules that declare an old version.
	// Each call is its own small top-level function: the Go compiler's cost
	// grows faster than linearly with the size of one function, and a test
	// holding every call as a closure took minutes to compile.
	fmt.Fprintf(&b, "package %s\n\n%s", pkgName, probeHeader)
	line := strings.Count(b.String(), "\n") + 1
	for pi, p := range probes {
		vars := make([]string, p.nres)
		shows := make([]string, p.nres)
		for i := range vars {
			vars[i] = fmt.Sprintf("clashV%d", i)
			shows[i] = fmt.Sprintf("clashShow(clashV%d)", i)
		}
		if p.RecvType != "" && len(p.State) > 0 {
			q := make([]string, len(p.State))
			for i, f := range p.State {
				q[i] = strconv.Quote(f)
			}
			shows = append(shows, fmt.Sprintf(`"state " + clashState(clashRecv, []string{%s})`, strings.Join(q, ", ")))
		}
		if len(shows) == 0 {
			continue // nothing to observe
		}
		for i, c := range p.Calls {
			call := c
			pre := ""
			if p.RecvType != "" {
				pre = "clashRecv := " + p.Recvs[i] + "; "
				call = "clashRecv." + c
			}
			assign := call + "; "
			if p.nres > 0 {
				assign = strings.Join(vars, ", ") + " := " + call + "; "
			}
			fn := fmt.Sprintf("clashC%d_%d", pi, i)
			ln := fmt.Sprintf("func %s() string { %s%sreturn %s }\n", fn, pre, assign, strings.Join(shows, ` + " | " + `))
			for k := strings.Count(ln, "\n"); k > 0; k-- {
				owner[line] = pi
				line++
			}
			b.WriteString(ln)
			fmt.Fprintf(&table, "\t{%q, %d, %s},\n", p.rk(), i, fn)
		}
	}
	fmt.Fprintf(&b, "\nvar clashPkg = %q\n\nvar clashShared = map[string][]string{\n", probes[0].ImportPath)
	for _, t := range sortedKeys(probes[0].Shared) {
		q := make([]string, len(probes[0].Shared[t]))
		for i, f := range probes[0].Shared[t] {
			q[i] = strconv.Quote(f)
		}
		fmt.Fprintf(&b, "\t%q: {%s},\n", t, strings.Join(q, ", "))
	}
	b.WriteString("}\n")
	b.WriteString("\nvar clashCalls = []clashCall{\n")
	b.WriteString(table.String())
	b.WriteString("}\n")
	b.WriteString(probeHelpers)
	return []byte(b.String()), owner
}

const probeHeader = `import (
	clashfnv "hash/fnv"
	clashfmt "fmt"
	clashioutil "io/ioutil"
	clashtime "time"
	clashos "os"
	clashreflect "reflect"
	clashsort "sort"
	clashstrconv "strconv"
	clashstrings "strings"
	clashtesting "testing"
)

type clashCall struct {
	fn   string
	i    int
	call func() string
}

`

// probeRunner calls every probe with a one-second limit. A function that
// times out twice is not called again: its remaining inputs record
// "timeout".
const probeRunner = `
func TestClashProbe(t *clashtesting.T) {
	clashOut, err := clashos.OpenFile(clashos.Getenv("CLASH_OUT"), clashos.O_CREATE|clashos.O_WRONLY|clashos.O_APPEND, 0644)
	if err != nil {
		t.Fatal(err)
	}
	defer clashOut.Close()
	skip := map[string]bool{}
	if b, err := clashioutil.ReadFile(clashos.Getenv("CLASH_SKIP")); err == nil {
		for _, l := range clashstrings.Split(string(b), "\n") {
			skip[l] = true
		}
	}
	timeouts := map[string]int{}
	for _, c := range clashCalls {
		id := clashfmt.Sprintf("%s\t%d", c.fn, c.i)
		if skip[id] {
			continue
		}
		var s string
		if timeouts[c.fn] >= 2 {
			s = "timeout"
		} else {
			clashfmt.Fprintf(clashOut, "S\t%s\n", id)
			done := make(chan string, 1)
			go func(call func() string) {
				defer func() {
					if p := recover(); p != nil {
						done <- clashfmt.Sprintf("panic: %v", p)
					}
				}()
				done <- call()
			}(c.call)
			select {
			case s = <-done:
			case <-clashtime.After(clashtime.Second):
				s = "timeout"
				timeouts[c.fn]++
			}
		}
		clashfmt.Fprintf(clashOut, "R\t%s\t%s\n", id, clashstrings.Replace(s, "\n", "\\n", -1))
	}
}
`

// probeHelpers print values deterministically: pointers are followed (with
// a cycle guard) instead of printed as addresses, map keys are sorted, and
// unexported fields are read through reflection. Long outputs keep a prefix
// and a hash of the whole, so they stay comparable.
const probeHelpers = probeRunner + `
func clashShow(v interface{}) string {
	var b clashstrings.Builder
	clashWrite(&b, clashreflect.ValueOf(v), 0, map[uintptr]bool{})
	return clashShorten(b.String())
}

func clashState(recv interface{}, fields []string) string {
	v := clashreflect.ValueOf(recv)
	if v.Kind() == clashreflect.Ptr {
		if v.IsNil() {
			return "nil"
		}
		v = v.Elem()
	}
	var b clashstrings.Builder
	seen := map[uintptr]bool{}
	if len(fields) == 1 && fields[0] == "*" || v.Kind() != clashreflect.Struct {
		clashWrite(&b, v, 0, seen)
		return clashShorten(b.String())
	}
	for i, f := range fields {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(f + ": ")
		clashWrite(&b, v.FieldByName(f), 1, seen)
	}
	return clashShorten(b.String())
}

func clashShorten(s string) string {
	if len(s) <= 600 {
		return s
	}
	h := clashfnv.New64a()
	h.Write([]byte(s))
	return clashfmt.Sprintf("%s… (%d bytes, hash %x)", s[:400], len(s), h.Sum64())
}

func clashWrite(b *clashstrings.Builder, v clashreflect.Value, depth int, seen map[uintptr]bool) {
	if !v.IsValid() {
		b.WriteString("nil")
		return
	}
	if b.Len() > 20000 || depth > 8 {
		b.WriteString("…")
		return
	}
	if v.CanInterface() {
		switch x := v.Interface().(type) {
		case error:
			if v.Kind() != clashreflect.Ptr || !v.IsNil() {
				func() {
					defer func() {
						if recover() != nil {
							b.WriteString("error(?)")
						}
					}()
					b.WriteString("error(" + x.Error() + ")")
				}()
				return
			}
		}
		if t := v.Type(); t.PkgPath() == "time" && (t.Name() == "Time" || t.Name() == "Duration") {
			b.WriteString(clashfmt.Sprint(v.Interface()))
			return
		}
	}
	switch v.Kind() {
	case clashreflect.Ptr:
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		if seen[v.Pointer()] {
			b.WriteString("<cycle>")
			return
		}
		seen[v.Pointer()] = true
		b.WriteString("&")
		clashWrite(b, v.Elem(), depth+1, seen)
		delete(seen, v.Pointer())
	case clashreflect.Interface:
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		clashWrite(b, v.Elem(), depth, seen)
	case clashreflect.Struct:
		b.WriteString(v.Type().Name() + "{")
		if fields, ok := clashShared[v.Type().Name()]; ok && v.Type().PkgPath() == clashPkg {
			for i, f := range fields {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(f + ": ")
				clashWrite(b, v.FieldByName(f), depth+1, seen)
			}
		} else {
			for i := 0; i < v.NumField(); i++ {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(v.Type().Field(i).Name + ": ")
				clashWrite(b, v.Field(i), depth+1, seen)
			}
		}
		b.WriteString("}")
	case clashreflect.Map:
		if v.IsNil() {
			b.WriteString("map(nil)")
			return
		}
		type kv struct{ k, v string }
		var items []kv
		for _, k := range v.MapKeys() {
			var kb, vb clashstrings.Builder
			clashWrite(&kb, k, depth+1, seen)
			clashWrite(&vb, v.MapIndex(k), depth+1, seen)
			items = append(items, kv{kb.String(), vb.String()})
		}
		clashsort.Slice(items, func(i, j int) bool { return items[i].k < items[j].k })
		b.WriteString("map[")
		for i, it := range items {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(it.k + ": " + it.v)
		}
		b.WriteString("]")
	case clashreflect.Slice, clashreflect.Array:
		if v.Kind() == clashreflect.Slice && v.IsNil() {
			b.WriteString("[](nil)")
			return
		}
		b.WriteString("[")
		for i := 0; i < v.Len(); i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			if i == 200 {
				clashfmt.Fprintf(b, "… +%d", v.Len()-i)
				break
			}
			clashWrite(b, v.Index(i), depth+1, seen)
		}
		b.WriteString("]")
	case clashreflect.String:
		b.WriteString(clashstrconv.Quote(v.String()))
	case clashreflect.Bool:
		b.WriteString(clashstrconv.FormatBool(v.Bool()))
	case clashreflect.Int, clashreflect.Int8, clashreflect.Int16, clashreflect.Int32, clashreflect.Int64:
		b.WriteString(clashstrconv.FormatInt(v.Int(), 10))
	case clashreflect.Uint, clashreflect.Uint8, clashreflect.Uint16, clashreflect.Uint32, clashreflect.Uint64, clashreflect.Uintptr:
		b.WriteString(clashstrconv.FormatUint(v.Uint(), 10))
	case clashreflect.Float32, clashreflect.Float64:
		b.WriteString(clashstrconv.FormatFloat(v.Float(), 'g', -1, 64))
	case clashreflect.Complex64, clashreflect.Complex128:
		b.WriteString(clashfmt.Sprint(v.Complex()))
	case clashreflect.Func:
		if v.IsNil() {
			b.WriteString("func(nil)")
		} else {
			b.WriteString("func")
		}
	case clashreflect.Chan:
		b.WriteString("chan")
	default:
		b.WriteString(v.Kind().String())
	}
}
`

// goEnv keeps runs offline and deterministic.
func goEnv(extra ...string) []string {
	return append(os.Environ(), append([]string{"GOFLAGS=-buildvcs=false", "GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off"}, extra...)...)
}

// RunProbes runs the given probes (all in one package) inside a checkout and
// returns results keyed by function name then input index. Other test files
// in the package are set aside so a broken or slow test cannot interfere.
func RunProbes(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	if len(probes) == 0 {
		return map[string][]string{}, nil
	}
	pkgDir := filepath.Join(dir, probes[0].Pkg)
	tests, _ := filepath.Glob(filepath.Join(pkgDir, "*_test.go"))
	for _, t := range tests {
		_ = os.Rename(t, t+".clashbak")
	}
	defer func() {
		for _, t := range tests {
			_ = os.Rename(t+".clashbak", t)
		}
	}()
	work, err := os.MkdirTemp("", "clash-probe-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	probePath := filepath.Join(pkgDir, "zz_clash_probe_test.go")
	defer os.Remove(probePath)

	// Compile once. A probe that does not compile (a seeded literal of the
	// wrong size, say) is dropped and the rest are compiled again.
	bin := filepath.Join(work, "probe.test")
	var dropped []string
	for round := 0; ; round++ {
		src, owner := probeFileLines(probes[0].PkgName, probes)
		if err := os.WriteFile(probePath, src, 0o644); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		cmd := exec.CommandContext(ctx, "go", "test", "-c", "-o", bin, "./"+probes[0].Pkg)
		cmd.Dir = dir
		cmd.Env = goEnv()
		out, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			break
		}
		bad := map[int]bool{}
		for _, m := range probeErrLine.FindAllStringSubmatch(string(out), -1) {
			n, _ := strconv.Atoi(m[1])
			if pi, ok := owner[n]; ok {
				bad[pi] = true
			}
		}
		if len(bad) == 0 || round == 4 {
			return nil, fmt.Errorf("probe run failed: %s", firstLines(string(out), 6))
		}
		var keep []*ProbeSpec
		for i, p := range probes {
			if bad[i] {
				dropped = append(dropped, p.rk())
			} else {
				keep = append(keep, p)
			}
		}
		if probes = keep; len(probes) == 0 {
			return nil, fmt.Errorf("no probe compiled: %s", firstLines(string(out), 6))
		}
	}

	// Run, resuming after any call that ends the process (os.Exit, a panic
	// in another goroutine, a hard hang): that call is recorded as a crash
	// and skipped next time.
	outFile, skipFile := filepath.Join(work, "out"), filepath.Join(work, "skip")
	res := map[string][]string{}
	for _, p := range probes {
		res[p.rk()] = make([]string, len(p.Calls))
	}
	var skip []string
	for attempt := 0; attempt < 30; attempt++ {
		_ = os.Remove(outFile)
		_ = os.WriteFile(skipFile, []byte(strings.Join(skip, "\n")), 0o644)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		cmd := exec.CommandContext(ctx, bin, "-test.run", "^TestClashProbe$", "-test.count=1")
		cmd.Dir = pkgDir
		cmd.Env = goEnv("CLASH_OUT="+outFile, "CLASH_SKIP="+skipFile)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		runErr := cmd.Run()
		timedOut := ctx.Err() != nil
		cancel()
		open := readProbeOutput(outFile, res)
		if runErr == nil {
			break
		}
		if open == "" {
			return nil, fmt.Errorf("probe run failed: %s", firstLines(out.String(), 6))
		}
		why := "crash: " + firstLines(lastLine(out.String()), 1)
		if timedOut {
			why = "crash: hung"
		}
		parts := strings.SplitN(open, "\t", 2)
		if i, _ := strconv.Atoi(parts[1]); res[parts[0]] != nil && i < len(res[parts[0]]) {
			res[parts[0]][i] = why
		}
		// Resume after everything that already has a result.
		skip = skip[:0]
		for fn, outs := range res {
			for i, o := range outs {
				if o != "" {
					skip = append(skip, fmt.Sprintf("%s\t%d", fn, i))
				}
			}
		}
	}
	if len(dropped) > 0 {
		return res, fmt.Errorf("probes that did not compile were left out: %s", strings.Join(dropped, ", "))
	}
	return res, nil
}

var probeErrLine = regexp.MustCompile(`zz_clash_probe_test\.go:(\d+):`)

// readProbeOutput records results and returns the call that started but did
// not finish, if any ("fn\tindex").
func readProbeOutput(path string, res map[string][]string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	open := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "S\t"):
			open = l[2:]
		case strings.HasPrefix(l, "R\t"):
			parts := strings.SplitN(l[2:], "\t", 3)
			if len(parts) != 3 {
				continue
			}
			i, _ := strconv.Atoi(parts[1])
			if r := res[parts[0]]; r != nil && i < len(r) {
				r[i] = parts[2]
			}
			open = ""
		}
	}
	return open
}

func lastLine(s string) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(ls) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(ls[i]); t != "" && !strings.HasPrefix(t, "FAIL") && !strings.HasPrefix(t, "exit status") {
			return t
		}
	}
	return "exited"
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = append(lines[:n], "…")
	}
	return strings.Join(lines, "\n")
}
