package clash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repo is a small git repository built commit by commit.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T, files map[string]string) *repo {
	t.Helper()
	r := &repo{t, t.TempDir()}
	gitIn(t, r.dir, "init", "-q", "-b", "main")
	r.commit("main", files)
	return r
}

// commit writes files on a branch and commits them.
func (r *repo) commit(branch string, files map[string]string) {
	r.t.Helper()
	gitIn(r.t, r.dir, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	writeFiles(r.t, r.dir, files)
	gitIn(r.t, r.dir, "add", "-A")
	gitIn(r.t, r.dir, "commit", "-q", "-m", branch)
}

// branch starts a branch from a ref and checks it out.
func (r *repo) branch(name, from string) {
	r.t.Helper()
	gitIn(r.t, r.dir, "checkout", "-q", "-f", "-b", name, from)
	gitIn(r.t, r.dir, "clean", "-qfd")
}

func (r *repo) checkout(name string) {
	r.t.Helper()
	gitIn(r.t, r.dir, "checkout", "-q", "-f", name)
	gitIn(r.t, r.dir, "clean", "-qfd")
}

func (r *repo) analyzer(opt Options) *Analyzer {
	r.t.Helper()
	ws, err := NewWorkspace(Git{Dir: r.dir})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(ws.Close)
	if nm := filepath.Join(r.dir, "node_modules"); fileExists(r.dir, "node_modules") {
		ws.NodeModules = nm
	}
	return NewAnalyzer(ws, opt)
}

func (r *repo) pair(a *Analyzer, left, right string) *PairReport {
	r.t.Helper()
	p, err := a.AnalyzePair(left, right)
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

func onMain() Options {
	o := fastOptions()
	o.Base = "main"
	return o
}

const goMod = "module example.com/m\n\ngo 1.22\n"

// ---- the current base branch ----

// main renames Old after one branch started. That branch is broken by main,
// not by an unrelated pull request opened later.
func staleRepo(t *testing.T) *repo {
	r := newRepo(t, map[string]string{"go.mod": goMod,
		"a.go": "package m\n\nfunc Old() int { return 1 }\n",
		"z.go": "package m\n\nfunc Z() int { return 9 }\n"})
	r.branch("stale", "main")
	r.commit("stale", map[string]string{"b.go": "package m\n\nfunc Use() int { return Old() }\n"})
	r.checkout("main")
	r.commit("main", map[string]string{"a.go": "package m\n\nfunc New() int { return 1 }\n"})
	r.branch("innocent", "main")
	r.commit("innocent", map[string]string{"z.go": "package m\n\nfunc Z() int { return 10 }\n"})
	return r
}

func TestStaleBranchIsNotBlamedOnAnotherPullRequest(t *testing.T) {
	r := staleRepo(t)
	if p := r.pair(r.analyzer(fastOptions()), "innocent", "stale"); p.Status != StatusBuild {
		t.Fatalf("without a base the pair should look broken, got %s", p.Status)
	}
	a := r.analyzer(onMain())
	if p := r.pair(a, "innocent", "stale"); p.Status.Severe() {
		t.Errorf("innocent blamed for main's rename: %s, %s", p.Status, p.Headline())
	}
	p := r.pair(a, "main", "stale")
	if p.Status != StatusBuild || !p.WithBase {
		t.Errorf("main × stale: status %s, withBase %v; want a build conflict with the base", p.Status, p.WithBase)
	}
	g := Git{Dir: r.dir}
	if !g.Behind("stale", "main") || g.Behind("innocent", "main") || g.Behind("main", "main") {
		t.Error("only stale is behind main")
	}
}

// Two pull requests that each break nothing still have to be checked on top
// of what main gained since they started.
func TestPairIsCheckedOnTopOfCurrentBase(t *testing.T) {
	r := newRepo(t, map[string]string{"go.mod": goMod, "a.go": "package m\n\nfunc Rate() int { return 1 }\n"})
	r.branch("rename", "main")
	r.commit("rename", map[string]string{"a.go": "package m\n\nfunc Percent() int { return 1 }\n"})
	r.branch("caller", "main")
	r.commit("caller", map[string]string{"b.go": "package m\n\nfunc B() int { return Rate() }\n"})
	r.checkout("main")
	r.commit("main", map[string]string{"c.go": "package m\n\nfunc C() int { return 3 }\n"})
	a := r.analyzer(onMain())
	if p := r.pair(a, "caller", "rename"); p.Status != StatusBuild {
		t.Errorf("status %s, want build-conflict", p.Status)
	}
	if p := r.pair(a, "main", "caller"); p.Status.Severe() {
		t.Errorf("main × caller: %s", p.Headline())
	}
}

// Commits two branches share belong to neither, also when main has moved on.
func TestStackedBranchesOnAMovedBase(t *testing.T) {
	double := "package m\n\nfunc Price(n int) int { return n * 2 }\n"
	r := newRepo(t, map[string]string{"go.mod": goMod, "p.go": "package m\n\nfunc Price(n int) int { return n }\n"})
	r.branch("first", "main")
	r.commit("first", map[string]string{"p.go": double})
	r.branch("second", "first")
	r.commit("second", map[string]string{"q.go": "package m\n\nfunc Quote(n int) int { return Price(n) + 1 }\n"})
	r.checkout("main")
	r.commit("main", map[string]string{"c.go": "package m\n\nfunc C() int { return 3 }\n"})
	if p := r.pair(r.analyzer(onMain()), "first", "second"); p.Status != StatusIndep || len(p.Findings) > 0 {
		t.Errorf("stacked branches: status %s, findings %v", p.Status, p.Findings)
	}
}

func TestConflictWithTheBaseIsReportedAsSuch(t *testing.T) {
	r := newRepo(t, map[string]string{"go.mod": goMod, "a.go": "package m\n\nconst V = 1\n"})
	r.branch("x/stuck", "main")
	r.commit("x/stuck", map[string]string{"a.go": "package m\n\nconst V = 2\n"})
	r.checkout("main")
	r.commit("main", map[string]string{"a.go": "package m\n\nconst V = 3\n"})
	r.branch("x/fine", "main")
	r.commit("x/fine", map[string]string{"b.go": "package m\n\nconst W = 1\n"})
	p := r.pair(r.analyzer(onMain()), "x/fine", "x/stuck")
	if p.Status != StatusText || !strings.Contains(p.Headline(), "stuck conflicts with main itself in a.go") {
		t.Fatalf("status %s: %s", p.Status, p.Headline())
	}
	run := &Run{Branches: []string{"x/fine", "x/stuck"}, Pairs: []*PairReport{p}}
	var md, txt strings.Builder
	run.WriteMarkdown(&md, "x/fine")
	run.WriteText(&txt)
	if strings.Contains(md.String(), "git conflicts with") || !strings.Contains(md.String(), "stuck conflicts with main itself") {
		t.Errorf("comment blames the pair:\n%s", md.String())
	}
	if !strings.Contains(txt.String(), "Can't merge even alone:\n  stuck conflicts with main") {
		t.Errorf("text report:\n%s", txt.String())
	}
}

func TestMarkdownCountsTheBaseApart(t *testing.T) {
	r := staleRepo(t)
	a := r.analyzer(onMain())
	run := &Run{Branches: []string{"main", "stale", "innocent"}, Pairs: []*PairReport{r.pair(a, "main", "stale"), r.pair(a, "stale", "innocent")}}
	var sb strings.Builder
	run.WriteMarkdown(&sb, "stale")
	if s := sb.String(); !strings.Contains(s, "breaks with the latest `main`") || strings.Contains(s, "other open PR") {
		t.Errorf("headline should be about main, not another pull request:\n%s", s)
	}
}

// ---- checkouts ----

func TestCheckoutKeepsExportIgnoredFiles(t *testing.T) {
	r := newRepo(t, map[string]string{".gitattributes": "*_test.go export-ignore\n", "svc/a_test.go": "package svc\n", "svc/a.go": "package svc\n"})
	for _, c := range []struct{ repo, want string }{{r.dir, "svc/a_test.go"}, {filepath.Join(r.dir, "svc"), "a_test.go"}} {
		g := Git{Dir: c.repo}
		commit, err := g.Resolve("main")
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "co")
		if err := g.Checkout(commit, out); err != nil {
			t.Fatal(err)
		}
		if !fileExists(out, c.want) {
			t.Errorf("checkout of %s is missing %s", c.repo, c.want)
		}
		if fileExists(filepath.Dir(out), "co.index") {
			t.Error("temporary index left behind")
		}
	}
}

// ---- npm workspaces ----

func workspaceRepo(t *testing.T, sharedPkg string, ignored map[string]string) *repo {
	r := newRepo(t, map[string]string{
		".gitignore":                   "node_modules\ndist\n",
		"package.json":                 `{"private":true,"type":"module","workspaces":["packages/*","apps/*"]}`,
		"packages/shared/package.json": sharedPkg,
		"packages/shared/index.js":     "export const isOpen = () => true;\n",
		"apps/web/package.json":        `{"name":"web","type":"module"}`,
		"apps/web/a.js":                "export const a = 1;\n",
	})
	r.branch("rename", "main")
	r.commit("rename", map[string]string{"packages/shared/index.js": "export const isOpenAt = () => true;\n"})
	r.branch("caller", "main")
	r.commit("caller", map[string]string{"apps/web/b.js": "import { isOpen } from '@club/shared';\nexport const b = () => isOpen();\n"})
	r.checkout("main")
	writeFiles(t, r.dir, ignored)
	writeFiles(t, r.dir, map[string]string{"node_modules/left-pad/package.json": `{"name":"left-pad"}`, "node_modules/.vite/x": "", "node_modules/@club/.keep": ""})
	if err := os.Symlink("../../packages/shared", filepath.Join(r.dir, "node_modules/@club/shared")); err != nil {
		t.Fatal(err)
	}
	return r
}

// The working tree has main's copy of the shared package. Each version must
// import its own, or a rename in it can never break anyone.
func TestWorkspacePackagesComeFromTheCheckout(t *testing.T) {
	r := workspaceRepo(t, `{"name":"@club/shared","type":"module","main":"index.js"}`, nil)
	a := r.analyzer(onMain())
	p := r.pair(a, "caller", "rename")
	if p.Status != StatusBuild || !strings.Contains(p.Findings[0].Detail, "isOpen") {
		t.Fatalf("status %s, findings %v", p.Status, p.Findings)
	}
	commit, _ := a.WS.Git.Resolve("main")
	dir, err := a.WS.Dir(commit)
	if err != nil {
		t.Fatal(err)
	}
	if !fileExists(dir, "node_modules/left-pad/package.json") || fileExists(dir, "node_modules/.vite") {
		t.Error("packages should be linked and tool caches should not")
	}
}

func TestWorkspacePackageUsedThroughItsBuildIsUnchecked(t *testing.T) {
	r := workspaceRepo(t, `{"name":"@club/shared","type":"module","exports":{".":{"default":"./dist/index.js"}}}`,
		map[string]string{"packages/shared/dist/index.js": "export const isOpen = () => true;\n"})
	p := r.pair(r.analyzer(onMain()), "caller", "rename")
	if p.Status != StatusUnchecked || !strings.Contains(strings.Join(p.Unchecked, " "), "@club/shared is imported through build output") {
		t.Fatalf("status %s, unchecked %v, findings %v", p.Status, p.Unchecked, p.Findings)
	}
}

// ---- Vitest and Jest ----

// fakeRunner stands in for Vitest or Jest: it writes a report in their JSON
// format in which "last slot" passes only while hours.js closes at 22.
const fakeRunner = `#!/usr/bin/env node
const fs = require('fs'), path = require('path');
const out = process.argv.find(a => a.startsWith('--outputFile=')).slice(13);
const root = fs.realpathSync(process.cwd());
const closes = fs.readFileSync('hours.js', 'utf8').includes('22');
const results = [];
if (fs.existsSync('lit.test.js')) results.push({ name: path.join(root, 'lit.test.js'), status: closes ? 'passed' : 'failed', message: '', assertionResults: [
  { fullName: 'hours last slot', status: closes ? 'passed' : 'failed', failureMessages: closes ? [] : ['Error: \u001b[31mexpected true\u001b[39m\n    at ' + root + '/lit.test.js:1:1'] },
  { fullName: 'hours later', status: 'pending', failureMessages: [] }] });
if (fs.existsSync('load.test.js')) results.push({ name: path.join(root, 'load.test.js'), status: closes ? 'passed' : 'failed', message: closes ? '' : "Cannot find module '" + root + "/gone.js'",
  assertionResults: closes ? [{ fullName: 'x', status: 'passed', failureMessages: [] }] : [] });
if (fs.existsSync('FLAKY')) {
  const seen = path.join(process.env.CLASH_FLAKY, path.basename(root));
  const again = fs.existsSync(seen); fs.writeFileSync(seen, '');
  const merged = !closes && fs.existsSync('other.js');
  results.push({ name: path.join(root, 'f.test.js'), status: 'passed', message: '', assertionResults: [{ fullName: 'flaky', status: merged && !again ? 'failed' : 'passed', failureMessages: ['x'] }] });
}
fs.writeFileSync(out, JSON.stringify({ testResults: results }));
`

func suiteRepo(t *testing.T, runner, right string) *repo {
	r := newRepo(t, map[string]string{".gitignore": "node_modules\n",
		"package.json": `{"scripts":{"test":"` + runner + `"},"devDependencies":{"` + runner + `":"*"}}`,
		"hours.js":     "exports.close = () => 22;\n"})
	r.branch("winter", "main")
	r.commit("winter", map[string]string{"hours.js": "exports.close = () => 21;\n"})
	r.branch("lights", "main")
	r.commit("lights", map[string]string{right: "// a test\n", "other.js": "exports.o = 1;\n"})
	r.checkout("main")
	return r
}

func installRunner(t *testing.T, r *repo, runner string) {
	writeFiles(t, r.dir, map[string]string{"node_modules/.bin/" + runner: fakeRunner})
	if err := os.Chmod(filepath.Join(r.dir, "node_modules/.bin", runner), 0o755); err != nil {
		t.Fatal(err)
	}
}

func withTests() Options {
	o := onMain()
	o.RunTests = true
	return o
}

func TestVitestAndJestSuitesRun(t *testing.T) {
	for _, runner := range []string{"vitest", "jest"} {
		t.Run(runner, func(t *testing.T) {
			r := suiteRepo(t, runner, "lit.test.js")
			installRunner(t, r, runner)
			p := r.pair(r.analyzer(withTests()), "lights", "winter")
			if p.Status != StatusTest || len(p.Findings) != 1 {
				t.Fatalf("status %s, findings %v, unchecked %v", p.Status, p.Findings, p.Unchecked)
			}
			f := p.Findings[0]
			if f.Where != "“hours last slot”" || f.Title != "passes on lights, fails after merging" || f.Detail != "lit.test.js\nexpected true" {
				t.Errorf("finding: %+v", f)
			}
		})
	}
	t.Run("file stops loading", func(t *testing.T) {
		r := suiteRepo(t, "vitest", "load.test.js")
		installRunner(t, r, "vitest")
		p := r.pair(r.analyzer(withTests()), "lights", "winter")
		if p.Status != StatusTest || p.Findings[0].Where != "load.test.js" || p.Findings[0].Detail != "Cannot find module 'gone.js'" {
			t.Fatalf("status %s, findings %+v", p.Status, p.Findings)
		}
	})
}

func TestSuiteThatCannotRunIsUnchecked(t *testing.T) {
	r := suiteRepo(t, "vitest", "lit.test.js")
	p := r.pair(r.analyzer(withTests()), "lights", "winter")
	if p.Status != StatusUnchecked || !strings.Contains(p.Headline(), "Vitest isn't installed") {
		t.Fatalf("status %s: %s", p.Status, p.Headline())
	}
	// A branch that changes nothing a test could notice hides nothing.
	r.branch("docs", "main")
	r.commit("docs", map[string]string{"README.md": "hello\n"})
	if p := r.pair(r.analyzer(withTests()), "docs", "winter"); p.Status == StatusUnchecked {
		t.Errorf("docs-only branch reported as unchecked: %v", p.Unchecked)
	}
}

func TestFlakyFailureIsNotReported(t *testing.T) {
	t.Setenv("CLASH_FLAKY", t.TempDir())
	r := suiteRepo(t, "vitest", "FLAKY")
	installRunner(t, r, "vitest")
	p := r.pair(r.analyzer(withTests()), "lights", "winter")
	if p.Status.Severe() || !strings.Contains(strings.Join(p.Notes, " "), "flaky") {
		t.Fatalf("status %s, findings %v, notes %v", p.Status, p.Findings, p.Notes)
	}
}

func TestSuiteDiscovery(t *testing.T) {
	names := func(files map[string]string) string {
		var out []string
		for _, s := range testSuites(writeModule(t, files)) {
			out = append(out, strings.TrimSpace(s.dir+":"+s.runner+" "+s.config))
		}
		return strings.Join(out, ", ")
	}
	for _, c := range []struct {
		name, want string
		files      map[string]string
	}{
		{"script with config", ".:jest jest.unit.js", map[string]string{"package.json": `{"scripts":{"test":"NODE_ENV=test jest -c jest.unit.js"}}`}},
		{"dependency only", ".:vitest", map[string]string{"package.json": `{"devDependencies":{"vitest":"1"}}`}},
		{"node:test project", "", map[string]string{"package.json": `{"scripts":{"test":"node --test"}}`}},
		{"packages with a shared runner", "apps/web:vitest, packages/a:jest", map[string]string{
			"package.json":            `{"scripts":{"test":"turbo test"},"devDependencies":{"vitest":"1"}}`,
			"apps/web/package.json":   `{"scripts":{"test":"vitest run"}}`,
			"packages/a/package.json": `{"jest":{"preset":"ts-jest"}}`}},
		{"root projects cover packages", ".:vitest", map[string]string{
			"package.json": `{}`, "vitest.config.ts": "export default { test: { projects: ['apps/*'] } }",
			"apps/web/package.json": `{"scripts":{"test":"vitest run"}}`}},
	} {
		if got := names(c.files); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
