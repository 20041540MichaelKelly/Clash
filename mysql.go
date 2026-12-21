package clash

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// sqlOp is one runner step; Mode "" must succeed, "data" failures become notes, "error" fails with Note.
type sqlOp struct {
	SQL  string `json:"sql,omitempty"`
	Mode string `json:"mode,omitempty"`
	Note string `json:"note,omitempty"`
	Stmt string `json:"stmt,omitempty"` // the MySQL statement, for failure reports
}

type runnerMigration struct {
	ID  string  `json:"id"`
	SQL string  `json:"sql"`
	Ops []sqlOp `json:"ops,omitempty"`
}

// runnerMigrations shares one translator across the list: later migrations refer to earlier tables.
func runnerMigrations(migs []Migration) []runnerMigration {
	var tr *mysqlTranslator
	out := make([]runnerMigration, len(migs))
	for i, m := range migs {
		if m.Dialect != "mysql" {
			out[i] = runnerMigration{ID: m.ID, SQL: m.SQL}
			continue
		}
		if tr == nil {
			tr = newMySQLTranslator()
		}
		out[i] = runnerMigration{ID: m.ID, Ops: tr.migration(m.SQL)}
	}
	return out
}

var (
	mysqlLock   = regexp.MustCompile(`(?m)^\s*provider\s*=\s*"mysql"`)
	mysqlSyntax = regexp.MustCompile(`(?i)\bENGINE\s*=|\bAUTO_INCREMENT\b|\)\s*DEFAULT\s+CHARACTER\s+SET\b`)
)

// migrationDialect reads Prisma's migration_lock.toml, else sniffs MySQL-only syntax.
func migrationDialect(dir string, migs []Migration) string {
	if b, err := os.ReadFile(filepath.Join(dir, "migration_lock.toml")); err == nil {
		if mysqlLock.Match(b) {
			return "mysql"
		}
		return ""
	}
	for _, m := range migs {
		if strings.Contains(m.SQL, "`") && mysqlSyntax.MatchString(m.SQL) {
			return "mysql"
		}
	}
	return ""
}

// skipQuoted returns the index just after the quoted run starting at i.
func skipQuoted(s string, i int) int {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == '\\' && q != '`':
			j++
		case s[j] == q:
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1
		}
	}
	return len(s)
}

// splitSQL splits a MySQL script into statements, dropping comments.
func splitSQL(sql string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			j := skipQuoted(sql, i)
			cur.WriteString(sql[i:j])
			i = j - 1
		case c == '#' || c == '-' && strings.HasPrefix(sql[i:], "--"):
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
			cur.WriteByte('\n')
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			if end := strings.Index(sql[i+2:], "*/"); end < 0 {
				i = len(sql)
			} else {
				i += end + 3
			}
			cur.WriteByte(' ')
		case c == ';':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// sqlList splits on commas outside brackets and quotes.
func sqlList(s string) []string {
	var out []string
	add := func(p string) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"', '`':
			i = skipQuoted(s, i) - 1
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				add(s[start:i])
				start = i + 1
			}
		}
	}
	add(s[start:])
	return out
}

// matchParen returns the index just after the ')' closing s[open], or -1.
func matchParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\'', '"', '`':
			i = skipQuoted(s, i) - 1
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

func unquoteID(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '`' || s[0] == '"' || s[0] == '[') {
		return s[1 : len(s)-1]
	}
	return s
}

func qi(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// unquoteString decodes a MySQL string literal.
func unquoteString(s string) string {
	q, in := s[0], s[1:len(s)-1]
	var b strings.Builder
	for i := 0; i < len(in); i++ {
		c := in[i]
		if c == '\\' && i+1 < len(in) {
			i++
			c = in[i]
		} else if c == q && i+1 < len(in) && in[i+1] == q {
			i++
		}
		b.WriteByte(c)
	}
	return b.String()
}

// sqlTokens splits SQL into words, quoted runs, bracketed groups and commas.
func sqlTokens(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '\'' || c == '"' || c == '`':
			j := skipQuoted(s, i)
			out = append(out, s[i:j])
			i = j
		case c == '(':
			j := matchParen(s, i)
			if j < 0 {
				j = len(s)
			}
			out = append(out, s[i:j])
			i = j
		case c == ',' || c == ')':
			out = append(out, s[i:i+1])
			i++
		default:
			j := i
			for j < len(s) && !strings.ContainsRune(" \t\n\r'\"`(),", rune(s[j])) {
				j++
			}
			out = append(out, s[i:j])
			i = j
		}
	}
	return out
}

func word(toks []string, i int) string {
	if i < 0 || i >= len(toks) {
		return ""
	}
	w := strings.ToUpper(toks[i])
	if k := strings.IndexByte(w, '='); k > 0 {
		w = w[:k]
	}
	return w
}

func isGroup(t string) bool { return strings.HasPrefix(t, "(") }

func groupInner(t string) string { return strings.TrimSuffix(strings.TrimPrefix(t, "("), ")") }

var timeFunc = map[string]bool{"CURRENT_TIMESTAMP": true, "NOW": true, "LOCALTIMESTAMP": true, "LOCALTIME": true, "CURRENT_TIME": true, "CURRENT_DATE": true}

// colDef rewrites a MySQL column definition (after the name) for SQLite.
func colDef(toks []string) string {
	if len(toks) == 0 {
		return ""
	}
	typ, i := toks[0], 1
	if i < len(toks) && isGroup(toks[i]) {
		if u := strings.ToUpper(typ); u == "ENUM" || u == "SET" {
			vals := sqlList(groupInner(toks[i]))
			typ = qi(u + "(" + strings.Join(vals, ", ") + ")")
		} else {
			typ += toks[i]
		}
		i++
	}
	out := []string{typ}
	for ; i < len(toks); i++ {
		switch w := word(toks, i); {
		case w == "AUTO_INCREMENT" || w == "UNSIGNED" || w == "SIGNED" || w == "ZEROFILL" || w == "FIRST" || w == "VISIBLE" || w == "INVISIBLE":
		case w == "KEY" && word(toks, i-1) == "UNIQUE":
		case w == "CHARACTER" && word(toks, i+1) == "SET":
			i += 2
		case w == "CHARSET" || w == "COLLATE" || w == "COMMENT" || w == "AFTER" || w == "COLUMN_FORMAT" || w == "STORAGE":
			i++
		case w == "ON" && word(toks, i+1) == "UPDATE" && timeFunc[word(toks, i+2)]:
			i += 2
			if i+1 < len(toks) && isGroup(toks[i+1]) {
				i++
			}
		case timeFunc[w]:
			if w == "NOW" || w == "LOCALTIMESTAMP" || w == "LOCALTIME" {
				w = "CURRENT_TIMESTAMP"
			}
			out = append(out, w)
			if i+1 < len(toks) && isGroup(toks[i+1]) {
				i++
			}
		default:
			out = append(out, toks[i])
		}
	}
	return strings.Join(out, " ")
}

// indexParts normalizes "(`a`(10) DESC, `b`)" to `"a" DESC`, `"b"` and names a, b.
func indexParts(group string) (parts, names []string) {
	for _, c := range sqlList(groupInner(group)) {
		t := sqlTokens(c)
		if len(t) == 0 || isGroup(t[0]) {
			parts = append(parts, c)
			continue
		}
		name := unquoteID(t[0])
		part := qi(name)
		if word(t, len(t)-1) == "DESC" {
			part += " DESC"
		}
		parts, names = append(parts, part), append(names, name)
	}
	return parts, names
}

type shadowCol struct{ name, def, from string }

type shadowIndex struct {
	name, sqlName string
	unique        bool
	parts, cols   []string
}

// shadowTable mirrors a replayed table so MySQL-only ALTERs can be applied by rebuilding it.
type shadowTable struct {
	name        string
	cols        []shadowCol
	pk          string
	constraints []shadowConstraint
	indexes     []*shadowIndex
	fkNames     map[string]bool // every foreign key ever added: MySQL may have indexed it implicitly
}

type shadowConstraint struct{ name, sql string }

func (t *shadowTable) clone() *shadowTable {
	c := *t
	c.cols = append([]shadowCol(nil), t.cols...)
	c.constraints = append([]shadowConstraint(nil), t.constraints...)
	c.indexes = nil
	for _, ix := range t.indexes {
		cp := *ix
		cp.parts, cp.cols = append([]string(nil), ix.parts...), append([]string(nil), ix.cols...)
		c.indexes = append(c.indexes, &cp)
	}
	c.fkNames = map[string]bool{}
	for k := range t.fkNames {
		c.fkNames[k] = true
	}
	return &c
}

func (t *shadowTable) col(name string) int {
	for i, c := range t.cols {
		if strings.EqualFold(c.name, name) {
			return i
		}
	}
	return -1
}

func (t *shadowTable) index(name string) int {
	for i, ix := range t.indexes {
		if strings.EqualFold(ix.name, name) {
			return i
		}
	}
	return -1
}

func (t *shadowTable) createSQL(name string) string {
	var el []string
	for _, c := range t.cols {
		el = append(el, qi(c.name)+" "+c.def)
	}
	if t.pk != "" {
		el = append(el, t.pk)
	}
	for _, c := range t.constraints {
		el = append(el, c.sql)
	}
	return "CREATE TABLE " + qi(name) + " (" + strings.Join(el, ", ") + ")"
}

func (ix *shadowIndex) createSQL(table string) string {
	kw := "CREATE INDEX "
	if ix.unique {
		kw = "CREATE UNIQUE INDEX "
	}
	return kw + qi(ix.sqlName) + " ON " + qi(table) + " (" + strings.Join(ix.parts, ", ") + ")"
}

// rebuildOps recreates table src as its shadow t, copying the rows over.
func rebuildOps(src string, t *shadowTable) []sqlOp {
	tmp := t.name + "__clash_rebuild"
	var to, from []string
	for _, c := range t.cols {
		if c.from != "" {
			to, from = append(to, qi(c.name)), append(from, qi(c.from))
		}
	}
	ops := []sqlOp{{SQL: t.createSQL(tmp)}}
	if len(to) > 0 {
		ops = append(ops, sqlOp{SQL: "INSERT OR IGNORE INTO " + qi(tmp) + " (" + strings.Join(to, ", ") + ") SELECT " + strings.Join(from, ", ") + " FROM " + qi(src)})
	}
	ops = append(ops, sqlOp{SQL: "DROP TABLE " + qi(src)}, sqlOp{SQL: "ALTER TABLE " + qi(tmp) + " RENAME TO " + qi(t.name)})
	for _, ix := range t.indexes {
		ops = append(ops, sqlOp{SQL: ix.createSQL(t.name)})
	}
	return ops
}

// settle marks every column as present in the database under its own name.
func (t *shadowTable) settle() {
	for i := range t.cols {
		t.cols[i].from = t.cols[i].name
	}
}

// mysqlTranslator rewrites MySQL statements into steps SQLite can replay.
type mysqlTranslator struct {
	tables   map[string]*shadowTable
	indexes  map[string]string // SQLite index name → table
	started  bool
	vars     map[string]string // @var → string value, for PREPARE
	prepared map[string]string // statement name → SQL
}

func newMySQLTranslator() *mysqlTranslator {
	return &mysqlTranslator{tables: map[string]*shadowTable{}, indexes: map[string]string{}, vars: map[string]string{}, prepared: map[string]string{}}
}

func (tr *mysqlTranslator) migration(sql string) []sqlOp {
	var ops []sqlOp
	if !tr.started {
		tr.started = true
		// Rebuilding a table drops it, which SQLite refuses while rows reference it.
		ops = append(ops, sqlOp{SQL: "PRAGMA foreign_keys = OFF"})
	}
	for _, st := range splitSQL(sql) {
		stmt := strings.SplitN(st, "\n", 2)[0]
		for _, o := range tr.statement(st) {
			if o.Stmt == "" {
				o.Stmt = stmt
			}
			ops = append(ops, o)
		}
	}
	return ops
}

func skipOp(note string) []sqlOp { return []sqlOp{{Mode: "skip", Note: note}} }

func errOp(msg string) []sqlOp { return []sqlOp{{Mode: "error", Note: msg}} }

func (tr *mysqlTranslator) table(name string) *shadowTable {
	for k, t := range tr.tables {
		if strings.EqualFold(k, name) {
			return t
		}
	}
	return nil
}

// sqliteIndexName keeps MySQL's per-table index name unless another table already uses it.
func (tr *mysqlTranslator) sqliteIndexName(table, name string) string {
	if t, ok := tr.indexes[strings.ToLower(name)]; ok && !strings.EqualFold(t, table) {
		return table + "." + name
	}
	return name
}

func (tr *mysqlTranslator) addIndex(t *shadowTable, unique bool, name, group string) *shadowIndex {
	parts, cols := indexParts(group)
	if name == "" && len(cols) > 0 {
		name = cols[0]
	}
	ix := &shadowIndex{name: name, sqlName: tr.sqliteIndexName(t.name, name), unique: unique, parts: parts, cols: cols}
	t.indexes = append(t.indexes, ix)
	tr.indexes[strings.ToLower(ix.sqlName)] = t.name
	return ix
}

const sqlIdent = "(`[^`]+`|\"[^\"]+\"|[\\w$.]+)"

var (
	reCreateTable = regexp.MustCompile(`(?is)^CREATE\s+(?:TEMPORARY\s+)?TABLE\s+(IF\s+NOT\s+EXISTS\s+)?` + sqlIdent + `\s*(.*)$`)
	reAlterTable  = regexp.MustCompile(`(?is)^ALTER\s+(?:ONLINE\s+|IGNORE\s+)?TABLE\s+` + sqlIdent + `\s*(.*)$`)
	reCreateIndex = regexp.MustCompile(`(?is)^CREATE\s+(UNIQUE\s+|FULLTEXT\s+|SPATIAL\s+)?INDEX\s+` + sqlIdent + `\s+(?:USING\s+\w+\s+)?ON\s+` + sqlIdent + `\s*(\(.*\))`)
	reDropIndex   = regexp.MustCompile(`(?is)^DROP\s+INDEX\s+` + sqlIdent + `\s+ON\s+` + sqlIdent)
	reDropTable   = regexp.MustCompile(`(?is)^DROP\s+TABLE\s+(IF\s+EXISTS\s+)?(.*)$`)
	reRenameTable = regexp.MustCompile(`(?is)^` + sqlIdent + `\s+TO\s+` + sqlIdent + `$`)
	reSetVar      = regexp.MustCompile(`(?is)^SET\s+@(\w+)\s*:?=\s*(.*)$`)
	rePrepare     = regexp.MustCompile(`(?is)^PREPARE\s+(\w+)\s+FROM\s+(?:@(\w+)|('.*'))$`)
	reExecute     = regexp.MustCompile(`(?is)^EXECUTE\s+(\w+)`)
	reTimeCall    = regexp.MustCompile(`(?i)\b(?:NOW|CURRENT_TIMESTAMP|LOCALTIMESTAMP)\s*\(\s*\d*\s*\)`)
	reFromDual    = regexp.MustCompile(`(?i)\s+FROM\s+DUAL\b`)
	reOnDuplicate = regexp.MustCompile(`(?is)\s+ON\s+DUPLICATE\s+KEY\s+UPDATE\s+.*$`)
	reInsertHead  = regexp.MustCompile(`(?is)^INSERT\s+(IGNORE\s+)?`)
	reLeadWords   = regexp.MustCompile(`^[A-Za-z_]+(?:\s+[A-Za-z_]+)?`)
)

func (tr *mysqlTranslator) statement(st string) []sqlOp {
	lead := strings.ToUpper(strings.Join(strings.Fields(reLeadWords.FindString(st)), " "))
	first, _, _ := strings.Cut(lead, " ")
	switch {
	case reCreateTable.MatchString(st):
		return tr.createTable(reCreateTable.FindStringSubmatch(st))
	case reAlterTable.MatchString(st):
		m := reAlterTable.FindStringSubmatch(st)
		return tr.alterTable(unquoteID(m[1]), m[2])
	case reCreateIndex.MatchString(st):
		m := reCreateIndex.FindStringSubmatch(st)
		kind := strings.ToUpper(strings.TrimSpace(m[1]))
		if kind == "FULLTEXT" || kind == "SPATIAL" {
			return skipOp(strings.ToLower(kind) + " index")
		}
		t := tr.table(unquoteID(m[3]))
		if t == nil {
			return errOp("no such table: " + unquoteID(m[3]))
		}
		return []sqlOp{{SQL: tr.addIndex(t, kind == "UNIQUE", unquoteID(m[2]), m[4]).createSQL(t.name)}}
	case reDropIndex.MatchString(st):
		m := reDropIndex.FindStringSubmatch(st)
		return tr.alterTable(unquoteID(m[2]), "DROP INDEX "+m[1])
	case reDropTable.MatchString(st):
		m := reDropTable.FindStringSubmatch(st)
		var ops []sqlOp
		for _, n := range sqlList(m[2]) {
			name := unquoteID(n)
			if t := tr.table(name); t != nil {
				tr.dropTable(t)
			} else if m[1] != "" {
				continue
			}
			ops = append(ops, sqlOp{SQL: "DROP TABLE " + qi(name)})
		}
		return ops
	case lead == "RENAME TABLE":
		var ops []sqlOp
		for _, pair := range sqlList(strings.TrimSpace(st[len("RENAME TABLE"):])) {
			if m := reRenameTable.FindStringSubmatch(pair); m != nil {
				ops = append(ops, tr.renameTable(unquoteID(m[1]), unquoteID(m[2]))...)
			}
		}
		return ops
	case first == "INSERT" || first == "REPLACE" || first == "UPDATE" || first == "DELETE" || first == "SELECT" || first == "WITH":
		return []sqlOp{{SQL: mysqlData(st), Mode: "data"}}
	case first == "SET":
		return tr.setVar(st)
	case first == "PREPARE":
		if m := rePrepare.FindStringSubmatch(st); m != nil {
			if m[2] != "" {
				tr.prepared[m[1]] = tr.vars[m[2]]
			} else {
				tr.prepared[m[1]] = unquoteString(m[3])
			}
		}
		return nil
	case first == "EXECUTE":
		m := reExecute.FindStringSubmatch(st)
		if m == nil || tr.prepared[m[1]] == "" {
			return skipOp("dynamic SQL")
		}
		return append([]sqlOp{{Mode: "note", Note: "dynamic SQL replayed assuming its IF conditions hold"}}, tr.statement(tr.prepared[m[1]])...)
	case first == "DEALLOCATE" || lead == "DROP PREPARE":
		return nil
	case first == "ALTER" || first == "USE" || first == "LOCK" || first == "UNLOCK" || first == "START" || first == "BEGIN" || first == "COMMIT":
		return skipOp("session statement " + lead)
	}
	return skipOp("unsupported statement " + lead)
}

func (tr *mysqlTranslator) dropTable(t *shadowTable) {
	for k, v := range tr.indexes {
		if strings.EqualFold(v, t.name) {
			delete(tr.indexes, k)
		}
	}
	delete(tr.tables, t.name)
}

func (tr *mysqlTranslator) renameTable(from, to string) []sqlOp {
	t := tr.table(from)
	if t == nil {
		return errOp("no such table: " + from)
	}
	delete(tr.tables, t.name)
	for k, v := range tr.indexes {
		if strings.EqualFold(v, t.name) {
			tr.indexes[k] = to
		}
	}
	t.name = to
	tr.tables[to] = t
	return []sqlOp{{SQL: "ALTER TABLE " + qi(from) + " RENAME TO " + qi(to)}}
}

// setVar records string values for PREPARE. A fresh database is assumed, so IF(c, a, b) takes a.
func (tr *mysqlTranslator) setVar(st string) []sqlOp {
	m := reSetVar.FindStringSubmatch(st)
	if m == nil {
		return skipOp("session setting")
	}
	val := strings.TrimSpace(m[2])
	if t := sqlTokens(val); len(t) == 2 && word(t, 0) == "IF" && isGroup(t[1]) {
		if args := sqlList(groupInner(t[1])); len(args) == 3 {
			val = args[1]
		}
	}
	if len(val) >= 2 && (val[0] == '\'' || val[0] == '"') {
		tr.vars[m[1]] = unquoteString(val)
		return nil
	}
	return skipOp("session variable")
}

func mysqlData(st string) string {
	st = reFromDual.ReplaceAllString(reTimeCall.ReplaceAllString(st, "CURRENT_TIMESTAMP"), "")
	if m := reInsertHead.FindStringSubmatch(st); m != nil {
		switch {
		case reOnDuplicate.MatchString(st):
			st = "INSERT OR REPLACE " + reOnDuplicate.ReplaceAllString(st, "")[len(m[0]):]
		case m[1] != "":
			st = "INSERT OR IGNORE " + st[len(m[0]):]
		}
	}
	return st
}

// fkSQL rewrites "FOREIGN KEY (a) REFERENCES t (b) ON ..." with SQLite quoting.
func fkSQL(toks []string) string {
	out := make([]string, 0, len(toks))
	for i, t := range toks {
		switch {
		case isGroup(t):
			parts, _ := indexParts(t)
			out = append(out, "("+strings.Join(parts, ", ")+")")
		case word(toks, i-1) == "REFERENCES":
			out = append(out, qi(unquoteID(t)))
		default:
			out = append(out, t)
		}
	}
	return strings.Join(out, " ")
}

func firstGroup(toks []string) string {
	for _, t := range toks {
		if isGroup(t) {
			return t
		}
	}
	return ""
}

// constraintName strips "CONSTRAINT [name]" from a table element.
func constraintName(toks []string) (string, []string) {
	if word(toks, 0) != "CONSTRAINT" {
		return "", toks
	}
	switch word(toks, 1) {
	case "PRIMARY", "UNIQUE", "FOREIGN", "CHECK":
		return "", toks[1:]
	}
	if len(toks) < 2 {
		return "", nil
	}
	return unquoteID(toks[1]), toks[2:]
}

// element applies one CREATE TABLE element (or ALTER TABLE ADD target) to the shadow.
func (tr *mysqlTranslator) element(t *shadowTable, toks []string) (note string, err string) {
	name, rest := constraintName(toks)
	kind := word(rest, 0)
	switch kind {
	case "PRIMARY":
		if t.pk != "" {
			return "", "Multiple primary key defined"
		}
		parts, _ := indexParts(firstGroup(rest))
		t.pk = "PRIMARY KEY (" + strings.Join(parts, ", ") + ")"
		return "", ""
	case "FOREIGN":
		if name == "" {
			_, cols := indexParts(firstGroup(rest))
			name = t.name + "_" + strings.Join(cols, "_") + "_fk"
		}
		for _, c := range t.constraints {
			if strings.EqualFold(c.name, name) {
				return "", "duplicate foreign key constraint name " + name
			}
		}
		t.constraints = append(t.constraints, shadowConstraint{name, "CONSTRAINT " + qi(name) + " " + fkSQL(rest)})
		t.fkNames[strings.ToLower(name)] = true
		return "", ""
	case "CHECK":
		t.constraints = append(t.constraints, shadowConstraint{name, strings.Join(toks, " ")})
		return "", ""
	case "FULLTEXT", "SPATIAL":
		return strings.ToLower(kind) + " index", ""
	case "UNIQUE", "INDEX", "KEY":
		i := 0
		if kind == "UNIQUE" {
			i = 1
		}
		for w := word(rest, i); w == "INDEX" || w == "KEY"; w = word(rest, i) {
			i++
		}
		ixName := name
		if i < len(rest) && !isGroup(rest[i]) && word(rest, i) != "USING" {
			ixName = unquoteID(rest[i])
		}
		group := firstGroup(rest[i:])
		if group == "" {
			return "index without columns", ""
		}
		if ixName != "" && t.index(ixName) >= 0 {
			return "", "Duplicate key name '" + ixName + "'"
		}
		_, cols := indexParts(group)
		for _, c := range cols {
			if t.col(c) < 0 {
				return "", "no such column: " + c
			}
		}
		tr.addIndex(t, kind == "UNIQUE", ixName, group)
		return "", ""
	}
	if len(toks) == 0 {
		return "", ""
	}
	col := unquoteID(toks[0])
	if t.col(col) >= 0 {
		return "", "duplicate column name: " + col
	}
	t.cols = append(t.cols, shadowCol{name: col, def: colDef(toks[1:])})
	return "", ""
}

func (tr *mysqlTranslator) createTable(m []string) []sqlOp {
	name, body := unquoteID(m[2]), strings.TrimSpace(m[3])
	if tr.table(name) != nil {
		if m[1] != "" {
			return skipOp("CREATE TABLE IF NOT EXISTS for an existing table")
		}
		return errOp("table " + qi(name) + " already exists")
	}
	end := -1
	if strings.HasPrefix(body, "(") {
		end = matchParen(body, 0)
	}
	if end < 0 {
		return skipOp("CREATE TABLE without a column list")
	}
	t := &shadowTable{name: name, fkNames: map[string]bool{}}
	var ops []sqlOp
	for _, el := range sqlList(body[1 : end-1]) {
		note, err := tr.element(t, sqlTokens(el))
		if err != "" {
			return errOp(err)
		}
		if note != "" {
			ops = append(ops, skipOp(note)...)
		}
	}
	if strings.TrimSpace(body[end:]) != "" {
		ops = append(ops, skipOp("table options")...)
	}
	t.settle()
	tr.tables[name] = t
	out := []sqlOp{{SQL: t.createSQL(name)}}
	for _, ix := range t.indexes {
		out = append(out, sqlOp{SQL: ix.createSQL(name)})
	}
	return append(out, ops...)
}

// alterTable rebuilds the table from its edited shadow, or only touches indexes when that is all that changed.
func (tr *mysqlTranslator) alterTable(name, actions string) []sqlOp {
	t := tr.table(name)
	if t == nil {
		return errOp("no such table: " + name)
	}
	next := t.clone()
	var notes []sqlOp
	structural := false
	for _, action := range sqlList(actions) {
		note, err, changed := tr.alterAction(next, sqlTokens(action))
		if err != "" {
			return errOp(err)
		}
		if note != "" {
			notes = append(notes, skipOp(note)...)
		}
		structural = structural || changed
	}
	var ops []sqlOp
	for _, ix := range t.indexes {
		if i := next.index(ix.name); i < 0 || !sameIndex(ix, next.indexes[i]) {
			delete(tr.indexes, strings.ToLower(ix.sqlName))
			if !structural {
				ops = append(ops, sqlOp{SQL: "DROP INDEX " + qi(ix.sqlName)})
			}
		}
	}
	if structural {
		ops = rebuildOps(t.name, next)
	} else {
		for _, ix := range next.indexes {
			if i := t.index(ix.name); i < 0 || !sameIndex(t.indexes[i], ix) {
				ops = append(ops, sqlOp{SQL: ix.createSQL(t.name)})
			}
		}
		if !strings.EqualFold(t.name, next.name) {
			ops = append(ops, sqlOp{SQL: "ALTER TABLE " + qi(t.name) + " RENAME TO " + qi(next.name)})
		}
	}
	next.settle()
	tr.dropTable(t)
	tr.tables[next.name] = next
	for _, ix := range next.indexes {
		tr.indexes[strings.ToLower(ix.sqlName)] = next.name
	}
	return append(ops, notes...)
}

func sameIndex(a, b *shadowIndex) bool {
	return a.sqlName == b.sqlName && a.unique == b.unique && strings.Join(a.parts, ",") == strings.Join(b.parts, ",")
}

var reDefault = regexp.MustCompile(`(?is)\s+DEFAULT\s+('(?:[^']|'')*'|\([^)]*\)|\S+)`)

func (t *shadowTable) renameColumn(from, to string) {
	for i := range t.indexes {
		ix := t.indexes[i]
		for j, c := range ix.cols {
			if strings.EqualFold(c, from) {
				ix.cols[j] = to
				ix.parts[j] = strings.Replace(ix.parts[j], qi(c), qi(to), 1)
			}
		}
	}
	for i := range t.constraints {
		t.constraints[i].sql = strings.ReplaceAll(t.constraints[i].sql, qi(from), qi(to))
	}
	t.pk = strings.ReplaceAll(t.pk, qi(from), qi(to))
}

// alterAction applies one ALTER TABLE action; changed means the table must be rebuilt.
func (tr *mysqlTranslator) alterAction(t *shadowTable, toks []string) (note, err string, changed bool) {
	w0, w1 := word(toks, 0), word(toks, 1)
	rest := toks
	if len(rest) > 0 {
		rest = rest[1:]
	}
	if w1 == "COLUMN" {
		rest = rest[1:]
	}
	switch w0 {
	case "ADD":
		_, el := constraintName(rest)
		switch word(el, 0) {
		case "UNIQUE", "INDEX", "KEY", "FULLTEXT", "SPATIAL":
			note, err = tr.element(t, rest)
			return note, err, false
		}
		if len(rest) > 0 && isGroup(rest[0]) {
			for _, col := range sqlList(groupInner(rest[0])) {
				if _, err = tr.element(t, sqlTokens(col)); err != "" {
					return "", err, false
				}
			}
			return "", "", true
		}
		note, err = tr.element(t, rest)
		return note, err, true
	case "MODIFY", "CHANGE":
		if len(rest) == 0 {
			break
		}
		col, newName := unquoteID(rest[0]), unquoteID(rest[0])
		if w0 == "CHANGE" {
			if len(rest) < 2 {
				break
			}
			newName, rest = unquoteID(rest[1]), rest[1:]
		}
		i := t.col(col)
		if i < 0 {
			return "", "no such column: " + col, false
		}
		if !strings.EqualFold(col, newName) && t.col(newName) >= 0 {
			return "", "duplicate column name: " + newName, false
		}
		t.cols[i].name, t.cols[i].def = newName, colDef(rest[1:])
		t.renameColumn(col, newName)
		return "", "", true
	case "ALTER":
		if len(rest) < 2 {
			break
		}
		i := t.col(unquoteID(rest[0]))
		if i < 0 {
			return "", "no such column: " + unquoteID(rest[0]), false
		}
		def := reDefault.ReplaceAllString(t.cols[i].def, "")
		if word(rest, 1) == "SET" && word(rest, 2) == "DEFAULT" {
			def += " DEFAULT " + colDef(append([]string{"X"}, rest[3:]...))[2:]
		}
		t.cols[i].def = def
		return "", "", true
	case "DROP":
		switch w1 {
		case "PRIMARY":
			t.pk = ""
			return "", "", true
		case "FOREIGN", "CONSTRAINT", "CHECK":
			if len(toks) < 3 {
				break
			}
			n := unquoteID(toks[len(toks)-1])
			for i, c := range t.constraints {
				if strings.EqualFold(c.name, n) {
					t.constraints = append(t.constraints[:i], t.constraints[i+1:]...)
					return "", "", true
				}
			}
			return "", "Can't DROP '" + n + "'; check that column/key exists", false
		case "INDEX", "KEY":
			if len(toks) < 3 {
				break
			}
			n := unquoteID(toks[2])
			if i := t.index(n); i >= 0 {
				t.indexes = append(t.indexes[:i], t.indexes[i+1:]...)
				return "", "", false
			}
			if t.fkNames[strings.ToLower(n)] {
				return "implicit foreign key index", "", false
			}
			return "", "Can't DROP '" + n + "'; check that column/key exists", false
		}
		if len(rest) == 0 {
			break
		}
		col := unquoteID(rest[0])
		i := t.col(col)
		if i < 0 {
			return "", "no such column: " + col, false
		}
		t.cols = append(t.cols[:i], t.cols[i+1:]...)
		var keep []*shadowIndex
		for _, ix := range t.indexes {
			if !containsFold(ix.cols, col) {
				keep = append(keep, ix)
			}
		}
		t.indexes = keep
		return "", "", true
	case "RENAME":
		switch w1 {
		case "COLUMN":
			if len(toks) < 5 {
				break
			}
			from, to := unquoteID(toks[2]), unquoteID(toks[4])
			i := t.col(from)
			if i < 0 {
				return "", "no such column: " + from, false
			}
			if t.col(to) >= 0 {
				return "", "duplicate column name: " + to, false
			}
			t.cols[i].name = to
			t.renameColumn(from, to)
			return "", "", true
		case "INDEX", "KEY":
			if len(toks) < 5 {
				break
			}
			i := t.index(unquoteID(toks[2]))
			if i < 0 {
				return "", "Key '" + unquoteID(toks[2]) + "' doesn't exist", false
			}
			ix := *t.indexes[i]
			ix.name = unquoteID(toks[4])
			ix.sqlName = tr.sqliteIndexName(t.name, ix.name)
			t.indexes[i] = &ix
			return "", "", false
		}
		if len(toks) > 1 {
			t.name = unquoteID(toks[len(toks)-1])
			return "", "", false
		}
	case "ALGORITHM", "LOCK", "FORCE":
		return "", "", false
	case "CONVERT", "DEFAULT", "CHARACTER", "CHARSET", "COLLATE", "ENGINE", "AUTO_INCREMENT", "COMMENT", "ROW_FORMAT":
		return "table options", "", false
	}
	return "unsupported ALTER TABLE action " + w0 + " " + w1, "", false
}

func containsFold(xs []string, s string) bool {
	for _, x := range xs {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
