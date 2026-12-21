package clash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// All Node helpers are plain ES modules written into <checkout>/.clash/ and
// run with Node's built-in TypeScript support. No npm packages are needed.

const nodeResolveHook = `
import { existsSync, statSync } from 'node:fs';
import { fileURLToPath, pathToFileURL } from 'node:url';
import path from 'node:path';
const ROOT = __ROOT__;
const EXTS = ['.ts', '.tsx', '.mts', '.cts', '.js', '.mjs', '.cjs', '.jsx'];
function tryFile(base) {
  const c = [base, ...EXTS.map(e => base + e), ...EXTS.map(e => path.join(base, 'index' + e))];
  if (/\.(m|c)?jsx?$/.test(base)) {
    const stem = base.replace(/\.(m|c)?jsx?$/, '');
    c.push(stem + '.ts', stem + '.tsx', stem + '.mts', stem + '.cts');
  }
  for (const f of c) { try { if (statSync(f).isFile()) return f; } catch {} }
  return null;
}
export async function resolve(spec, ctx, next) {
  try { return await next(spec, ctx); } catch (err) {
    let base = null;
    if (spec.startsWith('./') || spec.startsWith('../')) {
      if (ctx.parentURL && ctx.parentURL.startsWith('file:')) base = path.resolve(path.dirname(fileURLToPath(ctx.parentURL)), spec);
    } else if (spec.startsWith('@/') || spec.startsWith('~/')) {
      const src = path.join(ROOT, 'src');
      base = path.join(existsSync(src) ? src : ROOT, spec.slice(2));
    }
    if (base) { const f = tryFile(base); if (f) return { url: pathToFileURL(f).href, shortCircuit: true }; }
    throw err;
  }
}
`

const nodeRegister = `
import { register } from 'node:module';
register(new URL('./resolve.mjs', import.meta.url));
`

// Stable serialisation: sorted keys, and values JSON cannot express.
const nodeSerialize = `
export function ser(v, seen = new WeakSet()) {
  if (v === undefined) return 'undefined';
  if (typeof v === 'number') return Number.isNaN(v) ? 'NaN' : (Object.is(v, -0) ? '0' : String(v));
  if (typeof v === 'bigint') return v + 'n';
  if (typeof v === 'function') return '[Function ' + (v.name || 'anonymous') + ']';
  if (typeof v === 'symbol') return v.toString();
  if (v === null || typeof v !== 'object') return JSON.stringify(v);
  if (seen.has(v)) return '[Circular]';
  seen.add(v);
  if (v instanceof Date) return 'Date(' + (isNaN(v) ? 'Invalid' : v.toISOString()) + ')';
  if (v instanceof Error) return 'Error(' + JSON.stringify(v.message) + ')';
  if (v instanceof Map) return 'Map{' + [...v.entries()].map(([k, x]) => ser(k, seen) + '=>' + ser(x, seen)).sort().join(',') + '}';
  if (v instanceof Set) return 'Set{' + [...v].map(x => ser(x, seen)).sort().join(',') + '}';
  if (Array.isArray(v)) return '[' + v.map(x => ser(x, seen)).join(',') + ']';
  return '{' + Object.keys(v).sort().map(k => JSON.stringify(k) + ':' + ser(v[k], seen)).join(',') + '}';
}
`

const nodeProbeRunner = `
import fs from 'node:fs';
import { pathToFileURL } from 'node:url';
import { ser } from './ser.mjs';
const spec = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const out = {};
const timeout = (p) => Promise.race([p, new Promise((_, rej) => setTimeout(() => rej(new Error('timeout')), 2000))]);
for (const p of spec) {
  let mod;
  try { mod = await import(pathToFileURL(p.file).href); }
  catch (e) { out[p.key] = { error: 'import failed: ' + String(e && e.message || e).split('\n')[0] }; continue; }
  const fn = mod[p.export];
  if (typeof fn !== 'function') { out[p.key] = { error: 'not a function: ' + p.export }; continue; }
  const results = [];
  for (const a of p.inputs) {
    try {
      let r = fn(...JSON.parse(a));
      if (r && typeof r.then === 'function') r = await timeout(r);
      results.push(ser(r));
    } catch (e) {
      results.push('throws: ' + String(e && e.message || e).split('\n')[0]);
    }
  }
  out[p.key] = { results };
}
fs.writeFileSync(process.argv[3], JSON.stringify(out));
process.exit(0);
`

const nodeLoadCheck = `
import fs from 'node:fs';
import { pathToFileURL } from 'node:url';
const files = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const out = {};
for (const f of files) {
  try { await import(pathToFileURL(f).href); out[f] = ''; }
  catch (e) { out[f] = String(e && e.message || e).split('\n')[0]; }
}
fs.writeFileSync(process.argv[3], JSON.stringify(out));
process.exit(0);
`

// Applies migrations to an in-memory SQLite database with node:sqlite and
// dumps the resulting schema as comparable "objects".
const nodeSQLRunner = `
import fs from 'node:fs';
import { DatabaseSync } from 'node:sqlite';
const input = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const db = new DatabaseSync(':memory:');
const notes = [];
let failedAt = '', error = '', statement = '';
function statements(sql) {
  const out = []; let cur = '', q = null;
  for (let i = 0; i < sql.length; i++) {
    const c = sql[i];
    if (q) { cur += c; if (c === q) q = null; continue; }
    if (c === "'" || c === '"' || c === '` + "`" + `') { q = c; cur += c; continue; }
    if (c === '-' && sql[i + 1] === '-') { while (i < sql.length && sql[i] !== '\n') i++; cur += '\n'; continue; }
    if (c === ';') { if (cur.trim()) out.push(cur.trim()); cur = ''; continue; }
    cur += c;
  }
  if (cur.trim()) out.push(cur.trim());
  return out;
}
// Postgres-flavoured statements SQLite cannot run are skipped with a note.
const skip = [
  [/^CREATE\s+TYPE/i, 'enum type'],
  [/^ALTER\s+TABLE\s+\S+\s+ADD\s+CONSTRAINT\s+\S+\s+FOREIGN\s+KEY/i, 'foreign key constraint'],
  [/^CREATE\s+EXTENSION/i, 'extension'],
  [/^(BEGIN|COMMIT|PRAGMA)/i, 'transaction/pragma'],
];
// MySQL migrations arrive pre-translated as ops (see mysql.go).
function runOps(m) {
  for (const op of m.ops) {
    if (op.mode === 'skip') { notes.push(m.id + ': skipped ' + op.note); continue; }
    if (op.mode === 'note') { notes.push(m.id + ': ' + op.note); continue; }
    if (op.mode === 'error') { failedAt = m.id; error = op.note; statement = op.stmt.slice(0, 160); return false; }
    try { db.exec(op.sql); }
    catch (e) {
      if (op.mode === 'data') { notes.push(m.id + ': skipped data statement (' + String(e.message || e) + ')'); continue; }
      failedAt = m.id; error = String(e.message || e); statement = (op.stmt || op.sql).slice(0, 160); return false;
    }
  }
  return true;
}
outer:
for (const m of input.migrations) {
  if (m.ops) { if (!runOps(m)) break; continue; }
  for (const st of statements(m.sql)) {
    const s = skip.find(([re]) => re.test(st));
    if (s) { notes.push(m.id + ': skipped ' + s[1]); continue; }
    try { db.exec(st); }
    catch (e) { failedAt = m.id; error = String(e.message || e); statement = st.split('\n')[0].slice(0, 160); break outer; }
  }
}
const objects = {};
const tables = db.prepare("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name <> '_prisma_migrations' ORDER BY name").all();
for (const { name } of tables) {
  objects['table ' + name] = 'exists';
  for (const c of db.prepare('SELECT * FROM pragma_table_info(?)').all(name)) {
    objects['column ' + name + '.' + c.name] = [c.type || 'ANY', c.notnull ? 'NOT NULL' : 'NULL', c.dflt_value == null ? '' : 'DEFAULT ' + c.dflt_value, c.pk ? 'PK' : ''].filter(Boolean).join(' ');
  }
  for (const ix of db.prepare('SELECT * FROM pragma_index_list(?)').all(name)) {
    if (ix.origin === 'pk') continue;
    const cols = db.prepare('SELECT name FROM pragma_index_info(?)').all(ix.name).map(r => r.name).join(', ');
    objects['index ' + ix.name] = name + '(' + cols + ')' + (ix.unique ? ' UNIQUE' : '');
  }
  for (const fk of db.prepare('SELECT * FROM pragma_foreign_key_list(?)').all(name)) {
    objects['foreign key ' + name + '.' + fk.from] = '-> ' + fk.table + '(' + fk.to + ')';
  }
}
fs.writeFileSync(process.argv[3], JSON.stringify({ failedAt, error, statement, objects, notes }));
`

func writeNodeHelpers(dir string) (string, error) {
	h := filepath.Join(dir, ".clash")
	if err := os.MkdirAll(h, 0o755); err != nil {
		return "", err
	}
	root, _ := json.Marshal(dir)
	files := map[string]string{
		"resolve.mjs":  strings.Replace(nodeResolveHook, "__ROOT__", string(root), 1),
		"register.mjs": nodeRegister,
		"ser.mjs":      nodeSerialize,
		"probe.mjs":    nodeProbeRunner,
		"load.mjs":     nodeLoadCheck,
		"sql.mjs":      nodeSQLRunner,
	}
	for name, body := range files {
		p := filepath.Join(h, name)
		if _, err := os.Stat(p); err == nil {
			continue
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return "", err
		}
	}
	return h, nil
}

// runNode runs a helper script with TypeScript support and the resolver.
func runNode(dir string, timeout time.Duration, args ...string) (string, error) {
	h, err := writeNodeHelpers(dir)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	full := append([]string{"--experimental-transform-types", "--no-warnings", "--import", filepath.Join(h, "register.mjs")}, args...)
	cmd := exec.CommandContext(ctx, "node", full...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NODE_ENV=test", "CLASH=1")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return out.String(), fmt.Errorf("timed out after %s", timeout)
	}
	return out.String(), err
}

func nodeJSON(dir string, script string, input any, timeout time.Duration, result any) error {
	in, err := os.CreateTemp("", "clash-in-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(in.Name())
	if err := json.NewEncoder(in).Encode(input); err != nil {
		return err
	}
	in.Close()
	outPath := in.Name() + ".out"
	defer os.Remove(outPath)
	h, err := writeNodeHelpers(dir)
	if err != nil {
		return err
	}
	if log, err := runNode(dir, timeout, filepath.Join(h, script), in.Name(), outPath); err != nil {
		return fmt.Errorf("%s: %v: %s", script, err, firstLines(log, 4))
	}
	b, err := os.ReadFile(outPath)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, result)
}

// NodeLoadErrors imports every source module and returns the ones that fail
// (missing exports, syntax errors, broken imports): Node's "build" check.
func NodeLoadErrors(dir string) map[string]string {
	var files []string
	for _, f := range TSFiles(dir) {
		if strings.HasSuffix(f, ".tsx") || strings.HasSuffix(f, ".jsx") {
			continue // JSX needs a compiler
		}
		files = append(files, filepath.Join(dir, f))
	}
	res := map[string]string{}
	var raw map[string]string
	if err := nodeJSON(dir, "load.mjs", files, 2*time.Minute, &raw); err != nil {
		res["(load check)"] = err.Error()
		return res
	}
	for f, e := range raw {
		rel, _ := filepath.Rel(dir, f)
		if e != "" {
			res[filepath.ToSlash(rel)] = e
		}
	}
	return res
}

var (
	tapLine  = regexp.MustCompile(`^(not ok|ok) \d+ - (.*?)(?: # (SKIP|TODO).*)?$`)
	tapError = regexp.MustCompile(`^\s+error: (.*)$`)
)

// NodeTestFiles lists test files the built-in runner can execute.
func NodeTestFiles(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && (tsSkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		n := d.Name()
		if strings.HasSuffix(n, "x") { // .tsx / .jsx
			return nil
		}
		if tsTestFileRe.MatchString(n) || (strings.Contains(p, "__tests__") && tsSourceFileRe.MatchString(n)) {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// NodeTests runs each test file with `node --test` and parses TAP output.
func NodeTests(dir string) testResults {
	res := testResults{}
	for _, f := range NodeTestFiles(dir) {
		out, _ := runNode(dir, 2*time.Minute, "--test", "--test-reporter=tap", f)
		parseTAP(out, "node:"+f, res)
	}
	return res
}

func parseTAP(out, pkg string, res testResults) {
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	var last string
	var yaml []string
	flush := func() {
		if last == "" || res[last].pass {
			return
		}
		res[last] = testOutcome{pass: false, output: tapMessage(yaml)}
	}
	for sc.Scan() {
		line := sc.Text()
		if mm := tapLine.FindStringSubmatch(line); mm != nil {
			flush()
			yaml = nil
			if mm[3] != "" {
				last = ""
				continue
			}
			last = pkg + " " + mm[2]
			res[last] = testOutcome{pass: mm[1] == "ok"}
			continue
		}
		if last != "" {
			yaml = append(yaml, line)
		}
	}
	flush()
}

var tapField = regexp.MustCompile(`^\s+(error|expected|actual|operator): ?(.*)$`)

// tapMessage turns a TAP YAML diagnostic block into one readable line.
func tapMessage(yaml []string) string {
	fields := map[string]string{}
	for i, l := range yaml {
		mm := tapField.FindStringSubmatch(l)
		if mm == nil {
			continue
		}
		v := strings.TrimSpace(mm[2])
		if v == "|-" || v == "|" || v == ">-" {
			// block scalar: take the first non-empty following line
			for _, nl := range yaml[i+1:] {
				if t := strings.TrimSpace(nl); t != "" {
					v = t
					break
				}
			}
		}
		if u, err := strconv.Unquote(v); err == nil {
			v = u
		} else {
			v = strings.Trim(v, "'")
		}
		if _, seen := fields[mm[1]]; !seen {
			fields[mm[1]] = v
		}
	}
	msg := fields["error"]
	if e, ok := fields["expected"]; ok {
		msg = strings.TrimSuffix(msg, ":")
		msg += fmt.Sprintf(" (expected %s, got %s)", e, fields["actual"])
	}
	return strings.TrimSpace(msg)
}
