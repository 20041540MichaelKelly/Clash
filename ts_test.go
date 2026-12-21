package clash

import (
	"strings"
	"testing"
)

func TestParseTSDeclarations(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"package.json": `{"type":"module"}`,
		"src/lib/money.ts": `
import { RATES, type Currency } from "./rates";
// a comment with function fake() {}
export const VAT = 0.23;
export type Line = { sku: string; qty: number };
export interface Opts { member?: boolean; country: 'IE' | 'UK' }

/** Price in cents. */
export function price(line: Line, opts: Opts = { country: 'IE' }): number {
  const re = /a{2}\/b/g; // regex with braces
  const s = ` + "`total: ${line.qty * 2} {not a brace}`" + `;
  return Math.round(line.qty * 100 * (1 + VAT) * RATES.EUR);
}

export const fmt = (cents: number, cur: Currency = "EUR"): string =>
  (cents / 100).toFixed(2) + " " + cur;

export async function load<T>(id: T): Promise<T> { return id }

function helper(a, b = 2) { return a + b }

export default function quote(sku: string, qty: number) {
  return fmt(price({ sku, qty }))
}
`,
		"src/lib/rates.ts": "export const RATES = { EUR: 1, GBP: 0.85 };\nexport type Currency = 'EUR' | 'GBP';\n",
		"src/lib/index.ts": "export * from './money';\nexport { RATES as Rates } from './rates';\n",
		"src/app.ts":       "import { price, fmt } from '@/lib';\nimport quote from './lib/money.js';\nimport * as M from './lib/money';\nexport function page(n: number) { return fmt(price({sku:'x', qty:n})) + quote('x', 1) + M.VAT }\n",
		"src/app.test.ts":  "export function notIndexed() {}\n",
	})
	c, err := ParseRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	get := func(k string) *Symbol {
		s := c.Symbols[k]
		if s == nil {
			var keys []string
			for k := range c.Symbols {
				keys = append(keys, k)
			}
			t.Fatalf("missing %s; have %v", k, keys)
		}
		return s
	}
	price := get("ts:src/lib/money.ts#price")
	if price.Kind != "func" || len(price.TSParams) != 2 || price.TSParams[0].Type != "Line" || !price.TSParams[1].Optional {
		t.Errorf("price parsed wrong: %+v", price.TSParams)
	}
	if strings.Contains(price.Text, "fake") {
		t.Error("comment leaked into declaration")
	}
	fmtS := get("ts:src/lib/money.ts#fmt")
	if fmtS.Kind != "func" || len(fmtS.TSParams) != 2 || fmtS.TSParams[1].Default != `"EUR"` {
		t.Errorf("arrow fn parsed wrong: %+v", fmtS.TSParams)
	}
	if get("ts:src/lib/money.ts#load").TSSig != "<generic>" {
		t.Error("generic function should be marked")
	}
	if q := get("ts:src/lib/money.ts#quote"); q.ExportAs != "default" {
		t.Errorf("default export: %+v", q.ExportAs)
	}
	if get("ts:src/lib/money.ts#helper").Exported {
		t.Error("helper is not exported")
	}
	if _, ok := c.Symbols["ts:src/app.test.ts#notIndexed"]; ok {
		t.Error("test files must not be indexed")
	}
	// References: through an alias import, a barrel (export *), a default
	// import with a .js specifier, and a namespace import.
	page := get("ts:src/app.ts#page")
	want := []string{"ts:src/lib/money.ts#price", "ts:src/lib/money.ts#fmt", "ts:src/lib/money.ts#quote", "ts:src/lib/money.ts#VAT"}
	for _, w := range want {
		if !contains(page.Refs, w) {
			t.Errorf("page should reference %s; refs=%v", w, page.Refs)
		}
	}
	if !contains(price.Refs, "ts:src/lib/rates.ts#RATES") || !contains(price.Refs, "ts:src/lib/money.ts#VAT") {
		t.Errorf("price refs = %v", price.Refs)
	}
	// Reachability across files: changing RATES reaches page.
	if !c.Reaches(map[string]bool{"ts:src/lib/rates.ts#RATES": true})["ts:src/app.ts#page"] {
		t.Error("RATES change should reach page")
	}
}

func TestTSHashIgnoresCommentsAndWhitespace(t *testing.T) {
	a, _ := ParseRepo(writeModule(t, map[string]string{"package.json": "{}", "a.ts": "export function f(x: number) { return x + 1 } // one\n"}))
	b, _ := ParseRepo(writeModule(t, map[string]string{"package.json": "{}", "a.ts": "/* doc */\nexport function f(x: number) {\n  return x + 1\n}\n"}))
	c, _ := ParseRepo(writeModule(t, map[string]string{"package.json": "{}", "a.ts": "export function f(x: number) { return x + 2 }\n"}))
	if len(Changed(a, b)) != 0 {
		t.Errorf("formatting-only change detected: %v", Changed(a, b))
	}
	if !Changed(a, c)["ts:a.ts#f"] {
		t.Error("real change missed")
	}
}

func TestTSProbesRunThroughNode(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"package.json": `{"type":"module"}`,
		"src/types.ts": "export type Court = 'indoor' | 'outdoor';\nexport interface Opts { member: boolean; hours?: number }\n",
		"src/price.ts": `import type { Court, Opts } from '@/types';
import { RATE } from './rates';
export function price(court: Court, opts: Opts): number {
  if (opts.hours !== undefined && opts.hours < 0) throw new Error('negative hours');
  return RATE[court] * (opts.hours ?? 1) * (opts.member ? 0.8 : 1);
}
export async function later(n: number): Promise<{ n: number; at: string }> { return { at: 'x', n } }
`,
		"src/rates.ts": "export const RATE = { indoor: 2000, outdoor: 1200 } as const;\n",
	})
	c, err := ParseRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := BuildTSProbe(c, "ts:src/price.ts#price", ProbeConfig{Inputs: 60, Dirs: []string{dir}, Literals: true, CallSites: true})
	if p == nil {
		t.Fatal("price should be probeable")
	}
	joined := strings.Join(p.Inputs, " ")
	if !strings.Contains(joined, `"indoor"`) || !strings.Contains(joined, `"member":true`) {
		t.Errorf("inputs should follow the declared types: %v", p.Inputs[:3])
	}
	q := BuildTSProbe(c, "ts:src/price.ts#later", ProbeConfig{Inputs: 10, Literals: true})
	res, err := RunTSProbes(dir, []*ProbeSpec{p, q})
	if err != nil {
		t.Fatalf("node probe run: %v", err)
	}
	var sawThrow, sawNum bool
	for _, r := range res[p.Key] {
		sawThrow = sawThrow || strings.HasPrefix(r, "throws: negative hours")
		sawNum = sawNum || (r != "" && r[0] >= '0' && r[0] <= '9')
	}
	if !sawNum || !sawThrow {
		t.Errorf("want numbers and caught throws, got %v", res[p.Key][:6])
	}
	if got := res[q.Key][0]; !strings.HasPrefix(got, `{"at":"x","n":`) {
		t.Errorf("async results should be awaited and keys sorted, got %q", got)
	}
}

func TestNodeLoadCheckFindsMissingExports(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"package.json": `{"type":"module"}`,
		"a.ts":         "export function isOpenAt(h: number) { return h > 7 }\n",
		"b.ts":         "import { isOpen } from './a.ts';\nexport const x = isOpen(9);\n",
		"c.ts":         "import { isOpenAt } from './a';\nexport const y = isOpenAt(9);\n",
	})
	errs := NodeLoadErrors(dir)
	if !strings.Contains(errs["b.ts"], "isOpen") || errs["c.ts"] != "" || errs["a.ts"] != "" {
		t.Fatalf("load errors = %v", errs)
	}
}

func TestTypeErrorsNewOnlyInTheMerge(t *testing.T) {
	out := "src/a.ts(3,7): error TS2322: Type 'number' is not assignable to type 'string'.\n" +
		"  Elaborated continuation line.\n" +
		"src/a.ts(9,1): error TS2304: Cannot find name 'x'.\n" +
		"error TS5101: Option 'baseUrl' is deprecated.\n"
	got := parseTSCOutput(out, "app/tsconfig.json")
	if len(got["src/a.ts"]) != 2 || got["src/a.ts"][1] != "9:1: TS2304: Cannot find name 'x'." || len(got["app/tsconfig.json"]) != 1 {
		t.Fatalf("parsed = %v", got)
	}
	old := "3:7: TS2322: Type 'number' is not assignable to type 'string'."
	moved := "5:7: TS2322: Type 'number' is not assignable to type 'string'."
	caller := "12:3: TS2345: Argument of type 'string' is not assignable to parameter of type 'number'."
	if n := newErrors(old, old, moved, moved); len(n) != 0 {
		t.Errorf("a pre-existing error that only moved is new: %v", n)
	}
	if n := newErrors(old, old, old, moved+"\n"+caller); len(n) != 1 || n[0] != caller {
		t.Errorf("new errors = %v", n)
	}
	if n := newErrors(old, old, old, old+"\n"+moved); len(n) != 1 {
		t.Errorf("one more copy than either branch has = %v", n)
	}
}

func TestTAPMessages(t *testing.T) {
	out := `TAP version 13
# Subtest: adds
ok 1 - adds
  ---
  duration_ms: 0.4
  ...
# Subtest: last slot
not ok 2 - last slot
  ---
  failureType: 'testCodeFailure'
  error: |-
    Expected values to be strictly equal:

    false !== true

  code: 'ERR_ASSERTION'
  expected: true
  actual: false
  operator: 'strictEqual'
  ...
1..2
`
	res := testResults{}
	parseTAP(out, "node:x.test.ts", res)
	if !res["node:x.test.ts adds"].pass {
		t.Error("passing test lost")
	}
	f := res["node:x.test.ts last slot"]
	if f.pass || f.output != "Expected values to be strictly equal (expected true, got false)" {
		t.Errorf("failure = %+v", f)
	}
}

func TestRenameDetection(t *testing.T) {
	base, _ := ParseRepo(writeModule(t, map[string]string{"package.json": "{}", "a.ts": "export function isOpen(h: number) { return h >= 7 && h < 22 }\nexport function g() { return isOpen(9) }\n"}))
	side, _ := ParseRepo(writeModule(t, map[string]string{"package.json": "{}", "a.ts": "export function isOpenAt(h: number) { return h >= 7 && h < 22 }\nexport function g() { return isOpenAt(9) }\n"}))
	r := Renames(base, side)
	if r["ts:a.ts#isOpenAt"] != "ts:a.ts#isOpen" {
		t.Fatalf("renames = %v", r)
	}
	edited, _ := ParseRepo(writeModule(t, map[string]string{"package.json": "{}", "a.ts": "export function isOpenAt(h: number) { return h >= 8 && h < 22 }\n"}))
	if len(Renames(base, edited)) != 0 {
		t.Error("an edited function is not a pure rename")
	}
}

func TestPrismaSchemaParsing(t *testing.T) {
	m := ParsePrismaSchema(`
model Member {
  id       Int       @id @default(autoincrement())
  name     String    @map("full_name")
  phone    String?
  phone    String?
  posts    Post[]
  team     Team      @relation(fields: [teamId], references: [id])
  teamId   Int
  @@map("members")
}
model Team { id Int @id }
model Post {
  id Int @id
}
enum Role { ADMIN USER }
`)
	mm := m["Member"]
	if mm == nil || mm.table != "members" || mm.fields["name"] != "full_name" {
		t.Fatalf("member = %+v", mm)
	}
	if _, rel := mm.fields["posts"]; rel {
		t.Error("list relation is not a column")
	}
	if _, rel := mm.fields["team"]; rel {
		t.Error("relation field is not a column")
	}
	if mm.fields["teamId"] != "teamId" || len(mm.dupes) != 1 || mm.dupes[0] != "phone" {
		t.Errorf("fields=%v dupes=%v", mm.fields, mm.dupes)
	}
	if _, ok := m["Role"]; ok {
		t.Error("enums are not tables")
	}
}

func TestMigrationsApplyAndDumpSchema(t *testing.T) {
	dir := t.TempDir()
	st, err := ApplyMigrations(dir, []Migration{
		{ID: "1_init", SQL: `CREATE TABLE "User" ("id" INTEGER PRIMARY KEY, "name" TEXT NOT NULL); CREATE TYPE "Role" AS ENUM ('A');`},
		{ID: "2_idx", SQL: `-- comment; with semicolon
CREATE UNIQUE INDEX "User_name_key" ON "User"("name");`},
	})
	if err != nil || st.Failed() {
		t.Fatalf("apply: %v %+v", err, st)
	}
	if st.Objects["column User.name"] != "TEXT NOT NULL" || st.Objects["index User_name_key"] != "User(name) UNIQUE" {
		t.Errorf("objects = %v", st.Objects)
	}
	if len(st.Notes) != 1 || !strings.Contains(st.Notes[0], "enum") {
		t.Errorf("postgres enum should be skipped with a note: %v", st.Notes)
	}
	bad, _ := ApplyMigrations(dir, []Migration{{ID: "1", SQL: `CREATE TABLE t (a INT); ALTER TABLE t ADD COLUMN a INT;`}})
	if bad.FailedAt != "1" || !strings.Contains(bad.Error, "duplicate column") {
		t.Errorf("failure not reported: %+v", bad)
	}
}

func TestSchemaJudge(t *testing.T) {
	b := map[string]string{"column U.a": "TEXT"}
	l := map[string]string{"column U.a": "TEXT", "column U.b": "INT"}
	r := map[string]string{"column U.a": "TEXT NOT NULL"}
	ok := map[string]string{"column U.a": "TEXT NOT NULL", "column U.b": "INT"}
	if f := judgeSchema("s", b, l, r, ok); len(f) != 0 {
		t.Errorf("clean merge flagged: %+v", f)
	}
	lost := map[string]string{"column U.a": "TEXT NOT NULL"}
	if f := judgeSchema("s", b, l, r, lost); len(f) != 1 || f[0].Kind != "schema-lost" {
		t.Errorf("lost column not flagged: %+v", f)
	}
	r2 := map[string]string{"column U.a": "INT"}
	l2 := map[string]string{"column U.a": "BLOB"}
	if f := judgeSchema("s", b, l2, r2, r2); len(f) != 1 || f[0].Severity != Review {
		t.Errorf("divergent change should be review-level: %+v", f)
	}
}

func TestMySQLMigrationsReplay(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"db/prisma/migrations/migration_lock.toml": `provider = "mysql"`,
		"db/prisma/migrations/1_init/migration.sql": "CREATE TABLE `pet` (\n" +
			"  `id` INTEGER NOT NULL AUTO_INCREMENT,\n  `kind` ENUM('CAT', 'DOG') NOT NULL,\n" +
			"  `ownerId` INTEGER NULL,\n  `seen` DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),\n" +
			"  `bio` TEXT NOT NULL,\n  UNIQUE INDEX `pet_kind_key`(`kind`),\n  INDEX `pet_ownerId_idx`(`ownerId`),\n" +
			"  FULLTEXT INDEX `pet_bio_idx`(`bio`),\n  PRIMARY KEY (`id`)\n) DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n" +
			"CREATE TABLE `owner` (`id` INTEGER NOT NULL AUTO_INCREMENT, PRIMARY KEY (`id`)) ENGINE=InnoDB;\n" +
			"ALTER TABLE `pet` ADD CONSTRAINT `pet_ownerId_fkey` FOREIGN KEY (`ownerId`) REFERENCES `owner`(`id`) ON DELETE SET NULL;\n" +
			"INSERT INTO `pet` (`kind`, `bio`, `seen`) VALUES ('CAT', 'x', NOW(3)) ON DUPLICATE KEY UPDATE `bio` = 'y';",
		"db/prisma/migrations/2_change/migration.sql": "ALTER TABLE `pet` DROP FOREIGN KEY `pet_ownerId_fkey`;\n" +
			"DROP INDEX `pet_ownerId_idx` ON `pet`;\n" +
			"ALTER TABLE `pet` MODIFY `kind` ENUM('CAT', 'DOG', 'FOX') NULL,\n  ADD COLUMN `name` VARCHAR(191) NULL AFTER `kind`;\n" +
			"SET @q = IF(@missing = 0, 'CREATE INDEX `pet_name_idx` ON `pet`(`name`)', 'SELECT 1');\n" +
			"PREPARE s FROM @q; EXECUTE s; DEALLOCATE PREPARE s;\n" +
			"ALTER TABLE `pet` CONVERT TO CHARACTER SET utf8mb4;",
	})
	migs := FindMigrations(dir)["db/prisma/migrations"]
	if len(migs) != 2 || migs[0].Dialect != "mysql" {
		t.Fatalf("migrations = %+v", migs)
	}
	st, err := ApplyMigrations(dir, migs)
	if err != nil || st.Failed() {
		t.Fatalf("apply: %v %+v", err, st)
	}
	want := map[string]string{
		"column pet.kind":         "ENUM('CAT', 'DOG', 'FOX') NULL",
		"column pet.seen":         "DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP",
		"column pet.name":         "VARCHAR(191) NULL",
		"index pet_kind_key":      "pet(kind) UNIQUE",
		"index pet_name_idx":      "pet(name)",
		"index pet_ownerId_idx":   "",
		"foreign key pet.ownerId": "",
		"column pet.id":           "INTEGER NOT NULL PK",
		"index pet_bio_idx":       "",
	}
	for k, v := range want {
		if st.Objects[k] != v {
			t.Errorf("%s = %q, want %q", k, st.Objects[k], v)
		}
	}
	if notes := strings.Join(st.Notes, "\n"); !strings.Contains(notes, "fulltext index") || !strings.Contains(notes, "table options") || !strings.Contains(notes, "dynamic SQL") {
		t.Errorf("notes = %v", st.Notes)
	}
	dup := Migration{ID: "3_dup", Dialect: "mysql", SQL: "ALTER TABLE `pet` ADD COLUMN `name` VARCHAR(10) NULL;"}
	bad, _ := ApplyMigrations(dir, append(migs, dup))
	if bad.FailedAt != "3_dup" || !strings.Contains(bad.Error, "duplicate column") {
		t.Errorf("duplicate MySQL column not reported: %+v", bad)
	}
}

func TestPrismaSchemaFolder(t *testing.T) {
	schema := func(root string) map[string]string {
		return map[string]string{
			"package.json":                          "{}",
			root + "/base.prisma":                   "datasource db {\n  provider = \"mysql\"\n}\n",
			root + "/pet.prisma":                    "model Pet {\n  id Int @id\n  name String\n}\n",
			root + "/sub/owner.prisma":              "model Owner {\n  id Int @id\n  name String\n  name String\n}\n",
			"node_modules/x/prisma/schema/y.prisma": "model Junk {\n  id Int @id\n}\n",
		}
	}
	configured := schema("api/models")
	configured["prisma.config.ts"] = "export default defineConfig({\n  schema: path.join(\"api\", \"models\"),\n})\n"
	for root, files := range map[string]map[string]string{"api/prisma/schema": schema("api/prisma/schema"), "api/models": configured} {
		path, models := readPrisma(writeModule(t, files))
		if path != root || len(models) != 2 || models["Pet"].fields["name"] != "name" {
			t.Fatalf("path=%q models=%v", path, models)
		}
		if o := models["Owner"]; o.file != root+"/sub/owner.prisma" || len(o.dupes) != 1 {
			t.Errorf("owner = %+v", o)
		}
	}
}
