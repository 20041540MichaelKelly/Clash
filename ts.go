package clash

import (
	"crypto/sha256"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// This file is a deliberately small TypeScript/JavaScript front end: enough
// to find top-level declarations, their source, their imports and what they
// reference. It does not type-check; it needs no npm packages.

// TSParam is one parameter of a TypeScript function.
type TSParam struct {
	Name     string
	Type     string // "" when untyped (plain JS)
	Optional bool
	Default  string
	Rest     bool
}

type tsLits struct {
	strs []string
	nums []float64
}

// lexTS returns two same-length views of src: masked (strings, comments and
// regex literals blanked; template ${…} code kept) and noComments (comments
// blanked, strings kept). It also collects string and number literals.
func lexTS(src string) (masked, noComments string, lits tsLits) {
	m := []byte(src)
	nc := []byte(src)
	blank := func(buf []byte, from, to int) {
		for k := from; k < to && k < len(buf); k++ {
			if buf[k] != '\n' {
				buf[k] = ' '
			}
		}
	}
	type frame struct{ depth int } // a ${ … } inside a template literal
	var stack []frame
	braceDepth := 0
	lastSig := byte(0) // last significant code char, for regex detection
	lastWord := ""
	i := 0
	n := len(src)
	readTemplate := func(start int) int {
		// scans template text from start (just after ` or }) to the closing `
		// or to a ${; returns the index after the stop token and pushes frames.
		j := start
		var sb strings.Builder
		for j < n {
			c := src[j]
			if c == '\\' {
				j += 2
				continue
			}
			if c == '`' {
				blank(m, start, j)
				if s := sb.String(); len(s) < 40 {
					lits.strs = append(lits.strs, s)
				}
				return j + 1
			}
			if c == '$' && j+1 < n && src[j+1] == '{' {
				blank(m, start, j)
				stack = append(stack, frame{braceDepth})
				braceDepth++
				return j + 2
			}
			sb.WriteByte(c)
			j++
		}
		blank(m, start, n)
		return n
	}
	for i < n {
		c := src[i]
		switch {
		case c == '/' && i+1 < n && src[i+1] == '/':
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				j = n - i
			}
			blank(m, i, i+j)
			blank(nc, i, i+j)
			i += j
			continue
		case c == '/' && i+1 < n && src[i+1] == '*':
			j := strings.Index(src[i+2:], "*/")
			end := n
			if j >= 0 {
				end = i + 2 + j + 2
			}
			blank(m, i, end)
			blank(nc, i, end)
			i = end
			continue
		case c == '\'' || c == '"':
			j := i + 1
			for j < n && src[j] != c && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			if j < n {
				if s, err := strconv.Unquote(`"` + strings.ReplaceAll(src[i+1:j], `"`, `\"`) + `"`); err == nil && len(s) < 40 {
					lits.strs = append(lits.strs, s)
				} else if len(src[i+1:j]) < 40 {
					lits.strs = append(lits.strs, src[i+1:j])
				}
			}
			blank(m, i+1, j)
			i = j + 1
			lastSig = c
			continue
		case c == '`':
			i = readTemplate(i + 1)
			lastSig = '`'
			continue
		case c == '/':
			// Regex literal if it cannot be division.
			if strings.IndexByte("(,=:[!&|?{};+-*%<>~^", lastSig) >= 0 || lastSig == 0 ||
				lastWord == "return" || lastWord == "typeof" || lastWord == "case" {
				j := i + 1
				inClass := false
				for j < n && src[j] != '\n' {
					if src[j] == '\\' {
						j += 2
						continue
					}
					if src[j] == '[' {
						inClass = true
					} else if src[j] == ']' {
						inClass = false
					} else if src[j] == '/' && !inClass {
						break
					}
					j++
				}
				j++
				for j < n && (src[j] >= 'a' && src[j] <= 'z') {
					j++
				}
				blank(m, i+1, j-1)
				i = j
				lastSig = '/'
				continue
			}
		case c == '{':
			braceDepth++
		case c == '}':
			if len(stack) > 0 && stack[len(stack)-1].depth == braceDepth-1 {
				stack = stack[:len(stack)-1]
				braceDepth--
				i = readTemplate(i + 1)
				lastSig = '`'
				continue
			}
			braceDepth--
		}
		if isIdentStart(c) {
			j := i
			for j < n && isIdentPart(src[j]) {
				j++
			}
			lastWord = src[i:j]
			lastSig = 'a'
			i = j
			continue
		}
		if c >= '0' && c <= '9' {
			j := i
			for j < n && (isIdentPart(src[j]) || src[j] == '.') {
				j++
			}
			if v, err := strconv.ParseFloat(strings.ReplaceAll(src[i:j], "_", ""), 64); err == nil {
				lits.nums = append(lits.nums, v)
			}
			lastSig = '0'
			lastWord = ""
			i = j
			continue
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			lastSig = c
			lastWord = ""
		}
		i++
	}
	return string(m), string(nc), lits
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
func isIdentPart(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

// matchClose returns the index just after the bracket that closes the one at
// open (in masked text), or -1.
func matchClose(m string, open int) int {
	depth := 0
	for i := open; i < len(m); i++ {
		switch m[i] {
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

var stmtStart = regexp.MustCompile(`^(export|import|function|const|let|var|class|interface|type|enum|async|declare|abstract|@)\b`)

// stmtEnd finds the end of a statement starting at i: a ';' at depth 0, or a
// newline at depth 0 followed by something that starts a new statement.
func stmtEnd(m string, i int) int {
	depth := 0
	for j := i; j < len(m); j++ {
		switch m[j] {
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			depth--
		case ';':
			if depth == 0 {
				return j + 1
			}
		case '\n':
			if depth == 0 {
				rest := strings.TrimLeft(m[j+1:], " \t\r\n")
				if rest == "" || stmtStart.MatchString(rest) {
					// Do not split "x = a\n  .b()" style continuations.
					prev := strings.TrimRight(m[i:j], " \t\r")
					if prev != "" && !strings.HasSuffix(prev, "=") && !strings.HasSuffix(prev, "=>") &&
						!strings.HasSuffix(prev, ",") && !strings.HasSuffix(prev, "(") {
						return j
					}
				}
			}
		}
	}
	return len(m)
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

func readWord(s string, i int) (string, int) {
	i = skipSpace(s, i)
	j := i
	for j < len(s) && isIdentPart(s[j]) {
		j++
	}
	return s[i:j], j
}

func normalizeTS(s string) string { return strings.Join(strings.Fields(s), " ") }

func hashText(s string) string {
	sum := sha256.Sum256([]byte(normalizeTS(s)))
	return string(sum[:8])
}

var (
	importRe       = regexp.MustCompile(`^import\s+(type\s+)?([\s\S]*?)\s*from\s*['"]([^'"]+)['"]`)
	importBareRe   = regexp.MustCompile(`^import\s*['"]([^'"]+)['"]`)
	exportFromRe   = regexp.MustCompile(`^export\s+(type\s+)?(\*(?:\s+as\s+\w+)?|\{[^}]*\})\s*from\s*['"]([^'"]+)['"]`)
	exportListRe   = regexp.MustCompile(`^export\s+(type\s+)?\{([^}]*)\}`)
	identRe        = regexp.MustCompile(`[A-Za-z_$][\w$]*`)
	tsExts         = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}
	tsSkipDirs     = map[string]bool{"node_modules": true, ".next": true, "dist": true, "build": true, "coverage": true, "out": true, "vendor": true, ".turbo": true}
	tsTestFileRe   = regexp.MustCompile(`(\.test|\.spec)\.[cm]?[jt]sx?$`)
	tsSourceFileRe = regexp.MustCompile(`\.[cm]?[jt]sx?$`)
)

type tsFile struct {
	rel      string
	src      string
	masked   string
	nocom    string
	imports  map[string]string // local name → "file#name" (or "file#*" for namespaces)
	starFrom []string          // export * from …
	lits     tsLits
}

// TSFiles lists source files (not tests, not .d.ts) under dir.
func TSFiles(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && (tsSkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".") || d.Name() == "__tests__") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !tsSourceFileRe.MatchString(name) || strings.HasSuffix(name, ".d.ts") || tsTestFileRe.MatchString(name) {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(out)
	return out
}

// resolveTSImport maps an import specifier to a repo-relative source file.
func resolveTSImport(from, spec string, exists map[string]bool, hasSrc bool) string {
	var base string
	switch {
	case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
		base = path.Join(path.Dir(from), spec)
	case strings.HasPrefix(spec, "@/") || strings.HasPrefix(spec, "~/"):
		base = spec[2:]
		if hasSrc {
			base = "src/" + base
		}
	default:
		return "" // package import
	}
	cands := []string{base}
	for _, e := range tsExts {
		cands = append(cands, base+e)
	}
	for _, e := range tsExts {
		cands = append(cands, base+"/index"+e)
	}
	for _, js := range []string{".js", ".mjs", ".cjs", ".jsx"} {
		if strings.HasSuffix(base, js) {
			stem := strings.TrimSuffix(base, js)
			cands = append(cands, stem+".ts", stem+".tsx", stem+".mts", stem+".cts")
		}
	}
	for _, c := range cands {
		if exists[c] {
			return c
		}
	}
	return ""
}

func tsKey(file, name string) string { return "ts:" + file + "#" + name }

// ParseTS adds every top-level TS/JS declaration under dir to c.
func ParseTS(dir string, c *Code) error {
	files := TSFiles(dir)
	exists := map[string]bool{}
	for _, f := range files {
		exists[f] = true
	}
	_, err := os.Stat(filepath.Join(dir, "src"))
	hasSrc := err == nil
	if c.TSLits == nil {
		c.TSLits = map[string]tsLits{}
	}
	if c.Aliases == nil {
		c.Aliases = map[string]string{}
	}
	var parsed []*tsFile
	for _, rel := range files {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			continue
		}
		f := &tsFile{rel: rel, src: string(b), imports: map[string]string{}}
		f.masked, f.nocom, f.lits = lexTS(f.src)
		c.TSLits[rel] = f.lits
		parseTSFile(f, c, exists, hasSrc)
		parsed = append(parsed, f)
	}
	// References, now that every file's declarations are known.
	for _, f := range parsed {
		for _, s := range c.Symbols {
			if s.Lang != "ts" || s.File != f.rel {
				continue
			}
			s.Refs = tsRefs(s, f, c)
		}
	}
	return nil
}

func parseTSFile(f *tsFile, c *Code, exists map[string]bool, hasSrc bool) {
	m, src := f.masked, f.src
	i := 0
	add := func(s *Symbol) {
		if s.Exported && s.ExportAs == "" {
			s.ExportAs = s.Name
		}
		s.Lang, s.File, s.Key = "ts", f.rel, tsKey(f.rel, s.Name)
		s.Hash = hashText(s.Text)
		c.Symbols[s.Key] = s
	}
	for {
		i = skipSpace(m, i)
		if i >= len(m) {
			return
		}
		rest := src[i:]
		start := i
		// Imports and re-exports are matched on the original text so that
		// specifiers (which are blanked in the masked view) can be read.
		if strings.HasPrefix(m[i:], "import") && !strings.HasPrefix(m[i:], "import(") && !strings.HasPrefix(m[i:], "import.") {
			if mm := importRe.FindStringSubmatchIndex(rest); mm != nil {
				clause := rest[mm[4]:mm[5]]
				target := resolveTSImport(f.rel, rest[mm[6]:mm[7]], exists, hasSrc)
				if target != "" {
					addImportClause(f, clause, target)
				}
				i += mm[1]
				continue
			}
			if mm := importBareRe.FindStringIndex(rest); mm != nil {
				i += mm[1]
				continue
			}
		}
		if mm := exportFromRe.FindStringSubmatchIndex(rest); mm != nil {
			what := rest[mm[4]:mm[5]]
			target := resolveTSImport(f.rel, rest[mm[6]:mm[7]], exists, hasSrc)
			if target != "" {
				if strings.HasPrefix(what, "*") {
					if parts := strings.Fields(what); len(parts) == 3 {
						c.Aliases[tsKey(f.rel, parts[2])] = tsKey(target, "*")
					} else {
						f.starFrom = append(f.starFrom, target)
						c.TSStars = append(c.TSStars, [2]string{f.rel, target})
					}
				} else {
					for _, item := range splitTop(strings.Trim(what, "{} \n"), ',') {
						from, to := aliasPair(item)
						if from != "" {
							c.Aliases[tsKey(f.rel, to)] = tsKey(target, from)
						}
					}
				}
			}
			i += mm[1]
			continue
		}
		if mm := exportListRe.FindStringSubmatchIndex(rest); mm != nil {
			for _, item := range splitTop(rest[mm[4]:mm[5]], ',') {
				from, to := aliasPair(item)
				if from == "" {
					continue
				}
				if to != from {
					c.Aliases[tsKey(f.rel, to)] = tsKey(f.rel, from)
				}
				c.pendingExports = append(c.pendingExports, [2]string{tsKey(f.rel, from), to})
			}
			i += mm[1]
			continue
		}

		exported, isDefault := false, false
		w, j := readWord(m, i)
		if w == "export" {
			exported = true
			w, j = readWord(m, j)
			if w == "default" {
				isDefault = true
				w, j = readWord(m, j)
			}
		}
		for w == "declare" || w == "abstract" {
			w, j = readWord(m, j)
		}
		async := false
		if w == "async" {
			async = true
			w, j = readWord(m, j)
		}
		_ = async
		switch w {
		case "function":
			k := skipSpace(m, j)
			if k < len(m) && m[k] == '*' {
				k++
			}
			name, k2 := readWord(m, k)
			if name == "" {
				name = "default"
			}
			end, params, generic, ok := tsFunctionTail(m, k2)
			if !ok {
				i = stmtEnd(m, start)
				continue
			}
			s := &Symbol{Name: name, Kind: "func", Exported: exported, Text: f.nocom[start:end]}
			if isDefault {
				s.ExportAs = "default"
			}
			if !generic {
				s.TSParams = parseTSParams(src[params[0]:params[1]], m[params[0]:params[1]])
				s.TSSig = normalizeTS(src[params[0]:params[1]])
			} else {
				s.TSSig = "<generic>"
			}
			add(s)
			if isDefault {
				c.Aliases[tsKey(f.rel, "default")] = s.Key
			}
			i = end
		case "const", "let", "var":
			name, k := readWord(m, j)
			end := stmtEnd(m, start)
			if name == "" { // destructuring
				i = end
				continue
			}
			s := &Symbol{Name: name, Kind: "var", Exported: exported, Text: f.nocom[start:end]}
			if eq := strings.IndexByte(m[k:end], '='); eq >= 0 {
				initStart := skipSpace(m, k+eq+1)
				tsArrow(s, src, m, initStart, end)
			}
			add(s)
			i = end
		case "class", "interface", "enum":
			name, k := readWord(m, j)
			ob := strings.IndexByte(m[k:], '{')
			if ob < 0 {
				i = stmtEnd(m, start)
				continue
			}
			end := matchClose(m, k+ob)
			if end < 0 {
				end = len(m)
			}
			kind := "type"
			if w == "class" {
				kind = "class"
			}
			if name == "" {
				name = "default"
			}
			s := &Symbol{Name: name, Kind: kind, Exported: exported, Text: f.nocom[start:end]}
			if isDefault {
				s.ExportAs = "default"
			}
			add(s)
			if isDefault {
				c.Aliases[tsKey(f.rel, "default")] = s.Key
			}
			i = end
		case "type":
			name, _ := readWord(m, j)
			end := stmtEnd(m, start)
			if name != "" {
				add(&Symbol{Name: name, Kind: "type", Exported: exported, Text: f.nocom[start:end]})
			}
			i = end
		default:
			end := stmtEnd(m, start)
			if isDefault && end > j { // export default <expression>
				add(&Symbol{Name: "default", Kind: "var", Exported: true, ExportAs: "default", Text: f.nocom[start:end]})
			}
			if end <= i {
				end = i + 1
			}
			i = end
		}
	}
}

// tsFunctionTail parses "(params): ret { body }" starting at k (just after
// the function name). It returns the end of the body and the params span.
func tsFunctionTail(m string, k int) (end int, params [2]int, generic, ok bool) {
	k = skipSpace(m, k)
	if k < len(m) && m[k] == '<' {
		generic = true
		depth := 0
		for ; k < len(m); k++ {
			if m[k] == '<' {
				depth++
			} else if m[k] == '>' && m[k-1] != '=' {
				depth--
				if depth == 0 {
					k++
					break
				}
			}
		}
		k = skipSpace(m, k)
	}
	if k >= len(m) || m[k] != '(' {
		return 0, params, generic, false
	}
	pe := matchClose(m, k)
	if pe < 0 {
		return 0, params, generic, false
	}
	params = [2]int{k + 1, pe - 1}
	q := skipSpace(m, pe)
	if q < len(m) && m[q] == ':' { // return type
		q = skipSpace(m, q+1)
		if q < len(m) && m[q] == '{' {
			if e := matchClose(m, q); e > 0 {
				q = e
			}
		}
	}
	for q < len(m) && m[q] != '{' && m[q] != ';' && m[q] != '\n' {
		q++
	}
	// Return types such as Promise<Foo> may contain nothing but text; allow a
	// newline before the brace.
	q2 := skipSpace(m, q)
	if q2 < len(m) && m[q2] == '{' {
		q = q2
	}
	if q >= len(m) || m[q] != '{' {
		return 0, params, generic, false // overload signature or declare
	}
	be := matchClose(m, q)
	if be < 0 {
		be = len(m)
	}
	return be, params, generic, true
}

// tsArrow recognises const f = (…) => … and const f = function (…) {…}.
func tsArrow(s *Symbol, src, m string, at, end int) {
	w, k := readWord(m, at)
	if w == "async" {
		at = skipSpace(m, k)
		w, k = readWord(m, at)
	}
	if w == "function" {
		name, k2 := readWord(m, k)
		_ = name
		if _, params, generic, ok := tsFunctionTail(m, k2); ok {
			s.Kind = "func"
			if generic {
				s.TSSig = "<generic>"
			} else {
				s.TSParams = parseTSParams(src[params[0]:params[1]], m[params[0]:params[1]])
				s.TSSig = normalizeTS(src[params[0]:params[1]])
			}
		}
		return
	}
	if at < len(m) && m[at] == '<' {
		if strings.Contains(m[at:end], "=>") {
			s.Kind, s.TSSig = "func", "<generic>"
		}
		return
	}
	if at < len(m) && m[at] == '(' {
		pe := matchClose(m, at)
		if pe < 0 || pe > end {
			return
		}
		q := skipSpace(m, pe)
		if q < len(m) && m[q] == ':' { // return type before =>
			arrow := strings.Index(m[q:end], "=>")
			if arrow < 0 {
				return
			}
			q += arrow
		}
		if strings.HasPrefix(m[q:], "=>") {
			s.Kind = "func"
			s.TSParams = parseTSParams(src[at+1:pe-1], m[at+1:pe-1])
			s.TSSig = normalizeTS(src[at+1 : pe-1])
		}
		return
	}
	if w != "" && strings.HasPrefix(strings.TrimLeft(m[k:end], " \t"), "=>") {
		s.Kind = "func"
		s.TSParams = []TSParam{{Name: w}}
		s.TSSig = w
	}
}

// splitTop splits s on sep at bracket depth 0 (ignoring "=>").
func splitTop(s string, sep byte) []string {
	var out []string
	depth, last := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			depth--
		case '<':
			depth++
		case '>':
			if i == 0 || s[i-1] != '=' {
				depth--
			}
		default:
			if s[i] == sep && depth == 0 {
				out = append(out, s[last:i])
				last = i + 1
			}
		}
	}
	out = append(out, s[last:])
	var clean []string
	for _, x := range out {
		if t := strings.TrimSpace(x); t != "" {
			clean = append(clean, t)
		}
	}
	return clean
}

func aliasPair(item string) (from, to string) {
	item = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item), "type "))
	parts := strings.Fields(item)
	switch {
	case len(parts) == 1:
		return parts[0], parts[0]
	case len(parts) == 3 && parts[1] == "as":
		return parts[0], parts[2]
	}
	return "", ""
}

func addImportClause(f *tsFile, clause, target string) {
	clause = strings.TrimSpace(clause)
	if strings.HasPrefix(clause, "*") {
		if parts := strings.Fields(clause); len(parts) == 3 {
			f.imports[parts[2]] = tsKey(target, "*")
		}
		return
	}
	brace := strings.IndexByte(clause, '{')
	def := clause
	if brace >= 0 {
		def = clause[:brace]
		inner := strings.Trim(clause[brace:], "{} \n")
		for _, item := range splitTop(inner, ',') {
			from, to := aliasPair(item)
			if from != "" {
				f.imports[to] = tsKey(target, from)
			}
		}
	}
	def = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(def), ","))
	if def != "" && !strings.Contains(def, " ") {
		f.imports[def] = tsKey(target, "default")
	}
}

func parseTSParams(src, m string) []TSParam {
	var out []TSParam
	// Split on the masked text (so commas in strings do not count), then
	// read each piece from the original.
	pos := 0
	for _, piece := range splitTop(m, ',') {
		idx := strings.Index(m[pos:], piece)
		if idx < 0 {
			break
		}
		orig := src[pos+idx : pos+idx+len(piece)]
		pos += idx + len(piece)
		p := TSParam{}
		text := strings.TrimSpace(orig)
		for _, mod := range []string{"public ", "private ", "protected ", "readonly "} {
			text = strings.TrimPrefix(text, mod)
		}
		if strings.HasPrefix(text, "...") {
			p.Rest = true
			text = text[3:]
		}
		// default value
		if eq := topIndex(text, '='); eq >= 0 {
			p.Default = strings.TrimSpace(text[eq+1:])
			text = strings.TrimSpace(text[:eq])
		}
		if colon := topIndex(text, ':'); colon >= 0 {
			p.Type = strings.TrimSpace(text[colon+1:])
			text = strings.TrimSpace(text[:colon])
		}
		if strings.HasSuffix(text, "?") {
			p.Optional = true
			text = strings.TrimSuffix(text, "?")
		}
		if p.Default != "" {
			p.Optional = true
		}
		p.Name = text
		out = append(out, p)
	}
	return out
}

// topIndex finds sep at depth 0, skipping "=>" and "==".
func topIndex(s string, sep byte) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '{', '[', '<':
			if s[i] == '<' && sep == '=' {
				depth++
				continue
			}
			if s[i] != '<' {
				depth++
			}
		case ')', '}', ']', '>':
			if s[i] == '>' {
				if sep == '=' && (i == 0 || s[i-1] != '=') {
					depth--
				}
				continue
			}
			depth--
		case sep:
			if depth != 0 {
				continue
			}
			if sep == '=' && ((i+1 < len(s) && (s[i+1] == '>' || s[i+1] == '=')) || (i > 0 && (s[i-1] == '=' || s[i-1] == '!' || s[i-1] == '<' || s[i-1] == '>'))) {
				continue
			}
			return i
		}
	}
	return -1
}

// tsRefs lists the symbols a TS declaration mentions.
func tsRefs(s *Symbol, f *tsFile, c *Code) []string {
	// Find the declaration's span in the masked file view.
	start := strings.Index(f.nocom, s.Text)
	if start < 0 {
		return nil
	}
	m := f.masked[start : start+len(s.Text)]
	refs := map[string]bool{}
	for _, loc := range identRe.FindAllStringIndex(m, -1) {
		name := m[loc[0]:loc[1]]
		if name == s.Name {
			continue
		}
		// property access: only follow namespace imports (ns.fn)
		p := loc[0] - 1
		for p >= 0 && (m[p] == ' ' || m[p] == '\n' || m[p] == '\t') {
			p--
		}
		if p >= 0 && m[p] == '.' && (p == 0 || m[p-1] != '.') {
			q := p - 1
			for q >= 0 && (m[q] == ' ' || m[q] == '\n') {
				q--
			}
			e := q + 1
			for q >= 0 && isIdentPart(m[q]) {
				q--
			}
			if t := f.imports[m[q+1:e]]; strings.HasSuffix(t, "#*") {
				if k := c.ResolveTS(strings.TrimSuffix(t, "*") + name); k != "" {
					refs[k] = true
				}
			}
			continue
		}
		if k := tsKey(f.rel, name); c.Symbols[k] != nil {
			refs[k] = true
			continue
		}
		if t, ok := f.imports[name]; ok {
			if k := c.ResolveTS(t); k != "" {
				refs[k] = true
			}
		}
	}
	return sortedSet(refs)
}

// ResolveTS follows aliases and `export *` to a declared symbol key.
func (c *Code) ResolveTS(key string) string {
	for depth := 0; depth < 8; depth++ {
		if c.Symbols[key] != nil {
			return key
		}
		if a, ok := c.Aliases[key]; ok {
			key = a
			continue
		}
		// export * from …
		file, name := splitTSKey(key)
		found := ""
		for _, st := range c.TSStars {
			if st[0] == file {
				if k := c.ResolveTS(tsKey(st[1], name)); k != "" {
					found = k
					break
				}
			}
		}
		return found
	}
	return ""
}

func splitTSKey(key string) (file, name string) {
	k := strings.TrimPrefix(key, "ts:")
	i := strings.LastIndexByte(k, '#')
	if i < 0 {
		return k, ""
	}
	return k[:i], k[i+1:]
}

// finishTS applies `export { x as y }` lists, which may precede x.
func (c *Code) finishTS() {
	for _, pe := range c.pendingExports {
		if s := c.Symbols[pe[0]]; s != nil {
			s.Exported, s.ExportAs = true, pe[1]
		}
	}
	c.pendingExports = nil
}
