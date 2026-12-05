package clash

import (
	"bufio"
	"bytes"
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
	"sort"
	"strconv"
	"strings"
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

	Lang   string // "go" or "ts"
	File   string // TS: repo-relative module path
	Export string // TS: export name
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

// resultsOK rejects results whose printed form would not be comparable
// across runs (pointers, funcs, channels, interfaces other than error).
func resultsOK(ft *ast.FuncType) (int, bool) {
	if ft.Results == nil {
		return 0, false // nothing to observe
	}
	n := 0
	for _, f := range ft.Results.List {
		switch t := f.Type.(type) {
		case *ast.StarExpr, *ast.FuncType, *ast.ChanType, *ast.InterfaceType:
			return 0, false
		case *ast.Ident:
			if t.Name == "any" {
				return 0, false
			}
		case *ast.SelectorExpr:
			if exprString(t) != "time.Time" && exprString(t) != "time.Duration" {
				return 0, false
			}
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

// BuildProbe prepares inputs for one function of the merged code, or
// returns nil if the function cannot be probed automatically.
func BuildProbe(merged *Code, key string, litDirs []string, n int) *ProbeSpec {
	s := merged.Symbols[key]
	if s == nil || s.Kind != "func" || s.Decl.Type.TypeParams != nil || s.Name == "main" || s.Name == "init" {
		return nil
	}
	nres, ok := resultsOK(s.Decl.Type)
	if !ok {
		return nil
	}
	h := fnv.New64a()
	h.Write([]byte(key))
	g := &gen{rnd: rand.New(rand.NewSource(int64(h.Sum64()))), code: merged, pkg: s.Pkg, usedTys: map[string]bool{}}
	for _, d := range litDirs {
		ss, ii, ff := packageLiterals(d, s.Pkg)
		g.strs = append(g.strs, ss...)
		g.ints = append(g.ints, ii...)
		g.floats = append(g.floats, ff...)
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
	p := &ProbeSpec{Key: key, Pkg: s.Pkg, PkgName: s.PkgName, Name: s.Name, Sig: s.Signature(), nres: nres, Lang: "go"}
	seen := map[string]bool{}
	for tries := 0; len(p.Calls) < n && tries < n*6; tries++ {
		var args []string
		for _, t := range params {
			v, _ := g.lit(t, 0)
			args = append(args, v)
		}
		a := strings.Join(args, ", ")
		if seen[a] {
			continue
		}
		seen[a] = true
		call := s.Name + "(" + a
		if variadic {
			call += "..."
		}
		p.Calls = append(p.Calls, call+")")
		p.Inputs = append(p.Inputs, a)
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
	if s == nil || s.Kind != "func" || s.Signature() != p.Sig {
		return false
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
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"strings\"\n\t\"testing\"\n)\n\n", pkgName)
	b.WriteString(`func TestClashProbe(t *testing.T) {
	out, err := os.Create(os.Getenv("CLASH_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	probe := func(fn string, i int, call func() string) {
		s := func() (r string) {
			defer func() {
				if p := recover(); p != nil {
					r = fmt.Sprintf("panic: %v", p)
				}
			}()
			return call()
		}()
		fmt.Fprintf(out, "%s\t%d\t%s\n", fn, i, strings.ReplaceAll(s, "\n", "\\n"))
	}
	_ = probe
`)
	for _, p := range probes {
		vars := make([]string, p.nres)
		fmts := make([]string, p.nres)
		for i := range vars {
			vars[i] = fmt.Sprintf("r%d", i)
			fmts[i] = fmt.Sprintf("clashFmt(r%d)", i)
		}
		for i, c := range p.Calls {
			fmt.Fprintf(&b, "\tprobe(%q, %d, func() string { %s := %s; return %s })\n",
				p.Name, i, strings.Join(vars, ", "), c, strings.Join(fmts, ` + " | " + `))
		}
	}
	b.WriteString(`}

func clashFmt(v any) string {
	if v == nil {
		return "nil"
	}
	if e, ok := v.(error); ok {
		return "error: " + e.Error()
	}
	return fmt.Sprintf("%#v", v)
}
`)
	return []byte(b.String())
}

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
	probePath := filepath.Join(pkgDir, "zz_clash_probe_test.go")
	if err := os.WriteFile(probePath, probeFile(probes[0].PkgName, probes), 0o644); err != nil {
		return nil, err
	}
	defer os.Remove(probePath)
	outFile := filepath.Join(dir, ".clash-probe-out")
	defer os.Remove(outFile)

	cmd := exec.Command("go", "test", "-count=1", "-run", "^TestClashProbe$", "./"+probes[0].Pkg)
	cmd.Dir = dir
	cmd.Env = goEnv("CLASH_OUT=" + outFile)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("probe run failed: %s", firstLines(out.String(), 6))
	}
	f, err := os.Open(outFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	res := map[string][]string{}
	for _, p := range probes {
		res[p.Name] = make([]string, len(p.Calls))
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		parts := strings.SplitN(sc.Text(), "\t", 3)
		if len(parts) != 3 {
			continue
		}
		i, _ := strconv.Atoi(parts[1])
		if r := res[parts[0]]; r != nil && i < len(r) {
			r[i] = parts[2]
		}
	}
	return res, nil
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = append(lines[:n], "…")
	}
	return strings.Join(lines, "\n")
}
