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

func TestMultiFilePrismaSchema(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"backend/prisma/schema/schema.prisma": "datasource db {\n  provider = \"mysql\"\n}\n",
		"backend/prisma/schema/brand.prisma":  "model brand {\n  id   Int @id\n  slug String?\n  slug String?\n}\n",
		"backend/prisma/schema/user.prisma":   "model user {\n  id Int @id\n  @@map(\"users\")\n}\n",
		"other/stray.prisma":                  "model stray {\n  id Int @id\n}\n",
		"main.prisma":                         "datasource db {\n  provider = \"mysql\"\n}\nmodel rootonly {\n  id Int @id\n}\n",
	})
	path, m := readPrisma(dir)
	if path != "backend/prisma/schema/*.prisma" {
		t.Errorf("path = %q", path)
	}
	if m["user"] == nil || m["user"].table != "users" || m["stray"] != nil || m["rootonly"] != nil {
		t.Fatalf("models = %v", m)
	}
	if b := m["brand"]; b == nil || len(b.dupes) != 1 {
		t.Errorf("brand = %+v", b)
	}
	if again := readPrismaAt(dir, path); again["user"] == nil || again["rootonly"] != nil {
		t.Errorf("readPrismaAt = %v", again)
	}
}

func TestUnreplayableMigrationsNeedReview(t *testing.T) {
	mig := func(id string) string { return "prisma/migrations/" + id + "/migration.sql" }
	base := map[string]string{mig("0_init"): "CREATE TABLE `t` (`a` ENUM('X') NOT NULL) ENGINE=InnoDB;"}
	r := scenario(t, fastOptions(), base,
		map[string]string{mig("1_left"): "ALTER TABLE `t` ADD COLUMN `b` INT;"},
		map[string]string{mig("2_right"): "ALTER TABLE `t` ADD COLUMN `b` INT;"})
	if r.Status != StatusDivergent {
		t.Fatalf("status = %s, findings %+v", r.Status, r.Findings)
	}
	if f := r.Of(LayerDatabase); len(f) != 1 || f[0].Kind != "unchecked" || f[0].Severity != Review {
		t.Errorf("findings = %+v", f)
	}
}
