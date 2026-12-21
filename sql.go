package clash

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Migration is one forward migration file.
type Migration struct {
	ID      string `json:"id"`
	SQL     string `json:"sql"`
	Dialect string `json:"dialect,omitempty"` // "mysql", or "" for SQLite/Postgres-style SQL
}

// FindMigrations returns migration sets keyed by their directory: Prisma
// (prisma/migrations/<id>/migration.sql) and plain SQL folders named
// "migrations" (files sorted by name; *.up.sql preferred, *.down.sql ignored).
func FindMigrations(dir string) map[string][]Migration {
	sets := map[string][]Migration{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p != dir && (tsSkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.Name() != "migrations" {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		entries, _ := os.ReadDir(p)
		var migs []Migration
		hasUp := false
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".up.sql") {
				hasUp = true
			}
		}
		for _, e := range entries {
			name := e.Name()
			switch {
			case e.IsDir():
				if b, err := os.ReadFile(filepath.Join(p, name, "migration.sql")); err == nil {
					migs = append(migs, Migration{ID: name, SQL: string(b)})
				}
			case strings.HasSuffix(name, ".sql") && !strings.HasSuffix(name, ".down.sql"):
				if hasUp && !strings.HasSuffix(name, ".up.sql") {
					continue
				}
				if b, err := os.ReadFile(filepath.Join(p, name)); err == nil {
					migs = append(migs, Migration{ID: name, SQL: string(b)})
				}
			}
		}
		if len(migs) > 0 {
			sort.Slice(migs, func(i, j int) bool { return migs[i].ID < migs[j].ID })
			if d := migrationDialect(p, migs); d != "" {
				for i := range migs {
					migs[i].Dialect = d
				}
			}
			sets[rel] = migs
		}
		return filepath.SkipDir
	})
	return sets
}

// SchemaState is the database after applying a sequence of migrations.
type SchemaState struct {
	FailedAt  string            `json:"failedAt"`
	Error     string            `json:"error"`
	Statement string            `json:"statement"`
	Objects   map[string]string `json:"objects"`
	Notes     []string          `json:"notes"`
}

func (s SchemaState) Failed() bool { return s.FailedAt != "" }

// ApplyMigrations runs migrations in order in a scratch SQLite database.
func ApplyMigrations(workDir string, migs []Migration) (SchemaState, error) {
	var st SchemaState
	err := nodeJSON(workDir, "sql.mjs", map[string]any{"migrations": runnerMigrations(migs)}, time.Minute, &st)
	return st, err
}

var dbTitles = map[string]string{
	"note":                 "database checks skipped: a branch's migrations fail on their own",
	"migration-fails":      "a migration fails after merging",
	"deploy-order":         "works on a fresh database, fails in one deploy order",
	"order-dependent":      "the final schema depends on which branch deploys first",
	"schema-unexpected":    "the schema changes in ways neither branch made",
	"schema-lost":          "a branch's schema change is lost",
	"schema-divergent":     "both branches change the same schema object differently",
	"prisma-invalid":       "schema.prisma is invalid after merging",
	"prisma-drift":         "schema.prisma and the migrations disagree after merging",
	"prisma-field-removed": "code uses a Prisma field the other branch removed",
}

// dbFinding builds a database finding; severe ones break the merge.
func dbFinding(kind string, severe bool, where, detail string) Finding {
	sev := Review
	switch {
	case kind == "note":
		sev = Info
	case severe:
		sev = Break
	}
	return Finding{Layer: LayerDatabase, Severity: sev, Kind: kind, Where: where, Title: dbTitles[kind], Detail: detail}
}

func migIDs(ms []Migration) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		out[m.ID] = m.SQL
	}
	return out
}

func added(base, side []Migration) []Migration {
	b := migIDs(base)
	var out []Migration
	for _, m := range side {
		if _, ok := b[m.ID]; !ok {
			out = append(out, m)
		}
	}
	return out
}

func idList(ms []Migration) string {
	var ids []string
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	return strings.Join(ids, ", ")
}

// replay applies migrations in a scratch database, once per distinct list.
// The runner lives in the merge checkout, which is locked while it runs.
func (a *Analyzer) replay(workDir string, ms []Migration) SchemaState {
	key := idList(ms)
	for _, m := range ms {
		key += "\x00" + m.Dialect + "\x00" + m.SQL
	}
	return a.schemas.get(key, func() SchemaState {
		unlock := a.WS.Lock(workDir)
		defer unlock()
		st, err := ApplyMigrations(workDir, ms)
		if err != nil {
			st = SchemaState{FailedAt: "(runner)", Error: err.Error()}
		}
		return st
	})
}

// analyzeSchema checks migrations and Prisma schemas for one pair.
func (a *Analyzer) analyzeSchema(p *pair) []Finding {
	baseDir, leftDir, rightDir, mergeDir := p.base.dir, p.left.dir, p.right.dir, p.merge.dir
	left, right := p.report.Left, p.report.Right
	var out []Finding
	bS, lS, rS, mS := FindMigrations(baseDir), FindMigrations(leftDir), FindMigrations(rightDir), FindMigrations(mergeDir)
	sets := map[string]bool{}
	for k := range lS {
		sets[k] = true
	}
	for k := range rS {
		sets[k] = true
	}
	for _, set := range sortedKeys(sets) {
		B, L, R, M := bS[set], lS[set], rS[set], mS[set]
		newL, newR := added(B, L), added(B, R)
		if len(newL) == 0 || len(newR) == 0 {
			continue // only one branch touches the database: nothing to clash
		}
		apply := func(ms []Migration) SchemaState { return a.replay(mergeDir, ms) }
		sB, sL, sR, sM := apply(B), apply(L), apply(R), apply(M)
		if sL.Failed() || sR.Failed() || sB.Failed() {
			out = append(out, dbFinding("note", false, set, "a branch's migrations fail on their own; database checks skipped"))
			continue
		}
		side := func(id string) string {
			for _, m := range newL {
				if m.ID == id {
					return short(left)
				}
			}
			for _, m := range newR {
				if m.ID == id {
					return short(right)
				}
			}
			return "main"
		}
		if sM.Failed() {
			f := dbFinding("migration-fails", true, sM.FailedAt, fmt.Sprintf("from %s\nerror: %s\nat: %s", side(sM.FailedAt), sqlError(sM.Error), sM.Statement))
			f.Title = "migration fails after merging: " + sqlError(sM.Error)
			out = append(out, f)
			continue
		}
		// Real deployments apply migrations in merge order, not file order.
		lr := append(append(append([]Migration(nil), B...), newL...), newR...)
		rl := append(append(append([]Migration(nil), B...), newR...), newL...)
		sLR, sRL := apply(lr), apply(rl)
		for _, o := range []struct {
			st          SchemaState
			first, then string
		}{{sLR, left, right}, {sRL, right, left}} {
			if o.st.Failed() {
				out = append(out, dbFinding("deploy-order", true, set, fmt.Sprintf(
					"works on a fresh database, but breaks production if %s is deployed before %s: migration %s fails: %s",
					short(o.first), short(o.then), o.st.FailedAt, o.st.Error)))
			}
		}
		if !sLR.Failed() && !sRL.Failed() {
			if diff := diffObjects(sLR.Objects, sRL.Objects); len(diff) > 0 {
				out = append(out, dbFinding("order-dependent", false, set,
					"final schema depends on which branch deploys first: "+strings.Join(diff, "; ")))
			}
		}
		out = append(out, judgeSchema(set, sB.Objects, sL.Objects, sR.Objects, sM.Objects)...)
	}
	out = append(out, prismaChecks(baseDir, leftDir, rightDir, mergeDir, left, right, a)...)
	return out
}

func diffObjects(a, b map[string]string) []string {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []string
	for _, k := range sortedKeys(keys) {
		if a[k] != b[k] {
			out = append(out, fmt.Sprintf("%s (%s vs %s)", k, orNone(a[k]), orNone(b[k])))
		}
	}
	if len(out) > 4 {
		out = append(out[:4], fmt.Sprintf("and %d more", len(out)-4))
	}
	return out
}

// sqlError trims SQLite's hints from an error message.
func sqlError(e string) string {
	if i := strings.Index(e, " - should this be"); i > 0 {
		e = e[:i]
	}
	return e
}

func orNone(s string) string {
	if s == "" {
		return "absent"
	}
	return s
}

// judgeSchema applies the three-way merge rule to schema objects.
func judgeSchema(set string, b, l, r, m map[string]string) []Finding {
	keys := map[string]bool{}
	for _, mm := range []map[string]string{b, l, r, m} {
		for k := range mm {
			keys[k] = true
		}
	}
	var out []Finding
	for _, k := range sortedKeys(keys) {
		bv, lv, rv, mv := b[k], l[k], r[k], m[k]
		lc, rc := lv != bv, rv != bv
		switch {
		case !lc && !rc && mv != bv:
			out = append(out, dbFinding("schema-unexpected", true, set, fmt.Sprintf("%s changes in the merge though neither branch changes it (%s → %s)", k, orNone(bv), orNone(mv))))
		case lc != rc:
			want := lv
			if rc {
				want = rv
			}
			if mv != want {
				out = append(out, dbFinding("schema-lost", true, set, fmt.Sprintf("%s: a branch sets it to %s but the merged database has %s", k, orNone(want), orNone(mv))))
			}
		case lc && rc && lv != rv:
			out = append(out, dbFinding("schema-divergent", false, set, fmt.Sprintf("both branches change %s differently (%s vs %s); merged database has %s", k, orNone(lv), orNone(rv), orNone(mv))))
		}
	}
	return out
}

// ---- Prisma ----

type prismaModel struct {
	file    string // set when the schema is a folder
	table   string
	fields  map[string]string // field → column
	dupes   []string
	enum    bool
	present bool
}

var (
	prismaBlock = regexp.MustCompile(`(?m)^\s*(model|enum|view)\s+(\w+)\s*\{`)
	prismaMap   = regexp.MustCompile(`@map\(\s*"([^"]+)"\s*\)`)
	prismaTable = regexp.MustCompile(`@@map\(\s*"([^"]+)"\s*\)`)
)

// ParsePrismaSchema reads models (table/column names) from schema.prisma.
func ParsePrismaSchema(src string) map[string]*prismaModel {
	models := map[string]*prismaModel{}
	type blk struct {
		kind, name, body string
	}
	var blocks []blk
	for _, loc := range prismaBlock.FindAllStringSubmatchIndex(src, -1) {
		open := loc[1] - 1
		end := matchClose(src, open)
		if end < 0 {
			continue
		}
		blocks = append(blocks, blk{src[loc[2]:loc[3]], src[loc[4]:loc[5]], src[open+1 : end-1]})
	}
	modelNames, enumNames := map[string]bool{}, map[string]bool{}
	for _, b := range blocks {
		if b.kind == "enum" {
			enumNames[b.name] = true
		} else {
			modelNames[b.name] = true
		}
	}
	for _, b := range blocks {
		if b.kind == "enum" {
			continue
		}
		pm := &prismaModel{table: b.name, fields: map[string]string{}, present: true}
		if mm := prismaTable.FindStringSubmatch(b.body); mm != nil {
			pm.table = mm[1]
		}
		seen := map[string]bool{}
		for _, line := range strings.Split(b.body, "\n") {
			line = strings.TrimSpace(line)
			if i := strings.Index(line, "//"); i >= 0 {
				line = strings.TrimSpace(line[:i])
			}
			if line == "" || strings.HasPrefix(line, "@@") {
				continue
			}
			parts := strings.Fields(line)
			if len(parts) < 2 {
				continue
			}
			name, typ := parts[0], parts[1]
			if seen[name] {
				pm.dupes = append(pm.dupes, name)
			}
			seen[name] = true
			base := strings.TrimRight(typ, "?[]")
			if strings.HasSuffix(typ, "[]") || modelNames[base] || strings.Contains(line, "@relation") && modelNames[base] {
				continue // relation field: no column
			}
			if strings.Contains(line, "@ignore") {
				continue
			}
			col := name
			if mm := prismaMap.FindStringSubmatch(line); mm != nil {
				col = mm[1]
			}
			pm.fields[name] = col
		}
		models[b.name] = pm
	}
	return models
}

var (
	prismaConfigSchema = regexp.MustCompile(`(?m)^\s*schema\s*:\s*(?:"([^"]+)"|'([^']+)'|path\.(?:join|resolve)\(([^)]*)\))`)
	prismaConfigFiles  = []string{"prisma.config.ts", "prisma.config.mts", "prisma.config.js", "prisma.config.mjs", ".config/prisma.ts"}
)

// prismaSchemaPath tries prisma.config's schema, the default paths, then a nested prisma/schema folder.
func prismaSchemaPath(dir string) string {
	for _, c := range prismaConfigFiles {
		b, err := os.ReadFile(filepath.Join(dir, c))
		if err != nil {
			continue
		}
		m := prismaConfigSchema.FindStringSubmatch(string(b))
		if m == nil {
			continue
		}
		p := m[1] + m[2]
		if m[3] != "" {
			var parts []string
			for _, a := range strings.Split(m[3], ",") {
				a = strings.TrimSpace(a)
				if a == "__dirname" || a == "process.cwd()" {
					continue
				}
				parts = append(parts, strings.Trim(a, `"'`+"`"))
			}
			p = filepath.Join(parts...)
		}
		if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
			return filepath.ToSlash(filepath.Clean(p))
		}
	}
	for _, p := range []string{"prisma/schema.prisma", "schema.prisma", "prisma/schema"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
			return p
		}
	}
	found := ""
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || found != "" {
			return filepath.SkipDir
		}
		if !d.IsDir() || p == dir {
			return nil
		}
		if tsSkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.Name() == "schema" && filepath.Base(filepath.Dir(p)) == "prisma" {
			found = rel
			return filepath.SkipDir
		}
		if strings.Count(rel, "/") >= 3 {
			return filepath.SkipDir
		}
		return nil
	})
	return found
}

// readPrisma parses a schema file, or every *.prisma file of a schema folder together.
func readPrisma(dir string) (string, map[string]*prismaModel) {
	p := prismaSchemaPath(dir)
	if p == "" {
		return "", nil
	}
	full := filepath.Join(dir, p)
	info, err := os.Stat(full)
	if err != nil {
		return "", nil
	}
	if !info.IsDir() {
		b, err := os.ReadFile(full)
		if err != nil {
			return "", nil
		}
		return p, ParsePrismaSchema(string(b))
	}
	var files []string
	_ = filepath.WalkDir(full, func(f string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(f, ".prisma") {
			files = append(files, f)
		}
		return nil
	})
	if len(files) == 0 {
		return "", nil
	}
	sort.Strings(files)
	var src strings.Builder
	owner := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		rel, _ := filepath.Rel(dir, f)
		for _, m := range prismaBlock.FindAllStringSubmatch(string(b), -1) {
			owner[m[2]] = filepath.ToSlash(rel)
		}
		src.Write(b)
		src.WriteString("\n")
	}
	models := ParsePrismaSchema(src.String())
	for name, m := range models {
		m.file = owner[name]
	}
	return p, models
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

var prismaCall = regexp.MustCompile(`\bprisma\.(\w+)\.(findMany|findFirst|findUnique|findFirstOrThrow|findUniqueOrThrow|create|createMany|update|updateMany|upsert|delete|deleteMany|count|aggregate|groupBy)\s*\(`)
var objKey = regexp.MustCompile(`([A-Za-z_]\w*)\s*:`)

// prismaUses lists "Model.field" names a checkout's code passes to Prisma.
func prismaUses(dir string, models map[string]*prismaModel) map[string][]string {
	byAccessor := map[string]string{}
	for name := range models {
		byAccessor[lowerFirst(name)] = name
	}
	uses := map[string][]string{} // Model.field → files
	for _, f := range TSFiles(dir) {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			continue
		}
		masked, _, _ := lexTS(string(b))
		for _, loc := range prismaCall.FindAllStringSubmatchIndex(masked, -1) {
			model := byAccessor[masked[loc[2]:loc[3]]]
			if model == "" {
				continue
			}
			end := matchClose(masked, loc[1]-1)
			if end < 0 {
				continue
			}
			for _, mm := range objKey.FindAllStringSubmatch(masked[loc[1]:end], -1) {
				k := model + "." + mm[1]
				if !contains(uses[k], f) {
					uses[k] = append(uses[k], f)
				}
			}
		}
	}
	return uses
}

// prismaDrift lists mismatches between schema.prisma and a migrated database.
func prismaDrift(models map[string]*prismaModel, objs map[string]string) map[string]bool {
	out := map[string]bool{}
	if objs == nil {
		return out
	}
	for name, m := range models {
		if _, ok := objs["table "+m.table]; !ok {
			out["model "+name+" has no table "+m.table] = true
			continue
		}
		for field, col := range m.fields {
			if _, ok := objs["column "+m.table+"."+col]; !ok {
				out["field "+name+"."+field+" has no column "+m.table+"."+col] = true
			}
		}
	}
	return out
}

func prismaChecks(baseDir, leftDir, rightDir, mergeDir, left, right string, a *Analyzer) []Finding {
	path, mModels := readPrisma(mergeDir)
	if path == "" {
		return nil
	}
	_, bModels := readPrisma(baseDir)
	_, lModels := readPrisma(leftDir)
	_, rModels := readPrisma(rightDir)
	var out []Finding

	// 1. The merged schema.prisma must still be valid.
	for _, name := range sortedKeys(mModels) {
		m := mModels[name]
		for _, d := range m.dupes {
			if (lModels[name] == nil || !contains(lModels[name].dupes, d)) && (rModels[name] == nil || !contains(rModels[name].dupes, d)) {
				where := path
				if m.file != "" {
					where = m.file
				}
				f := dbFinding("prisma-invalid", true, where, "`prisma generate` and `prisma migrate` will refuse the merged schema")
				f.Title = fmt.Sprintf("model %s defines field %q twice after merging", name, d)
				out = append(out, f)
			}
		}
	}

	// 2. schema.prisma vs. the migrated database: drift that exists only in the merge.
	migrated := func(dir string) map[string]string {
		sets := FindMigrations(dir)
		for set, ms := range sets {
			if strings.Contains(set, "prisma") {
				st := a.replay(mergeDir, ms)
				if st.Failed() {
					return nil
				}
				return st.Objects
			}
		}
		return nil
	}
	mo, lo, ro := migrated(mergeDir), migrated(leftDir), migrated(rightDir)
	if mo != nil && lo != nil && ro != nil {
		md, ld, rd := prismaDrift(mModels, mo), prismaDrift(lModels, lo), prismaDrift(rModels, ro)
		for _, d := range sortedKeys(md) {
			if !ld[d] && !rd[d] {
				out = append(out, dbFinding("prisma-drift", true, path, "after merging, schema.prisma and the migrations disagree: "+d))
			}
		}
	}

	// 3. Code that uses a field another branch removed or renamed.
	uses := prismaUses(mergeDir, mModels)
	lUses, rUses := prismaUses(leftDir, lModels), prismaUses(rightDir, rModels)
	for _, k := range sortedKeys(uses) {
		parts := strings.SplitN(k, ".", 2)
		model, field := parts[0], parts[1]
		bm, mm := bModels[model], mModels[model]
		if bm == nil || mm == nil {
			continue
		}
		_, inBase := bm.fields[field]
		_, inMerge := mm.fields[field]
		if !inBase || inMerge {
			continue
		}
		// Each branch alone must have been consistent.
		okL := lUses[k] == nil || (lModels[model] != nil && lModels[model].fields[field] != "")
		okR := rUses[k] == nil || (rModels[model] != nil && rModels[model].fields[field] != "")
		if !okL || !okR {
			continue
		}
		remover := short(left)
		if lModels[model] != nil && lModels[model].fields[field] != "" {
			remover = short(right)
		}
		f := dbFinding("prisma-field-removed", true, strings.Join(uses[k], ", "),
			"this compiles on each branch, but not after the merge")
		f.Title = fmt.Sprintf("uses %s.%s, which %s removes or renames", model, field, remover)
		out = append(out, f)
	}
	return out
}
