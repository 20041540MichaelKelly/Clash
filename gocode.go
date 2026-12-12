package clash

import (
	"bytes"
	"crypto/sha256"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Symbol is one package-level declaration in a Go module.
type Symbol struct {
	Key     string // "<pkgdir>.<Name>" or "<pkgdir>.<Type>.<Method>"
	Pkg     string // package directory relative to module root ("." for root)
	PkgName string
	Name    string
	Recv    string // receiver type name for methods
	Kind    string // func | method | var | const | type
	Hash    string // hash of the declaration's source, comments stripped
	Refs    []string
	Decl    *ast.FuncDecl
	Type    *ast.TypeSpec
	Value   ast.Expr // initial value of a var or const, if written
	fset    *token.FileSet

	// TypeScript / JavaScript symbols.
	Lang     string // "go" (default) or "ts"
	File     string // repo-relative file for TS symbols
	Exported bool
	ExportAs string // name a module importer uses ("default" for default exports)
	Text     string // declaration source (TS)
	TSParams []TSParam
	TSSig    string // normalised parameter list, for compatibility checks
}

// Code is a parsed snapshot of a module (non-test files only).
type Code struct {
	Module  string
	Symbols map[string]*Symbol
	// methodsByName lets us resolve x.Foo() when x's type is unknown.
	methodsByName map[string][]string

	// TypeScript bookkeeping.
	TSLits         map[string]tsLits
	Aliases        map[string]string // re-exports and default exports
	TSStars        [][2]string       // file → file for `export * from`
	pendingExports [][2]string       // export { local as name } seen before local
}

// ParseRepo parses every language Clash understands in a checkout.
func ParseRepo(dir string) (*Code, error) {
	c := &Code{Symbols: map[string]*Symbol{}, methodsByName: map[string][]string{}}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		g, err := ParseModule(dir)
		if err != nil {
			return nil, err
		}
		c = g
	}
	if HasNode(dir) {
		if err := ParseTS(dir, c); err != nil {
			return nil, err
		}
		c.finishTS()
	}
	return c, nil
}

// HasNode reports whether a checkout contains a Node/TypeScript project.
func HasNode(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "package.json"))
	return err == nil
}

func moduleName(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "module" {
			return f[1]
		}
	}
	return ""
}

// ParseModule reads every non-test .go file under dir.
func ParseModule(dir string) (*Code, error) {
	c := &Code{Module: moduleName(dir), Symbols: map[string]*Symbol{}, methodsByName: map[string][]string{}}
	fset := token.NewFileSet()
	type fileInfo struct {
		pkg     string
		file    *ast.File
		imports map[string]string // local name → pkg dir within module
	}
	var files []fileInfo
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			n := d.Name()
			if path != dir && (strings.HasPrefix(n, ".") || n == "vendor" || n == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil // a broken file is the build check's problem, not ours
		}
		rel, _ := filepath.Rel(dir, filepath.Dir(path))
		fi := fileInfo{pkg: filepath.ToSlash(rel), file: f, imports: map[string]string{}}
		for _, im := range f.Imports {
			p := strings.Trim(im.Path.Value, `"`)
			if c.Module == "" || !(p == c.Module || strings.HasPrefix(p, c.Module+"/")) {
				continue
			}
			local := strings.TrimPrefix(strings.TrimPrefix(p, c.Module), "/")
			if local == "" {
				local = "."
			}
			name := filepath.Base(p)
			if im.Name != nil {
				name = im.Name.Name
			}
			fi.imports[name] = local
		}
		files = append(files, fi)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Pass 1: declarations.
	type pending struct {
		sym  *Symbol
		node ast.Node
		fi   fileInfo
	}
	var all []pending
	for _, fi := range files {
		for _, d := range fi.file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				s := &Symbol{Pkg: fi.pkg, PkgName: fi.file.Name.Name, Name: d.Name.Name, Kind: "func", Decl: d, fset: fset, Lang: "go"}
				if d.Recv != nil && len(d.Recv.List) > 0 {
					s.Kind, s.Recv = "method", recvName(d.Recv.List[0].Type)
					s.Key = fi.pkg + "." + s.Recv + "." + s.Name
					c.methodsByName[s.Name] = append(c.methodsByName[s.Name], s.Key)
				} else {
					s.Key = fi.pkg + "." + s.Name
				}
				s.Hash = hashNode(fset, d)
				c.Symbols[s.Key] = s
				all = append(all, pending{s, d, fi})
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch sp := spec.(type) {
					case *ast.TypeSpec:
						s := &Symbol{Key: fi.pkg + "." + sp.Name.Name, Pkg: fi.pkg, PkgName: fi.file.Name.Name,
							Name: sp.Name.Name, Kind: "type", Type: sp, Hash: hashNode(fset, sp), fset: fset}
						c.Symbols[s.Key] = s
						all = append(all, pending{s, sp, fi})
					case *ast.ValueSpec:
						kind := "var"
						if d.Tok == token.CONST {
							kind = "const"
						}
						h := hashNode(fset, sp)
						for i, n := range sp.Names {
							if n.Name == "_" {
								continue
							}
							s := &Symbol{Key: fi.pkg + "." + n.Name, Pkg: fi.pkg, PkgName: fi.file.Name.Name,
								Name: n.Name, Kind: kind, Hash: h, fset: fset}
							if i < len(sp.Values) {
								s.Value = sp.Values[i]
							}
							c.Symbols[s.Key] = s
							all = append(all, pending{s, sp, fi})
						}
					}
				}
			}
		}
	}

	// Pass 2: references (an over-approximate, name-based call graph).
	for _, p := range all {
		refs := map[string]bool{}
		ast.Inspect(p.node, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if id, ok := n.X.(*ast.Ident); ok {
					if dir, ok := p.fi.imports[id.Name]; ok {
						refs[dir+"."+n.Sel.Name] = true
						return false
					}
				}
				for _, m := range c.methodsByName[n.Sel.Name] {
					refs[m] = true
				}
			case *ast.Ident:
				k := p.fi.pkg + "." + n.Name
				if _, ok := c.Symbols[k]; ok && k != p.sym.Key {
					refs[k] = true
				}
			}
			return true
		})
		// Methods depend on their receiver type.
		if p.sym.Recv != "" {
			refs[p.sym.Pkg+"."+p.sym.Recv] = true
		}
		p.sym.Refs = sortedSet(refs)
	}
	return c, nil
}

func recvName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return recvName(t.X)
	case *ast.IndexListExpr:
		return recvName(t.X)
	}
	return "?"
}

func hashNode(fset *token.FileSet, n ast.Node) string {
	var buf bytes.Buffer
	// Comments are not part of the AST nodes we print, so comment-only edits
	// do not count as changes.
	_ = (&printer.Config{Mode: printer.RawFormat}).Fprint(&buf, fset, stripDoc(n))
	sum := sha256.Sum256(buf.Bytes())
	return string(sum[:8])
}

func stripDoc(n ast.Node) ast.Node {
	switch d := n.(type) {
	case *ast.FuncDecl:
		c := *d
		c.Doc = nil
		return &c
	case *ast.TypeSpec:
		c := *d
		c.Doc, c.Comment = nil, nil
		return &c
	case *ast.ValueSpec:
		c := *d
		c.Doc, c.Comment = nil, nil
		return &c
	}
	return n
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Changed lists symbols added or modified between two snapshots.
func Changed(from, to *Code) map[string]bool {
	out := map[string]bool{}
	for k, s := range to.Symbols {
		if old, ok := from.Symbols[k]; !ok || old.Hash != s.Hash {
			out[k] = true
		}
	}
	for k := range from.Symbols {
		if _, ok := to.Symbols[k]; !ok {
			out[k] = true // deleted
		}
	}
	return out
}

// Reaches returns every symbol that transitively depends on any symbol in
// targets (including the targets). It walks reverse edges breadth-first, so
// recursion and cycles are handled exactly.
func (c *Code) Reaches(targets map[string]bool) map[string]bool {
	return ReachesAny([]*Code{c}, targets)
}

// ReachesAny is Reaches over the union of several versions' call graphs. A
// function interacts with a change if it reaches the change in any version:
// a branch that stops calling a helper the other branch fixed (a lost
// update) leaves no edge in the merge, but the edge is still in the base.
func ReachesAny(codes []*Code, targets map[string]bool) map[string]bool {
	rev := map[string][]string{}
	for _, c := range codes {
		for k, s := range c.Symbols {
			for _, r := range s.Refs {
				rev[r] = append(rev[r], k)
			}
		}
	}
	out := map[string]bool{}
	var queue []string
	for k := range targets {
		out[k] = true
		queue = append(queue, k)
	}
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		for _, caller := range rev[k] {
			if !out[caller] {
				out[caller] = true
				queue = append(queue, caller)
			}
		}
	}
	return out
}

// Signature renders a function's parameter and result types.
func (s *Symbol) Signature() string {
	if s.Decl == nil {
		return ""
	}
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, s.fset, s.Decl.Type)
	return buf.String()
}

// bodyFingerprint is a declaration's source with its own name blanked, so a
// pure rename produces the same fingerprint.
func (s *Symbol) bodyFingerprint() string {
	if s.Lang == "ts" {
		re := regexp.MustCompile(`\b` + regexp.QuoteMeta(s.Name) + `\b`)
		return normalizeTS(re.ReplaceAllString(s.Text, "§"))
	}
	if s.Decl == nil || s.Decl.Body == nil {
		return ""
	}
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, s.fset, s.Decl.Body)
	return s.Signature() + buf.String()
}

// Renames detects functions a branch renamed or moved without changing
// them (refactorings, which cannot interfere: see RefFilter, 2025). The new
// key maps to the old one.
func Renames(base, side *Code) map[string]string {
	out := map[string]string{}
	for k, s := range side.Symbols {
		if _, ok := base.Symbols[k]; ok || (s.Kind != "func" && s.Kind != "method") {
			continue
		}
		fp := s.bodyFingerprint()
		if fp == "" {
			continue
		}
		for ok, old := range base.Symbols {
			if _, still := side.Symbols[ok]; still || old.Kind != s.Kind || old.Lang != s.Lang || old.TSSig != s.TSSig {
				continue
			}
			// Go probes run per package, so a Go function must stay in its
			// package; a TS/JS function may also move to another file.
			if s.Lang != "ts" && old.Pkg != s.Pkg {
				continue
			}
			if old.bodyFingerprint() == fp {
				out[k] = ok
				break
			}
		}
	}
	return out
}
