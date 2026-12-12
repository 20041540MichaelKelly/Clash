package clash

import (
	"go/ast"
	"go/token"
	"math/rand"
	"strconv"
	"strings"
)

// Condition seeding.
//
// A conflict often hides behind a conjunction of branch conditions, such as
// country == "NO" && cents >= 25000 && !business, that random inputs (even
// drawn from a pool of the package's literals) almost never satisfy at once.
// Branch-directed test data generation (Korel, IEEE TSE 1990) and
// boundary-value analysis (Myers, 1979) suggest a direct route: read the literals each parameter is
// compared with in the function's own conditions, in any of the four
// versions, take boundary-value analysis's values around them (the
// boundary, its neighbours, and for an ordering a nominal value well inside
// each side: half and double), and combine them per parameter.

// conditionValues returns, for each parameter position, the values found
// in comparisons and switch cases on that parameter (with boundary values
// for numbers), and both values for booleans.
func conditionValues(codes []*Code, key string, params []ast.Expr, under func(ast.Expr) string) [][]string {
	vals := make([][]string, len(params))
	seen := make([]map[string]bool, len(params))
	for i := range seen {
		seen[i] = map[string]bool{}
	}
	add := func(i int, v string) {
		if !seen[i][v] {
			seen[i][v] = true
			vals[i] = append(vals[i], v)
		}
	}
	for i, t := range params {
		if under(t) == "bool" {
			add(i, "false")
			add(i, "true")
		}
	}
	// record adds a literal found for top-level parameter i.
	record := func(i int, kind token.Token, text string, ordered bool) {
		pt := under(params[i])
		if !basicKindFits(kind, pt) {
			return
		}
		switch kind {
		case token.INT:
			v, err := strconv.ParseInt(text, 0, 64)
			if err != nil {
				return
			}
			xs := []int64{v, v - 1, v + 1}
			if ordered && v != 0 {
				xs = append(xs, v/2, v*2) // a nominal value inside each side
			}
			for _, x := range xs {
				if x >= 0 || !strings.HasPrefix(pt, "uint") {
					add(i, strconv.FormatInt(x, 10))
				}
			}
		case token.FLOAT:
			v, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return
			}
			xs := []float64{v, v - 0.01, v + 0.01}
			if ordered && v != 0 {
				xs = append(xs, v/2, v*2)
			}
			for _, x := range xs {
				add(i, strconv.FormatFloat(x, 'f', -1, 64))
			}
		default:
			add(i, text)
		}
	}
	for _, c := range codes {
		top := map[int]int{}
		for i := range params {
			top[i] = i
		}
		visitConditions(c, key, top, 0, map[string]bool{}, record)
	}
	return vals
}

// visitConditions reads one function's conditions. pos maps the function's
// parameter positions to the probed function's; a parameter passed on
// unchanged to another function of the module is followed into it, two
// calls deep.
func visitConditions(c *Code, key string, pos map[int]int, depth int, visiting map[string]bool,
	record func(i int, kind token.Token, text string, ordered bool)) {
	s := c.Symbols[key]
	if s == nil || s.Decl == nil || s.Decl.Body == nil || visiting[key] || len(pos) == 0 {
		return
	}
	visiting[key] = true
	defer delete(visiting, key)
	names := map[string]int{}
	n := 0
	for _, f := range s.Decl.Type.Params.List {
		if len(f.Names) == 0 {
			n++
		}
		for _, id := range f.Names {
			if i, ok := pos[n]; ok && id.Name != "_" {
				names[id.Name] = i
			}
			n++
		}
	}
	param := func(e ast.Expr) (int, bool) {
		if id, ok := e.(*ast.Ident); ok {
			i, ok := names[id.Name]
			return i, ok
		}
		return 0, false
	}
	lit := func(p, other ast.Expr, ordered bool) {
		i, ok := param(p)
		if !ok {
			return
		}
		if kind, text, ok := c.constValue(s.Pkg, other); ok {
			record(i, kind, text, ordered)
		}
	}
	ast.Inspect(s.Decl.Body, func(nd ast.Node) bool {
		switch e := nd.(type) {
		case *ast.BinaryExpr:
			switch e.Op {
			case token.EQL, token.NEQ:
				lit(e.X, e.Y, false)
				lit(e.Y, e.X, false)
			case token.LSS, token.LEQ, token.GTR, token.GEQ:
				lit(e.X, e.Y, true)
				lit(e.Y, e.X, true)
			}
		case *ast.SwitchStmt:
			if e.Tag != nil {
				for _, st := range e.Body.List {
					if cc, ok := st.(*ast.CaseClause); ok {
						for _, v := range cc.List {
							lit(e.Tag, v, false)
						}
					}
				}
			}
		case *ast.IndexExpr:
			// A lookup in a map literal branches on its keys.
			i, ok := param(e.Index)
			if !ok {
				return true
			}
			if v := c.symbolFor(s.Pkg, e.X); v != nil {
				if cl, ok := v.Value.(*ast.CompositeLit); ok {
					if _, isMap := cl.Type.(*ast.MapType); isMap {
						for _, el := range cl.Elts {
							if kv, ok := el.(*ast.KeyValueExpr); ok {
								if kind, text, ok := c.constValue(v.Pkg, kv.Key); ok {
									record(i, kind, text, false)
								}
							}
						}
					}
				}
			}
		case *ast.CallExpr:
			if depth >= 2 {
				return true
			}
			callee := c.symbolFor(s.Pkg, e.Fun)
			if callee == nil || callee.Kind != "func" {
				return true
			}
			next := map[int]int{}
			for ai, arg := range e.Args {
				if i, ok := param(arg); ok {
					next[ai] = i
				}
			}
			visitConditions(c, callee.Key, next, depth+1, visiting, record)
		}
		return true
	})
}

// symbolFor resolves a name (x, or pkg.x for another package of the
// module, matched by package name) seen in package pkg.
func (c *Code) symbolFor(pkg string, e ast.Expr) *Symbol {
	switch v := e.(type) {
	case *ast.Ident:
		return c.Symbols[pkg+"."+v.Name]
	case *ast.SelectorExpr:
		x, ok := v.X.(*ast.Ident)
		if !ok {
			return nil
		}
		for _, s := range c.Symbols {
			if s.PkgName == x.Name && s.Name == v.Sel.Name && s.Lang != "ts" && s.Kind != "method" {
				return s
			}
		}
	}
	return nil
}

// constValue reads a literal, or a named constant of the module whose value
// is a literal.
func (c *Code) constValue(pkg string, e ast.Expr) (token.Token, string, bool) {
	if kind, text, ok := literalValue(e); ok {
		return kind, text, true
	}
	if s := c.symbolFor(pkg, e); s != nil && s.Kind == "const" && s.Value != nil {
		return literalValue(s.Value)
	}
	return 0, "", false
}

// literalValue reads a basic literal, possibly negated.
func literalValue(e ast.Expr) (token.Token, string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		return v.Kind, v.Value, true
	case *ast.ParenExpr:
		return literalValue(v.X)
	case *ast.UnaryExpr:
		if bl, ok := v.X.(*ast.BasicLit); ok && v.Op == token.SUB && (bl.Kind == token.INT || bl.Kind == token.FLOAT) {
			return bl.Kind, "-" + bl.Value, true
		}
	}
	return 0, "", false
}

// combine builds up to limit argument lists from per-parameter candidate
// values; a parameter without candidates gets a generated value. When all
// combinations fit they are enumerated, otherwise sampled.
func combine(vals [][]string, limit int, rnd *rand.Rand, fill func(i int) string) [][]string {
	size, any := 1, false
	for _, v := range vals {
		if len(v) > 0 {
			any = true
			if size <= limit {
				size *= len(v)
			}
		}
	}
	if !any || limit <= 0 {
		return nil
	}
	var out [][]string
	pick := func(idx []int) []string {
		args := make([]string, len(vals))
		for i, v := range vals {
			if len(v) == 0 {
				args[i] = fill(i)
			} else {
				args[i] = v[idx[i]]
			}
		}
		return args
	}
	idx := make([]int, len(vals))
	if size <= limit {
		for {
			out = append(out, pick(idx))
			i := 0
			for ; i < len(vals); i++ {
				if len(vals[i]) == 0 {
					continue
				}
				idx[i]++
				if idx[i] < len(vals[i]) {
					break
				}
				idx[i] = 0
			}
			if i == len(vals) {
				return out
			}
		}
	}
	for len(out) < limit {
		for i, v := range vals {
			if len(v) > 0 {
				idx[i] = rnd.Intn(len(v))
			}
		}
		out = append(out, pick(idx))
	}
	return out
}
