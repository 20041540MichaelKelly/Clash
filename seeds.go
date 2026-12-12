package clash

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ProbeConfig controls input generation for one probe.
type ProbeConfig struct {
	Inputs     int      // inputs per function
	Seed       int64    // varies the random generator (for repeated trials)
	Dirs       []string // checkouts to harvest literals and call sites from
	Literals   bool     // seed random values with literals found in the code
	CallSites  bool     // harvest, amplify and recombine real call arguments
	Conditions bool     // combine the values parameters are compared with
	Codes      []*Code  // every version, for condition seeding

	// Stable reports whether a named type ("pkg.T") is declared identically
	// in every version. A generated literal of a type that differs between
	// versions compiles in some of them only. Nil means "assume stable".
	Stable func(key string) bool
}

// Call-site seeding.
//
// Random inputs rarely hit a conflict that needs a particular combination of
// arguments. Two lines of research suggest where to find better ones:
// synthesising tests from "ingredients" of the project itself (SENSOR,
// Wang et al., TSE 2021) and test amplification, which derives new input
// points from the ones existing tests already use (DSpot, Danglot et al.,
// EMSE 2019). Clash harvests the argument lists of real calls to the probed
// function, in code and tests, on base and both branches; amplifies their
// numbers by ±1; and recombines arguments position by position, so that
// ("NO", 25000, false) from one test and ("DE", 1000, true) from another can
// yield ("NO", 25000, true).

// seedInputs turns harvested argument lists into an ordered, de-duplicated
// list of inputs: the observed calls, then amplified variants, then
// recombinations (at most a quarter of the budget). Each argument is the
// language's own literal text.
func seedInputs(observed [][]string, arity int, budget int, rnd *rand.Rand) [][]string {
	var out [][]string
	seen := map[string]bool{}
	add := func(args []string) bool {
		if len(out) >= budget {
			return false
		}
		k := strings.Join(args, "\x00")
		if seen[k] {
			return true
		}
		seen[k] = true
		out = append(out, append([]string(nil), args...))
		return true
	}
	pools := make([][]string, arity)
	inPool := make([]map[string]bool, arity)
	for i := range inPool {
		inPool[i] = map[string]bool{}
	}
	for _, args := range observed {
		if len(args) != arity {
			continue
		}
		for i, a := range args {
			if !inPool[i][a] {
				inPool[i][a] = true
				pools[i] = append(pools[i], a)
			}
		}
		if !add(args) {
			return out
		}
	}
	// Amplification: every numeric argument ±1.
	for _, args := range observed {
		if len(args) != arity {
			continue
		}
		for i, a := range args {
			v, err := strconv.ParseFloat(a, 64)
			if err != nil {
				continue
			}
			for _, d := range []float64{-1, 1} {
				b := append([]string(nil), args...)
				b[i] = strconv.FormatFloat(v+d, 'f', -1, 64)
				if !add(b) {
					return out
				}
			}
		}
	}
	// Recombination across call sites.
	full := true
	for _, p := range pools {
		if len(p) == 0 {
			full = false
		}
	}
	if full && len(observed) > 1 {
		limit := len(out) + budget/4
		for tries := 0; len(out) < limit && tries < budget; tries++ {
			args := make([]string, arity)
			for i, p := range pools {
				args[i] = p[rnd.Intn(len(p))]
			}
			if !add(args) {
				return out
			}
		}
	}
	return out
}

// ---- Go ----

// goCallSites collects argument lists of calls to pkg.name in every Go file
// (tests included) of the given checkouts, keeping calls whose arguments are
// literals of the right kind for each parameter.
func goCallSites(dirs []string, module, pkg, name string, params []ast.Expr, method bool) [][]string {
	var out [][]string
	importPath := module
	if pkg != "." {
		importPath = module + "/" + pkg
	}
	for _, dir := range dirs {
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != dir && (strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "testdata") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(dir, filepath.Dir(path))
			samePkg := filepath.ToSlash(rel) == pkg && !strings.HasSuffix(f.Name.Name, "_test")
			alias := ""
			for _, im := range f.Imports {
				if strings.Trim(im.Path.Value, `"`) == importPath {
					alias = filepath.Base(importPath)
					if im.Name != nil {
						alias = im.Name.Name
					}
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != len(params) || call.Ellipsis.IsValid() {
					return true
				}
				switch fn := call.Fun.(type) {
				case *ast.Ident:
					if method || !samePkg || fn.Name != name {
						return true
					}
				case *ast.SelectorExpr:
					// A method call x.M(...): the type of x is unknown here,
					// but only the arguments are kept, and only literals
					// that fit the parameter types.
					if method {
						if fn.Sel.Name != name || (!samePkg && alias == "") {
							return true
						}
						break
					}
					x, ok := fn.X.(*ast.Ident)
					if !ok || alias == "" || x.Name != alias || fn.Sel.Name != name {
						return true
					}
				default:
					return true
				}
				var args []string
				for i, a := range call.Args {
					s, ok := goPortableArg(a, params[i], alias)
					if !ok {
						return true
					}
					args = append(args, s)
				}
				out = append(out, args)
				return true
			})
			return nil
		})
	}
	return out
}

// goPortableArg renders a call argument for use inside the probed package,
// if it is a literal that suits the parameter type.
func goPortableArg(e ast.Expr, param ast.Expr, alias string) (string, bool) {
	ptype := exprString(param)
	if !literalOnly(e, alias) {
		return "", false
	}
	switch v := e.(type) {
	case *ast.BasicLit:
		return v.Value, basicKindFits(v.Kind, ptype)
	case *ast.UnaryExpr:
		if bl, ok := v.X.(*ast.BasicLit); ok && (v.Op == token.SUB || v.Op == token.ADD) {
			return v.Op.String() + bl.Value, basicKindFits(bl.Kind, ptype) && !strings.HasPrefix(ptype, "uint")
		}
	case *ast.Ident:
		if v.Name == "true" || v.Name == "false" {
			return v.Name, ptype == "bool"
		}
	case *ast.CompositeLit:
		if v.Type == nil {
			return "", false
		}
		t := exprString(v.Type)
		if alias != "" {
			t = strings.TrimPrefix(t, alias+".")
		}
		if t != ptype {
			return "", false
		}
		s := exprString(e)
		if alias != "" {
			s = strings.ReplaceAll(s, alias+".", "")
		}
		return s, true
	}
	return "", false
}

// literalOnly reports whether an expression contains nothing but literals,
// composite literals and field names (so it compiles anywhere).
func literalOnly(e ast.Expr, alias string) bool {
	ok := true
	ast.Inspect(e, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.KeyValueExpr:
			// Keys of keyed struct literals are field names, not values.
			if _, isIdent := v.Key.(*ast.Ident); isIdent {
				if !literalOnly(v.Value, alias) {
					ok = false
				}
				return false
			}
		case nil, *ast.BasicLit, *ast.CompositeLit, *ast.ArrayType, *ast.MapType:
		case *ast.UnaryExpr:
			if v.Op != token.SUB && v.Op != token.ADD {
				ok = false
			}
		case *ast.Ident:
			// field names, type names, true/false are fine; values are not
			// (they may be locals). Accept identifiers only as types or keys
			// by checking they start upper-case or are builtins.
			if v.Name != "true" && v.Name != "false" && !basicTypes[v.Name] && !(v.Name != "" && strings.ToUpper(v.Name[:1]) == v.Name[:1]) {
				ok = false
			}
		case *ast.SelectorExpr:
			if x, isIdent := v.X.(*ast.Ident); !isIdent || x.Name != alias {
				ok = false
			}
			return false
		default:
			ok = false
		}
		return ok
	})
	return ok
}

func basicKindFits(k token.Token, ptype string) bool {
	switch k {
	case token.STRING:
		return ptype == "string"
	case token.INT:
		return strings.Contains(ptype, "int") || strings.HasPrefix(ptype, "float") || ptype == "byte" || ptype == "rune"
	case token.FLOAT:
		return strings.HasPrefix(ptype, "float")
	case token.CHAR:
		return ptype == "rune" || ptype == "byte"
	}
	return false
}

// ---- TypeScript / JavaScript ----

// tsCallSites collects argument lists of plain calls name(...) in every
// TS/JS file (tests included) whose arguments are JSON-like literals.
func tsCallSites(dirs []string, name string, arity int) [][]string {
	var out [][]string
	for _, dir := range dirs {
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != dir && (tsSkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !tsSourceFileRe.MatchString(d.Name()) || strings.HasSuffix(d.Name(), ".d.ts") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			src := string(b)
			masked, _, _ := lexTS(src)
			for i := 0; ; {
				j := strings.Index(masked[i:], name+"(")
				if j < 0 {
					break
				}
				at := i + j
				i = at + len(name)
				if at > 0 && (isIdentPart(masked[at-1]) || masked[at-1] == '.') {
					continue
				}
				// Skip the declaration itself: "function name(" / "name = (".
				if strings.HasSuffix(strings.TrimRight(masked[:at], " "), "function") {
					continue
				}
				open := at + len(name)
				end := matchClose(masked, open)
				if end < 0 {
					continue
				}
				if strings.HasPrefix(strings.TrimLeft(masked[end:], " "), "{") || strings.HasPrefix(strings.TrimLeft(masked[end:], " "), ":") {
					continue // a method or function declaration
				}
				inner := src[open+1 : end-1]
				parts := splitTopSrc(inner, masked[open+1:end-1])
				if len(parts) == 0 || len(parts) > arity {
					continue
				}
				var args []string
				ok := true
				for _, p := range parts {
					v, good := parseJSLiteral(p)
					if !good {
						ok = false
						break
					}
					j, _ := json.Marshal(v)
					args = append(args, string(j))
				}
				if ok && len(args) == arity {
					out = append(out, args)
				}
			}
			return nil
		})
	}
	return out
}

// splitTopSrc splits original source on top-level commas, using the masked
// view to ignore commas inside strings.
func splitTopSrc(src, masked string) []string {
	var out []string
	depth, last := 0, 0
	for i := 0; i < len(masked); i++ {
		switch masked[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(src[last:i]))
				last = i + 1
			}
		}
	}
	if t := strings.TrimSpace(src[last:]); t != "" {
		out = append(out, t)
	}
	return out
}

// parseJSLiteral parses a JavaScript literal (strings in any quotes, numbers,
// booleans, null, arrays and objects with plain keys) into a JSON value.
func parseJSLiteral(s string) (any, bool) {
	p := &jsParser{s: strings.TrimSpace(s)}
	v, ok := p.value()
	p.space()
	return v, ok && p.i == len(p.s)
}

type jsParser struct {
	s string
	i int
}

func (p *jsParser) space() {
	for p.i < len(p.s) && strings.ContainsRune(" \t\r\n", rune(p.s[p.i])) {
		p.i++
	}
}

func (p *jsParser) value() (any, bool) {
	p.space()
	if p.i >= len(p.s) {
		return nil, false
	}
	c := p.s[p.i]
	switch {
	case c == '\'' || c == '"' || c == '`':
		return p.str()
	case c == '[':
		p.i++
		var arr []any
		for {
			p.space()
			if p.i < len(p.s) && p.s[p.i] == ']' {
				p.i++
				if arr == nil {
					arr = []any{}
				}
				return arr, true
			}
			v, ok := p.value()
			if !ok {
				return nil, false
			}
			arr = append(arr, v)
			p.space()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
			}
		}
	case c == '{':
		p.i++
		obj := map[string]any{}
		for {
			p.space()
			if p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				return obj, true
			}
			var key string
			if p.i < len(p.s) && (p.s[p.i] == '\'' || p.s[p.i] == '"') {
				k, ok := p.str()
				if !ok {
					return nil, false
				}
				key = k.(string)
			} else {
				j := p.i
				for j < len(p.s) && isIdentPart(p.s[j]) {
					j++
				}
				if j == p.i {
					return nil, false
				}
				key, p.i = p.s[p.i:j], j
			}
			p.space()
			if p.i >= len(p.s) || p.s[p.i] != ':' {
				return nil, false // shorthand {a} refers to a variable
			}
			p.i++
			v, ok := p.value()
			if !ok {
				return nil, false
			}
			obj[key] = v
			p.space()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
			}
		}
	case c == '-' || c == '+' || c == '.' || (c >= '0' && c <= '9'):
		j := p.i + 1
		for j < len(p.s) && (strings.ContainsRune("0123456789._eE+-xXabcdefABCDEF", rune(p.s[j]))) {
			j++
		}
		v, err := strconv.ParseFloat(strings.ReplaceAll(p.s[p.i:j], "_", ""), 64)
		if err != nil {
			return nil, false
		}
		p.i = j
		return v, true
	}
	for _, w := range []struct {
		word string
		v    any
	}{{"true", true}, {"false", false}, {"null", nil}, {"undefined", nil}} {
		if strings.HasPrefix(p.s[p.i:], w.word) && (p.i+len(w.word) == len(p.s) || !isIdentPart(p.s[p.i+len(w.word)])) {
			p.i += len(w.word)
			return w.v, true
		}
	}
	return nil, false
}

func (p *jsParser) str() (any, bool) {
	q := p.s[p.i]
	var b strings.Builder
	for j := p.i + 1; j < len(p.s); j++ {
		c := p.s[j]
		switch {
		case c == '\\' && j+1 < len(p.s):
			j++
			switch p.s[j] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(p.s[j])
			}
		case c == q:
			p.i = j + 1
			return b.String(), true
		case q == '`' && c == '$' && j+1 < len(p.s) && p.s[j+1] == '{':
			return nil, false // template with interpolation
		default:
			b.WriteByte(c)
		}
	}
	return nil, false
}
