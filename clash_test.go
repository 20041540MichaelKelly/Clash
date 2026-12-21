package clash

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ---- judging rules ----

// outputs builds the four versions' results from per-input tuples.
func outputs(rows [][4]string) Outputs {
	var o Outputs
	for _, r := range rows {
		o.Base, o.Left, o.Right, o.Merge = append(o.Base, r[0]), append(o.Left, r[1]), append(o.Right, r[2]), append(o.Merge, r[3])
	}
	o.BaseAgain, o.MergeAgain = o.Base, o.Merge
	return o
}

func judgeRows(rows ...[4]string) *Finding {
	in := make([]string, len(rows))
	for i := range in {
		in[i] = string(rune('a' + i))
	}
	return Judge("F()", in, outputs(rows))
}

func TestJudgeKinds(t *testing.T) {
	cases := []struct {
		name string
		rows [][4]string // base, left, right, merge
		want string      // "" = no conflict
	}{
		{"clean one-sided change", [][4]string{{"1", "2", "1", "2"}}, ""},
		{"clean both untouched", [][4]string{{"1", "1", "1", "1"}}, ""},
		{"lost change", [][4]string{{"1", "2", "1", "1"}}, KindLost},
		{"unexpected change", [][4]string{{"1", "1", "1", "5"}}, KindUnexpected},
		{"interference", [][4]string{{"1", "1", "2", "3"}}, KindInterference},
		{"duplicate: same change everywhere, applied twice", [][4]string{{"100", "90", "90", "81"}, {"5", "5", "5", "5"}}, KindDuplicate},
		{"stacked: same effect only on some inputs", [][4]string{{"100", "90", "90", "81"}, {"100", "90", "100", "90"}}, KindStacked},
		{"additive composition is fine", [][4]string{{"100", "90", "95", "85"}}, ""},
		{"one side wins is fine", [][4]string{{"100", "90", "95", "90"}}, ""},
		{"non-additive combination", [][4]string{{"100", "90", "95", "70"}}, KindCombined},
		{"non-numeric combination", [][4]string{{`"a"`, `"b"`, `"c"`, `"d"`}}, KindCombined},
		{"severity order: lost beats interference", [][4]string{{"1", "1", "2", "3"}, {"1", "2", "1", "1"}}, KindLost},
	}
	for _, c := range cases {
		got := judgeRows(c.rows...)
		switch {
		case c.want == "" && got != nil:
			t.Errorf("%s: want no conflict, got %s", c.name, got.Kind)
		case c.want != "" && (got == nil || got.Kind != c.want):
			t.Errorf("%s: want %s, got %+v", c.name, c.want, got)
		}
	}
}

func TestJudgeIgnoresNondeterministicOutputs(t *testing.T) {
	o := outputs([][4]string{{"1", "2", "1", "1"}})
	o.MergeAgain = []string{"7"} // merge result changed between runs
	if got := Judge("F()", []string{"a"}, o); got != nil {
		t.Fatalf("flaky output must be ignored, got %+v", got)
	}
}

func TestSeverity(t *testing.T) {
	for _, k := range []string{KindDuplicate, KindLost, KindUnexpected} {
		if !SevereKind(k) {
			t.Errorf("%s should be severe", k)
		}
	}
	for _, k := range []string{KindInterference, KindStacked, KindCombined} {
		if SevereKind(k) {
			t.Errorf("%s should need review, not block", k)
		}
	}
}

func TestInputScorePrefersSmallReadableInputs(t *testing.T) {
	if inputScore(`"tea", 1, true, "IE"`) >= inputScore(`"tea", 3901, true, ""`) {
		t.Fatal("small, non-empty inputs should rank first")
	}
}

// ---- code analysis ----

func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/m\n\ngo 1.22\n"
	for name, body := range files {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestChangedIgnoresCommentsAndFindsEdits(t *testing.T) {
	a, _ := ParseModule(writeModule(t, map[string]string{"a.go": "package m\n\n// Old doc.\nfunc F() int { return 1 }\nfunc G() int { return 2 }\n"}))
	b, _ := ParseModule(writeModule(t, map[string]string{"a.go": "package m\n\n// New doc!\nfunc F() int { return 1 }\nfunc G() int { return 3 }\nfunc H() {}\n"}))
	ch := Changed(a, b)
	if ch["..F"] || !ch["..G"] || !ch["..H"] {
		t.Fatalf("changed = %v; want G and H only", ch)
	}
}

func TestReachesFollowsCallsAcrossPackages(t *testing.T) {
	c, err := ParseModule(writeModule(t, map[string]string{
		"a.go":      "package m\n\nimport \"example.com/m/util\"\n\nfunc Top() int { return mid() }\nfunc mid() int { return util.Leaf() }\nfunc Other() int { return 0 }\n",
		"util/u.go": "package util\n\nfunc Leaf() int { return 1 }\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Reaches(map[string]bool{"util.Leaf": true})
	if !r["..Top"] || !r["..mid"] || r["..Other"] {
		t.Fatalf("reaches = %v", r)
	}
}

func TestReachesHandlesRecursion(t *testing.T) {
	c, _ := ParseModule(writeModule(t, map[string]string{
		"a.go": "package m\n\nfunc A(n int) int { if n == 0 { return leaf() }; return B(n-1) }\nfunc B(n int) int { return A(n) }\nfunc leaf() int { return 1 }\n",
	}))
	r := c.Reaches(map[string]bool{"..leaf": true})
	if !r["..A"] || !r["..B"] {
		t.Fatalf("mutual recursion lost: %v", r)
	}
}

// ---- probes ----

func TestProbesCompileAndRunWithStructsAndNamedTypes(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"a.go": `package m

type Cents int
type Line struct {
	SKU string
	Qty int
}

var prices = map[string]Cents{"tea": 350}

func Price(l Line, rush bool) (Cents, error) {
	if l.Qty < 0 {
		panic("negative")
	}
	p := prices[l.SKU] * Cents(l.Qty)
	if rush {
		p += 500
	}
	return p, nil
}
`,
		"a_test.go": "package m\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { this does not compile }\n",
	})
	c, err := ParseModule(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := BuildProbe(c, "..Price", ProbeConfig{Inputs: 50, Dirs: []string{dir}, Literals: true, CallSites: true})
	if p == nil {
		t.Fatal("Price should be probeable")
	}
	if !strings.Contains(strings.Join(p.Inputs, " "), `"tea"`) {
		t.Error("inputs should reuse string literals from the package")
	}
	res, err := RunProbes(dir, []*ProbeSpec{p})
	if err != nil {
		t.Fatalf("probe run (with a broken test file set aside): %v", err)
	}
	sawPanic, sawValue := false, false
	for _, out := range res["Price"] {
		sawPanic = sawPanic || strings.HasPrefix(out, "panic:")
		sawValue = sawValue || (strings.HasSuffix(out, " | nil") && out != "0 | nil")
	}
	if !sawValue || !sawPanic {
		t.Fatalf("expected values and recovered panics, got %v", res["Price"][:5])
	}
	if _, err := os.Stat(filepath.Join(dir, "a_test.go")); err != nil {
		t.Fatal("original test file must be restored")
	}
}

func TestUnprobeableFunctionsAreSkipped(t *testing.T) {
	c, _ := ParseModule(writeModule(t, map[string]string{
		"a.go": "package m\n\nfunc Fn() func() { return nil }\nfunc NoResult(x int) {}\nfunc Ch(c chan int) int { return 0 }\nfunc Gen[T any](x T) T { return x }\n",
	}))
	for _, k := range []string{"..Fn", "..NoResult", "..Ch", "..Gen"} {
		if BuildProbe(c, k, ProbeConfig{Inputs: 10, Literals: true}) != nil {
			t.Errorf("%s should be skipped", k)
		}
	}
}

func TestMethodProbesBuildReceiversAndRecordState(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.12\n", // the harness must not need newer Go
		"a.go": `package m

type Counter struct {
	n    int
	hits map[string]int
}

func NewCounter(start int) *Counter { return &Counter{n: start, hits: map[string]int{}} }

func (c *Counter) Add(k string) { c.n++; c.hits[k]++ }
func (c Counter) Total() int    { return c.n }
func Box(x int) *int            { return &x }
`,
	})
	c, err := ParseModule(dir)
	if err != nil {
		t.Fatal(err)
	}
	add := BuildProbe(c, "..Counter.Add", ProbeConfig{Inputs: 12, Literals: true})
	if add == nil || add.RecvType != "Counter" || len(add.Deps) != 1 || add.Deps[0] != "..NewCounter" {
		t.Fatalf("Add should be probed with NewCounter receivers: %+v", add)
	}
	add.State = []string{"n", "hits"}
	box := BuildProbe(c, "..Box", ProbeConfig{Inputs: 5, Literals: true})
	res, err := RunProbes(dir, []*ProbeSpec{add, box})
	if err != nil {
		t.Fatal(err)
	}
	sawState, sawPanic := false, false
	for _, out := range res["Counter.Add"] {
		sawState = sawState || (strings.HasPrefix(out, "state n: ") && strings.Contains(out, "hits: map["))
		sawPanic = sawPanic || strings.Contains(out, "nil map") // the zero Counter has no map
	}
	if !sawState || !sawPanic {
		t.Fatalf("want recorded state and a recovered nil-map panic, got %v", res["Counter.Add"])
	}
	for _, out := range res["Box"] {
		if !strings.HasPrefix(out, "&") || strings.Contains(out, "0x") {
			t.Fatalf("pointer results print by value, not address: %q", out)
		}
	}
}

// ---- end to end on the demo repository ----

func TestDemoRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	repo := filepath.Join(t.TempDir(), "shop")
	if out, err := exec.Command("go", "run", "./cmd/mkdemo", repo).CombinedOutput(); err != nil {
		t.Fatalf("mkdemo: %v\n%s", err, out)
	}
	ws, err := NewWorkspace(Git{Dir: repo})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	an := NewAnalyzer(ws, DefaultOptions())
	want := []struct {
		a, b   string
		status Status
		kind   string
	}{
		{"ana/member-discount", "ben/member-pricing", StatusBehavior, KindDuplicate},
		{"cara/free-shipping", "dev/bulk-discount", StatusTest, ""},
		{"eve/multi-currency", "finn/price-labels", StatusBuild, ""},
		{"dev/bulk-discount", "eve/multi-currency", StatusText, ""},
		{"ana/member-discount", "dev/bulk-discount", StatusDivergent, KindStacked},
		{"ana/member-discount", "gil/country-case", StatusClean, ""},
		{"cara/free-shipping", "gil/country-case", StatusClean, ""},
		{"ana/member-discount", "finn/price-labels", StatusIndep, ""},
	}
	for _, w := range want {
		r, err := an.AnalyzePair(w.a, w.b)
		if err != nil {
			t.Fatal(err)
		}
		if r.Status != w.status {
			t.Errorf("%s × %s: status %s, want %s (%+v)", w.a, w.b, r.Status, w.status, r.Findings)
			continue
		}
		if b := r.Of(LayerBehaviour); w.kind != "" && (len(b) == 0 || b[0].Kind != w.kind) {
			t.Errorf("%s × %s: kind %+v, want %s", w.a, w.b, b, w.kind)
		}
		if tests := r.Of(LayerTests); w.status == StatusTest && (len(tests) != 1 || !strings.Contains(tests[0].Where, "TestFreeShippingThreshold")) {
			t.Errorf("test conflict should name TestFreeShippingThreshold, got %+v", tests)
		}
	}
	// The headline witness: a member buying one tea in Ireland.
	r, _ := an.AnalyzePair("ana/member-discount", "ben/member-pricing")
	w := r.Of(LayerBehaviour)[0].Witnesses[0]
	if w.Input != `"tea", 1, true, "IE"` || w.Merge != "779" || w.Want != "810" {
		t.Errorf("headline witness = %+v", w)
	}
}

func TestFullStackDemoRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	repo := filepath.Join(t.TempDir(), "club")
	if out, err := exec.Command("go", "run", "./cmd/mkdemo", "-stack", "fullstack", repo).CombinedOutput(); err != nil {
		t.Fatalf("mkdemo: %v\n%s", err, out)
	}
	ws, err := NewWorkspace(Git{Dir: repo})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	an := NewAnalyzer(ws, DefaultOptions())
	want := []struct {
		a, b   string
		status Status
		detail string // substring that must appear in the findings
	}{
		{"ana/member-discount", "ben/member-quote", StatusBehavior, "applies it twice"},
		{"cara/winter-hours", "dev/floodlights", StatusTest, "last slot of the day is floodlit"},
		{"dev/floodlights", "eve/rename-is-open", StatusBuild, "does not provide an export named 'isOpen'"},
		{"eve/rename-is-open", "finn/availability-api", StatusBuild, "availability.ts"},
		{"gil/member-phone", "hana/sms-reminders", StatusSchema, "duplicate column name: phone"},
		{"gil/member-phone", "hana/sms-reminders", StatusSchema, "defines field \"phone\" twice"},
		{"ivan/full-name", "jo/member-search", StatusSchema, "no such column"},
		{"ivan/full-name", "jo/member-search", StatusSchema, "src/lib/search.ts: uses Member.name"},
		{"cara/winter-hours", "eve/rename-is-open", StatusClean, ""}, // a pure rename is not a conflict
		{"cara/winter-hours", "finn/availability-api", StatusDivergent, "openHours"},
		{"gil/member-phone", "ivan/full-name", StatusIndep, ""},
		{"ana/member-discount", "gil/member-phone", StatusIndep, ""},
	}
	for _, w := range want {
		r, err := an.AnalyzePair(w.a, w.b)
		if err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		run := &Run{Branches: []string{w.a, w.b}, Pairs: []*PairReport{r}}
		run.WriteText(&sb)
		if r.Status != w.status {
			t.Errorf("%s × %s: status %s, want %s\n%s", w.a, w.b, r.Status, w.status, sb.String())
			continue
		}
		if w.detail != "" && !strings.Contains(sb.String(), w.detail) {
			t.Errorf("%s × %s: report lacks %q\n%s", w.a, w.b, w.detail, sb.String())
		}
	}
}

// Parallel analysis must give exactly the sequential results.
func TestParallelMatchesSequential(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	repo := filepath.Join(t.TempDir(), "club")
	if out, err := exec.Command("go", "run", "./cmd/mkdemo", "-stack", "fullstack", repo).CombinedOutput(); err != nil {
		t.Fatalf("mkdemo: %v\n%s", err, out)
	}
	branches := []string{"ana/member-discount", "ben/member-quote", "cara/winter-hours", "dev/floodlights", "eve/rename-is-open", "gil/member-phone", "hana/sms-reminders"}
	var pairs [][2]string
	for i := range branches {
		for j := i + 1; j < len(branches); j++ {
			pairs = append(pairs, [2]string{branches[i], branches[j]})
		}
	}
	summarise := func(workers int) []string {
		ws, err := NewWorkspace(Git{Dir: repo})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		opt := DefaultOptions()
		opt.Workers = workers
		rs, err := NewAnalyzer(ws, opt).RunPairs(pairs, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rs {
			out = append(out, r.Left+"×"+r.Right+"="+string(r.Status)+":"+r.Headline())
		}
		return out
	}
	seq, par := summarise(1), summarise(4)
	if strings.Join(seq, "\n") != strings.Join(par, "\n") {
		t.Fatalf("parallel differs from sequential:\nseq:\n%s\npar:\n%s", strings.Join(seq, "\n"), strings.Join(par, "\n"))
	}
}

func TestProbeRunsSurviveExitHangAndCompileErrors(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"a.go": `package m

import "os"

func Exit(x int) int { if x == 3 { os.Exit(2) }; return x * 10 }
func Hang(x int) int { if x == 2 { select {} }; return x }
`,
	})
	mk := func(name string, calls ...string) *ProbeSpec {
		return &ProbeSpec{Key: ".." + name, Pkg: ".", PkgName: "m", Name: name, nres: 1, Lang: "go", Calls: calls}
	}
	exit := mk("Exit", "Exit(1)", "Exit(3)", "Exit(4)")
	hang := mk("Hang", "Hang(1)", "Hang(2)", "Hang(5)")
	bad := &ProbeSpec{Key: "..Bad", Pkg: ".", PkgName: "m", Name: "Bad", nres: 1, Lang: "go", Calls: []string{`Exit("not an int")`}}
	res, err := RunProbes(dir, []*ProbeSpec{exit, bad, hang})
	if err == nil || !strings.Contains(err.Error(), "Bad") {
		t.Fatalf("the probe that does not compile should be reported, got %v", err)
	}
	want := map[string][]string{
		"Exit": {"10", "crash: ", "40"},
		"Hang": {"1", "timeout", "5"},
	}
	for fn, outs := range want {
		for i, w := range outs {
			if got := res[fn][i]; !strings.HasPrefix(got, w) {
				t.Errorf("%s call %d = %q, want prefix %q", fn, i, got, w)
			}
		}
	}
}

// ---- unchecked layers ----

func TestUncheckedPairIsNotCountedSafe(t *testing.T) {
	broken := &PairReport{Left: "a", Right: "b", Unchecked: []string{"build: 4 of 4 units already fail on a branch by themselves (x.ts)"}}
	broken.finish()
	if broken.Status != StatusUnchecked || broken.Status.Severe() {
		t.Fatalf("status %s, want unchecked and not severe", broken.Status)
	}
	review := &PairReport{Left: "a", Right: "c", Findings: []Finding{{Layer: LayerBehaviour, Severity: Review, Kind: KindStacked}}, Unchecked: broken.Unchecked}
	review.finish()
	if review.Status != StatusDivergent {
		t.Errorf("a real finding should outrank unchecked, got %s", review.Status)
	}
	run := &Run{Branches: []string{"a", "b"}, Pairs: []*PairReport{broken}}
	var sb strings.Builder
	run.WriteText(&sb)
	if !strings.Contains(sb.String(), "0 safe, 1 unchecked.") || !strings.Contains(sb.String(), "couldn't check: build: 4 of 4") {
		t.Errorf("summary missing unchecked count:\n%s", sb.String())
	}
}

func TestEveryFileBrokenMakesBuildUnchecked(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	broken := func(n int) string {
		return "import { nope } from './missing.ts';\nexport const v = " + string(rune('0'+n)) + ";\n"
	}
	writeFiles(t, dir, map[string]string{
		"package.json": "{\"name\":\"x\",\"type\":\"module\"}\n", "src/a.ts": broken(1), "src/b.ts": broken(1),
	})
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	gitIn(t, dir, "checkout", "-q", "-b", "l", "main")
	writeFiles(t, dir, map[string]string{"src/a.ts": broken(2)})
	gitIn(t, dir, "commit", "-q", "-am", "l")
	gitIn(t, dir, "checkout", "-q", "-b", "r", "main")
	writeFiles(t, dir, map[string]string{"src/b.ts": broken(2)})
	gitIn(t, dir, "commit", "-q", "-am", "r")

	ws, _ := NewWorkspace(Git{Dir: dir})
	defer ws.Close()
	r, err := NewAnalyzer(ws, DefaultOptions()).AnalyzePair("l", "r")
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusUnchecked || len(r.Unchecked) != 1 || !strings.HasPrefix(r.Unchecked[0], "build: 2 of 2 units") {
		t.Fatalf("status %s, unchecked %v, notes %v", r.Status, r.Unchecked, r.Notes)
	}
}

// A pre-broken file only hides a conflict when a branch changes it; a type
// check that fails as a whole hides everything.
func TestBrokenUnitsUncheckOnlyWhenChanged(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	analyze := func(t *testing.T, base, left, right map[string]string) *PairReport {
		dir := t.TempDir()
		gitIn(t, dir, "init", "-q", "-b", "main")
		writeFiles(t, dir, base)
		if _, ok := base["node_modules/.bin/tsc"]; ok {
			if err := os.Chmod(filepath.Join(dir, "node_modules/.bin/tsc"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		gitIn(t, dir, "add", "-A")
		gitIn(t, dir, "commit", "-q", "-m", "base")
		for name, files := range map[string]map[string]string{"l": left, "r": right} {
			gitIn(t, dir, "checkout", "-q", "-b", name, "main")
			writeFiles(t, dir, files)
			gitIn(t, dir, "add", "-A")
			gitIn(t, dir, "commit", "-q", "-m", name)
		}
		ws, _ := NewWorkspace(Git{Dir: dir})
		defer ws.Close()
		r, err := NewAnalyzer(ws, DefaultOptions()).AnalyzePair("l", "r")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	base := map[string]string{
		"package.json":  "{\"name\":\"x\",\"type\":\"module\"}\n",
		"src/broken.ts": "import { nope } from './missing.ts';\nexport const b = 1;\n",
		"src/a.ts":      "export const a = 1;\n", "src/c.ts": "export const c = 1;\n",
	}
	t.Run("untouched", func(t *testing.T) {
		r := analyze(t, base, map[string]string{"src/a.ts": "export const a = 2;\n"}, map[string]string{"src/c.ts": "export const c = 2;\n"})
		if r.Status == StatusUnchecked || len(r.Notes) == 0 {
			t.Fatalf("status %s, unchecked %v, notes %v", r.Status, r.Unchecked, r.Notes)
		}
	})
	t.Run("changed", func(t *testing.T) {
		r := analyze(t, base, map[string]string{"src/broken.ts": "import { nope } from './missing.ts';\nexport const b = 2;\n"},
			map[string]string{"src/c.ts": "export const c = 2;\n"})
		if r.Status != StatusUnchecked || len(r.Unchecked) != 1 || !strings.Contains(r.Unchecked[0], "(src/broken.ts)") {
			t.Fatalf("status %s, unchecked %v, notes %v", r.Status, r.Unchecked, r.Notes)
		}
	})
	t.Run("type check crashes", func(t *testing.T) {
		crash := map[string]string{"tsconfig.json": "{\"include\":[\"src\"]}\n", "node_modules/.bin/tsc": "#!/bin/sh\necho out of memory\nexit 3\n"}
		for k, v := range base {
			crash[k] = v
		}
		r := analyze(t, crash, map[string]string{"src/a.ts": "export const a = 2;\n"}, map[string]string{"src/c.ts": "export const c = 2;\n"})
		if r.Status != StatusUnchecked || len(r.Unchecked) == 0 || !strings.Contains(r.Unchecked[0], "type check tsconfig.json failed") {
			t.Fatalf("status %s, unchecked %v, notes %v", r.Status, r.Unchecked, r.Notes)
		}
	})
}
