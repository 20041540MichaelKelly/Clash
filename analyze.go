package clash

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Status of a pair, ordered from worst to best.
type Status string

const (
	StatusText      Status = "text-conflict"      // git cannot merge the files
	StatusBuild     Status = "build-conflict"     // merge does not compile, each side does
	StatusSchema    Status = "migration-conflict" // database migrations or Prisma schema break
	StatusTest      Status = "test-conflict"      // a test passes on each side, fails on the merge
	StatusBehavior  Status = "behavior-conflict"  // probes show the merge breaks one side's change
	StatusDivergent Status = "needs-review"       // interacting changes a human should confirm
	StatusClean     Status = "clean"              // interacting code, no conflict found
	StatusIndep     Status = "independent"        // changes never meet in the call graph
)

func (s Status) Rank() int {
	for i, x := range []Status{StatusText, StatusBuild, StatusSchema, StatusTest, StatusBehavior, StatusDivergent, StatusClean, StatusIndep} {
		if s == x {
			return i
		}
	}
	return 99
}

type TestConflict struct {
	Test    string `json:"test"`
	Package string `json:"package"`
	From    string `json:"from"` // which side the test exists on: left | right | both
	Output  string `json:"output"`
}

// Witness is one input on which the merge misbehaves.
type Witness struct {
	Input string `json:"input"`
	Base  string `json:"base"`
	Left  string `json:"left"`
	Right string `json:"right"`
	Merge string `json:"merge"`
	Want  string `json:"want,omitempty"`
}

type BehaviorConflict struct {
	Function  string    `json:"function"`
	Kind      string    `json:"kind"` // see Kind* constants
	Explain   string    `json:"explain"`
	Failing   int       `json:"failingInputs"`
	Total     int       `json:"totalInputs"`
	Witnesses []Witness `json:"witnesses"`
}

type PairReport struct {
	Left          string             `json:"left"`
	Right         string             `json:"right"`
	LeftTitle     string             `json:"leftTitle"`
	RightTitle    string             `json:"rightTitle"`
	Status        Status             `json:"status"`
	TextConflicts []string           `json:"textConflicts,omitempty"`
	AutoResolved  []string           `json:"autoResolved,omitempty"` // dependency files Clash resolved to keep checking
	BuildError    string             `json:"buildError,omitempty"`
	Tests         []TestConflict     `json:"testConflicts,omitempty"`
	Behavior      []BehaviorConflict `json:"behaviorConflicts,omitempty"`
	Schema        []SchemaFinding    `json:"schemaFindings,omitempty"`
	Interacting   []string           `json:"interactingSymbols,omitempty"`
	Probed        int                `json:"probedFunctions"`
	Skipped       []string           `json:"skippedFunctions,omitempty"`
	Notes         []string           `json:"notes,omitempty"`
}

// Options tune an analysis.
type Options struct {
	Inputs     int  // generated inputs per function
	MaxProbe   int  // functions probed per pair
	RunTests   bool // run the existing test suites
	MaxReports int  // behaviour conflicts reported per pair
}

func DefaultOptions() Options {
	return Options{Inputs: 200, MaxProbe: 40, RunTests: true, MaxReports: 4}
}

// Analyzer caches per-commit work across pairs.
type Analyzer struct {
	WS    *Workspace
	Opt   Options
	code  map[string]*Code
	tests map[string]testResults
	built map[string]buildResult
	cache map[string]cached // dir + probe-file hash → results

	schemaCache map[string]SchemaState
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

type cached struct {
	res map[string][]string
	err error
}

func NewAnalyzer(ws *Workspace, opt Options) *Analyzer {
	return &Analyzer{WS: ws, Opt: opt, code: map[string]*Code{}, tests: map[string]testResults{}, built: map[string]buildResult{}, cache: map[string]cached{}, schemaCache: map[string]SchemaState{}}
}

func (a *Analyzer) parse(commit string) (*Code, string, error) {
	dir, err := a.WS.Dir(commit)
	if err != nil {
		return nil, "", err
	}
	if c, ok := a.code[commit]; ok {
		return c, dir, nil
	}
	c, err := ParseRepo(dir)
	if err != nil {
		return nil, "", err
	}
	a.code[commit] = c
	return c, dir, nil
}

// buildResult is a checkout's compile/load state.
type buildResult struct {
	goErr   string            // Go: compile errors ("" = ok or no Go)
	nodeErr map[string]string // Node: module → load error
}

// build compiles Go packages and tests, and loads every Node module.
func (a *Analyzer) build(commit, dir string) buildResult {
	if b, ok := a.built[commit]; ok {
		return b
	}
	var b buildResult
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		cmd := exec.Command("go", "test", "-count=1", "-run", "^$", "./...")
		cmd.Dir = dir
		cmd.Env = goEnv()
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if cmd.Run() != nil {
			var keep []string
			for _, l := range strings.Split(out.String(), "\n") {
				if strings.HasPrefix(l, "ok ") || strings.HasPrefix(l, "?") || strings.HasPrefix(l, "FAIL") || strings.TrimSpace(l) == "" {
					continue
				}
				keep = append(keep, l)
			}
			b.goErr = firstLines(strings.Join(keep, "\n"), 8)
			if b.goErr == "" {
				b.goErr = "build failed"
			}
		}
	}
	if HasNode(dir) {
		b.nodeErr = NodeLoadErrors(dir)
	}
	a.built[commit] = b
	return b
}

func fileExists(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, rel))
	return err == nil
}

// buildConflict reports errors that exist only in the merge.
func buildConflict(m, l, r buildResult, mergeDir, leftDir, rightDir string) string {
	var out []string
	if m.goErr != "" && l.goErr == "" && r.goErr == "" {
		out = append(out, m.goErr)
	}
	for _, f := range sortedKeys(m.nodeErr) {
		inL, inR := fileExists(leftDir, f), fileExists(rightDir, f)
		if (inL && l.nodeErr[f] != "") || (inR && r.nodeErr[f] != "") || (!inL && !inR) {
			continue
		}
		out = append(out, f+": "+m.nodeErr[f])
	}
	return strings.Join(out, "\n")
}

type testOutcome struct {
	pass   bool
	output string
}

type testResults map[string]testOutcome // "pkg TestName" → outcome

func (a *Analyzer) runTests(commit, dir string) testResults {
	if r, ok := a.tests[commit]; ok {
		return r
	}
	res := testResults{}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		for k, v := range goTests(dir) {
			res[k] = v
		}
	}
	if HasNode(dir) {
		for k, v := range NodeTests(dir) {
			res[k] = v
		}
	}
	a.tests[commit] = res
	return res
}

func goTests(dir string) testResults {
	cmd := exec.Command("go", "test", "-count=1", "-json", "./...")
	cmd.Dir = dir
	cmd.Env = goEnv()
	var out bytes.Buffer
	cmd.Stdout = &out
	_ = cmd.Run()
	res := testResults{}
	logs := map[string]*strings.Builder{}
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var ev struct {
			Action, Package, Test, Output string
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Test == "" || strings.Contains(ev.Test, "/") {
			continue
		}
		k := ev.Package + " " + ev.Test
		switch ev.Action {
		case "output":
			if logs[k] == nil {
				logs[k] = &strings.Builder{}
			}
			logs[k].WriteString(ev.Output)
		case "pass":
			res[k] = testOutcome{pass: true}
		case "fail":
			o := ""
			if logs[k] != nil {
				o = logs[k].String()
			}
			res[k] = testOutcome{pass: false, output: o}
		}
	}
	return res
}

func cleanTestOutput(s string) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "=== RUN") || strings.HasPrefix(t, "--- FAIL") {
			continue
		}
		keep = append(keep, t)
	}
	return firstLines(strings.Join(keep, "\n"), 3)
}

// AnalyzePair checks what happens when left and right are merged.
func (a *Analyzer) AnalyzePair(left, right string) (*PairReport, error) {
	g := a.WS.Git
	r := &PairReport{Left: left, Right: right, LeftTitle: g.Subject(left), RightTitle: g.Subject(right)}
	lc, err := g.Resolve(left)
	if err != nil {
		return nil, err
	}
	rc, err := g.Resolve(right)
	if err != nil {
		return nil, err
	}
	bc, err := g.MergeBase(lc, rc)
	if err != nil {
		return nil, err
	}
	m, err := g.VirtualMerge(lc, rc)
	if err != nil {
		return nil, err
	}
	r.AutoResolved = m.AutoResolved
	if len(m.Conflicts) > 0 {
		r.Status, r.TextConflicts = StatusText, m.Conflicts
		return r, nil
	}

	base, baseDir, err := a.parse(bc)
	if err != nil {
		return nil, err
	}
	lcode, leftDir, err := a.parse(lc)
	if err != nil {
		return nil, err
	}
	rcode, rightDir, err := a.parse(rc)
	if err != nil {
		return nil, err
	}
	mcode, mergeDir, err := a.parse(m.Commit)
	if err != nil {
		return nil, err
	}

	// 1. Build conflicts: errors that exist only in the merge.
	mb, lb, rb := a.build(m.Commit, mergeDir), a.build(lc, leftDir), a.build(rc, rightDir)
	if e := buildConflict(mb, lb, rb, mergeDir, leftDir, rightDir); e != "" {
		r.Status, r.BuildError = StatusBuild, e
		return r, nil
	}
	if mb.goErr != "" {
		r.Notes = append(r.Notes, "the Go code does not build on a branch by itself; Go checks skipped")
	}

	// 2. Test conflicts: green on each side, red on the merge.
	if a.Opt.RunTests {
		lt, rt, mt := a.runTests(lc, leftDir), a.runTests(rc, rightDir), a.runTests(m.Commit, mergeDir)
		for _, k := range sortedTestKeys(mt) {
			mo := mt[k]
			if mo.pass {
				continue
			}
			lo, inL := lt[k]
			ro, inR := rt[k]
			if (!inL && !inR) || (inL && !lo.pass) || (inR && !ro.pass) {
				continue
			}
			from := "both"
			if inL && !inR {
				from = "left"
			} else if inR && !inL {
				from = "right"
			}
			parts := strings.SplitN(k, " ", 2)
			r.Tests = append(r.Tests, TestConflict{Test: parts[1], Package: parts[0], From: from, Output: cleanTestOutput(mo.output)})
		}
	}

	// 3. Database: migrations and Prisma schema.
	r.Schema = a.AnalyzeSchema(baseDir, leftDir, rightDir, mergeDir, left, right)

	// 4. Behaviour: probe every function that both changes can reach.
	chL, chR := Changed(base, lcode), Changed(base, rcode)
	renames := Renames(base, lcode)
	for k, v := range Renames(base, rcode) {
		renames[k] = v
	}
	reachL, reachR := mcode.Reaches(chL), mcode.Reaches(chR)
	var cands []string
	for k, s := range mcode.Symbols {
		if reachL[k] && reachR[k] && (s.Kind == "func" || s.Kind == "method") && (s.Lang != "ts" || s.ExportAs != "") {
			cands = append(cands, k)
		}
	}
	// Probe the most specific functions first: those changed by a side, then
	// those with the fewest dependants.
	sort.Slice(cands, func(i, j int) bool {
		ci, cj := chL[cands[i]] || chR[cands[i]], chL[cands[j]] || chR[cands[j]]
		if ci != cj {
			return ci
		}
		return cands[i] < cands[j]
	})
	r.Interacting = cands
	if len(cands) == 0 {
		r.Status = StatusIndep
		r.finalize()
		return r, nil
	}

	byPkg := map[string][]*ProbeSpec{}
	litDirs := []string{baseDir, leftDir, rightDir}
	for _, k := range cands {
		if r.Probed >= a.Opt.MaxProbe {
			r.Notes = append(r.Notes, fmt.Sprintf("probe limit reached (%d functions)", a.Opt.MaxProbe))
			break
		}
		var p *ProbeSpec
		if mcode.Symbols[k].Lang == "ts" {
			p = BuildTSProbe(mcode, k, a.Opt.Inputs)
		} else {
			p = BuildProbe(mcode, k, litDirs, a.Opt.Inputs)
		}
		if p == nil {
			r.Skipped = append(r.Skipped, k)
			continue
		}
		group := p.Pkg
		if p.Lang == "ts" {
			group = "\x00ts"
		}
		byPkg[group] = append(byPkg[group], p)
		r.Probed++
	}

	versions := []struct {
		name string
		code *Code
		dir  string
	}{{"base", base, baseDir}, {"left", lcode, leftDir}, {"right", rcode, rightDir}, {"merge", mcode, mergeDir}}

	for _, pkg := range sortedKeys(byPkg) {
		probes := byPkg[pkg]
		results := map[string]map[string][]string{} // version → fn → outputs
		for _, v := range versions {
			ok, back := probesFor(probes, v.code, mcode, renames)
			res, err := a.runWithFallback(v.dir, ok)
			res = remapResults(res, back)
			if err != nil {
				label := pkg
				if label == "\x00ts" {
					label = "typescript"
				}
				r.Notes = append(r.Notes, fmt.Sprintf("%s/%s: %v", v.name, label, err))
			}
			results[v.name] = res
		}
		// Second run of base and merge filters out non-deterministic functions.
		again := map[string]map[string][]string{}
		for _, v := range []int{0, 3} {
			ok, back := probesFor(probes, versions[v].code, mcode, renames)
			res, _ := a.runCached("again", versions[v].dir, ok)
			again[versions[v].name] = remapResults(res, back)
		}
		for _, p := range probes {
			if bc := judge(p, results, again); bc != nil {
				r.Behavior = append(r.Behavior, *bc)
			}
		}
	}
	sort.SliceStable(r.Behavior, func(i, j int) bool { return kindRank(r.Behavior[i].Kind) < kindRank(r.Behavior[j].Kind) })

	r.Status = StatusClean
	r.finalize()
	return r, nil
}

// finalize picks the worst status from everything found.
func (r *PairReport) finalize() {
	severeSchema, reviewSchema := false, false
	for _, f := range r.Schema {
		if f.Severe {
			severeSchema = true
		} else if f.Kind != "note" {
			reviewSchema = true
		}
	}
	switch {
	case severeSchema:
		r.Status = StatusSchema
	case len(r.Tests) > 0:
		r.Status = StatusTest
	case anySevere(r.Behavior):
		r.Status = StatusBehavior
	case len(r.Behavior) > 0 || reviewSchema:
		r.Status = StatusDivergent
	case r.Status == StatusIndep:
	default:
		r.Status = StatusClean
	}
}

// probesFor picks the probes that compile against a version. A function a
// branch renamed is called by its old name in versions that predate the
// rename, so a pure rename is not mistaken for a new function.
func probesFor(probes []*ProbeSpec, c, merged *Code, renames map[string]string) ([]*ProbeSpec, map[string]string) {
	var ok []*ProbeSpec
	back := map[string]string{} // result key in this version → probe result key
	for _, p := range probes {
		if p.compat(c, merged) {
			ok = append(ok, p)
			continue
		}
		oldKey, renamed := renames[p.Key]
		if !renamed || c.Symbols[oldKey] == nil {
			continue
		}
		old := c.Symbols[oldKey]
		alt := *p
		alt.Key, alt.Name = oldKey, old.Name
		if p.Lang == "ts" {
			alt.Export = old.ExportAs
			if alt.Export == "" || old.TSSig != p.Sig {
				continue
			}
		} else {
			if old.Signature() != p.Sig {
				continue
			}
			alt.Calls = make([]string, len(p.Calls))
			for i, call := range p.Calls {
				alt.Calls[i] = old.Name + strings.TrimPrefix(call, p.Name)
			}
		}
		ok = append(ok, &alt)
		back[alt.rk()] = p.rk()
	}
	return ok, back
}

func remapResults(res map[string][]string, back map[string]string) map[string][]string {
	for from, to := range back {
		if v, ok := res[from]; ok {
			res[to] = v
		}
	}
	return res
}

// runWithFallback runs probes together; if the package's probe file fails to
// build in this version, each function is retried on its own.
func (a *Analyzer) runWithFallback(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	return a.runCached("first", dir, probes)
}

// runCached keys results by run label, so the determinism re-run ("again")
// really executes a second time instead of reading the first run's output.
func (a *Analyzer) runCached(label, dir string, probes []*ProbeSpec) (map[string][]string, error) {
	if len(probes) == 0 {
		return map[string][]string{}, nil
	}
	var sum [32]byte
	if probes[0].Lang == "ts" {
		b, _ := json.Marshal(probes)
		var keys []string
		for _, p := range probes {
			keys = append(keys, p.Key+strings.Join(p.Calls, "\x00"))
		}
		sum = sha256.Sum256(append(b, []byte(strings.Join(keys, "\x01"))...))
	} else {
		sum = sha256.Sum256(probeFile(probes[0].PkgName, probes))
	}
	key := label + "\x00" + dir + "\x00" + string(sum[:])
	if c, ok := a.cache[key]; ok {
		return c.res, c.err
	}
	res, err := a.runUncached(dir, probes)
	a.cache[key] = cached{res, err}
	return res, err
}

func runProbesAny(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	if len(probes) > 0 && probes[0].Lang == "ts" {
		return RunTSProbes(dir, probes)
	}
	return RunProbes(dir, probes)
}

func (a *Analyzer) runUncached(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	if len(probes) > 0 && probes[0].Lang == "ts" {
		// The Node runner already isolates failures per function.
		return RunTSProbes(dir, probes)
	}
	res, err := RunProbes(dir, probes)
	if err == nil || len(probes) <= 1 {
		return res, err
	}
	res = map[string][]string{}
	var firstErr error
	for _, p := range probes {
		one, err := runProbesAny(dir, []*ProbeSpec{p})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		res[p.rk()] = one[p.rk()]
	}
	return res, firstErr
}

func get(m map[string][]string, fn string, i int) string {
	if m == nil || m[fn] == nil || i >= len(m[fn]) || m[fn][i] == "" {
		return Absent
	}
	return m[fn][i]
}

// Conflict kinds, most severe first. The first three are breakages; the
// last three need a human decision.
const (
	KindDuplicate    = "duplicate"    // same change made twice, merge applies it twice
	KindLost         = "lost"         // a branch's change vanishes in the merge
	KindUnexpected   = "unexpected"   // neither branch changes it, the merge does
	KindInterference = "interference" // one branch changes it, the other alters that change
	KindStacked      = "stacked"      // both change some inputs the same way; merge compounds them
	KindCombined     = "combined"     // both change it differently; merge is neither, nor their sum
)

var kindOrder = []string{KindDuplicate, KindLost, KindUnexpected, KindInterference, KindStacked, KindCombined}

// SevereKind reports whether a kind is a definite breakage.
func SevereKind(k string) bool { return k == KindDuplicate || k == KindLost || k == KindUnexpected }

func number(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

// additive reports whether the merge equals base plus both branches' deltas,
// i.e. the two changes composed independently (a discount and a shipping
// change, say). Such compositions are expected, not conflicts.
func additive(w Witness) bool {
	b, ok1 := number(w.Base)
	l, ok2 := number(w.Left)
	r, ok3 := number(w.Right)
	m, ok4 := number(w.Merge)
	if !(ok1 && ok2 && ok3 && ok4) {
		return false
	}
	return math.Abs((m-b)-((l-b)+(r-b))) < 1e-9*math.Max(1, math.Abs(b))
}

// judge applies the three-way behavioural merge rule (after Horwitz, Prins &
// Reps 1989): for each input the merge must keep whatever one branch changed
// relative to base, and keep base where neither changed. Where both branches
// change the same input it separates duplicated work (the same change on
// every input either touches) from compositions that need a human decision,
// and ignores compositions that are plainly independent (one result wins, or
// the effects simply add up).
func judge(p *ProbeSpec, res, again map[string]map[string][]string) *BehaviorConflict {
	found := map[string][]Witness{}
	total := 0
	sameEverywhere, anyBoth := true, false
	var bothSame []Witness
	for i := range p.Calls {
		k := p.rk()
		b, l, rr, m := get(res["base"], k, i), get(res["left"], k, i), get(res["right"], k, i), get(res["merge"], k, i)
		if m == Absent {
			continue
		}
		if b != get(again["base"], k, i) || m != get(again["merge"], k, i) {
			continue // non-deterministic output: ignore this input
		}
		total++
		w := Witness{Input: p.Inputs[i], Base: b, Left: l, Right: rr, Merge: m}
		lc, rc := l != b, rr != b
		if (lc || rc) && l != rr {
			sameEverywhere = false
		}
		switch {
		case !lc && !rc:
			if m != b {
				w.Want = b
				found[KindUnexpected] = append(found[KindUnexpected], w)
			}
		case lc != rc:
			want := l
			if rc {
				want = rr
			}
			if m != want {
				w.Want = want
				if m == b {
					found[KindLost] = append(found[KindLost], w)
				} else {
					found[KindInterference] = append(found[KindInterference], w)
				}
			}
		case l == rr:
			anyBoth = true
			if m != l {
				w.Want = l
				bothSame = append(bothSame, w)
			}
		default:
			if m != l && m != rr && !additive(w) {
				found[KindCombined] = append(found[KindCombined], w)
			}
		}
	}
	if len(bothSame) > 0 {
		if sameEverywhere && anyBoth {
			found[KindDuplicate] = bothSame
		} else {
			for i := range bothSame {
				bothSame[i].Want = ""
			}
			found[KindStacked] = bothSame
		}
	}
	for _, k := range kindOrder {
		ws := found[k]
		if len(ws) == 0 {
			continue
		}
		n := len(ws)
		sort.SliceStable(ws, func(i, j int) bool { return inputScore(ws[i].Input) < inputScore(ws[j].Input) })
		if len(ws) > 3 {
			ws = ws[:3]
		}
		return &BehaviorConflict{Function: p.Key, Kind: k, Failing: n, Total: total, Witnesses: ws, Explain: explainKind(k, ws[0])}
	}
	return nil
}

var numRe = regexp.MustCompile(`-?\d+(\.\d+)?`)

// inputScore prefers witnesses a human can check in their head: small
// numbers, short arguments, no empty strings.
func inputScore(in string) float64 {
	score := float64(len(in)) * 0.05
	for _, n := range numRe.FindAllString(in, -1) {
		v, _ := strconv.ParseFloat(n, 64)
		score += math.Log10(math.Abs(v) + 1)
	}
	if strings.Contains(in, `""`) {
		score += 2
	}
	return score
}

func explainKind(k string, w Witness) string {
	switch k {
	case KindDuplicate:
		return "both branches implement the same behaviour change; merged, it is applied twice"
	case KindLost:
		if w.Left != w.Base {
			return "the left branch's change disappears in the merge"
		}
		return "the right branch's change disappears in the merge"
	case KindUnexpected:
		return "neither branch changes this result on its own, but the merge does"
	case KindInterference:
		if w.Left != w.Base {
			return "the right branch changes what the left branch's new code does, in cases the left branch relies on"
		}
		return "the left branch changes what the right branch's new code does, in cases the right branch relies on"
	case KindStacked:
		return "both branches change these cases the same way and the merge compounds the two (e.g. stacked discounts); decide whether that is intended"
	case KindCombined:
		return "both branches change this result differently; the merge gives a value neither branch, nor their simple sum, gives"
	}
	return ""
}

func anySevere(bs []BehaviorConflict) bool {
	for _, b := range bs {
		if SevereKind(b.Kind) {
			return true
		}
	}
	return false
}

func kindRank(k string) int {
	for i, x := range kindOrder {
		if x == k {
			return i
		}
	}
	return len(kindOrder)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedTestKeys(m testResults) []string { return sortedKeys(m) }
