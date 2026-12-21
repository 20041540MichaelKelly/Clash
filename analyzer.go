package clash

import (
	"crypto/sha256"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Options tune an analysis.
type Options struct {
	Inputs   int   // generated inputs per probed function
	MaxProbe int   // functions probed per pair
	RunTests bool  // run the existing test suites
	Workers  int   // pairs analysed in parallel
	Seed     int64 // varies input generation, for repeated trials

	// Base is the branch pull requests merge into. When set, every branch is
	// first brought up to date with it, so a pair is judged on what merging
	// both would really produce. Without it, a pair is judged from the commit
	// the two branches share, and whatever the base gained since one of them
	// started looks like the other's work.
	Base string

	// Ablation switches, used to measure what each design choice is worth.
	// All default to the full method.
	NoLiterals   bool // random inputs only, no literals from the code
	NoCallSites  bool // no harvested, amplified or recombined call arguments
	NoConditions bool // no values combined from the parameters' branch conditions
	NoRenames    bool // treat renamed or moved functions as new
	NoCompFilter bool // report independent compositions (precedence, additive)
	NoPrefilter  bool // probe every function either branch reaches, not both
	NoMethods    bool // probe plain functions only
	MergeGraph   bool // judge interaction on the merge's call graph only, not all four
	NoShapeProj  bool // compare whole structs, including fields a branch added or removed

	// Log, if set, receives one line per expensive step (for -v).
	Log func(format string, args ...interface{})
}

func (a *Analyzer) logf(format string, args ...interface{}) {
	if a.Opt.Log != nil {
		a.Opt.Log(format, args...)
	}
}

func DefaultOptions() Options { return Options{Inputs: 200, MaxProbe: 40, RunTests: true, Workers: 1} }

// memo computes each key once, even when several workers ask at the same
// time.
type memo[V any] struct {
	mu sync.Mutex
	m  map[string]*memoEntry[V]
}

type memoEntry[V any] struct {
	once sync.Once
	v    V
}

func (m *memo[V]) get(key string, f func() V) V {
	m.mu.Lock()
	if m.m == nil {
		m.m = map[string]*memoEntry[V]{}
	}
	e := m.m[key]
	if e == nil {
		e = &memoEntry[V]{}
		m.m[key] = e
	}
	m.mu.Unlock()
	e.once.Do(func() { e.v = f() })
	return e.v
}

type probeRun struct {
	res map[string][]string
	err error
}

type testRun struct {
	res      testResults
	problems []string // why a suite could not run
}

type updated struct {
	MergeResult
	err error
}

type parsed struct {
	code *Code
	dir  string
	err  error
}

// Analyzer runs checks and caches per-commit work (parsing, builds, test
// runs, probe runs, migration replays) across pairs, so a branch that
// appears in ten pairs is built and tested once.
type Analyzer struct {
	WS  *Workspace
	Opt Options

	code    memo[parsed]
	builds  memo[map[string]string]
	tests   memo[testRun]
	updates memo[updated]
	probes  memo[probeRun]
	schemas memo[SchemaState]
}

func NewAnalyzer(ws *Workspace, opt Options) *Analyzer {
	if opt.Workers < 1 {
		opt.Workers = 1
	}
	return &Analyzer{WS: ws, Opt: opt}
}

func (a *Analyzer) parse(commit string) (*Code, string, error) {
	p := a.code.get(commit, func() parsed {
		dir, err := a.WS.Dir(commit)
		if err != nil {
			return parsed{err: err}
		}
		c, err := ParseRepo(dir)
		return parsed{c, dir, err}
	})
	return p.code, p.dir, p.err
}

// update brings a commit up to date with the base branch, once per commit.
func (a *Analyzer) update(commit, tip string) (MergeResult, error) {
	u := a.updates.get(commit, func() updated {
		m, err := a.WS.Git.Update(commit, tip)
		return updated{m, err}
	})
	return u.MergeResult, u.err
}

// build returns compile/load errors for every language in a checkout.
func (a *Analyzer) build(commit, dir string) map[string]string {
	return a.builds.get(commit, func() map[string]string {
		unlock := a.WS.Lock(dir)
		defer unlock()
		start := time.Now()
		out := map[string]string{}
		for _, l := range Languages {
			if l.Detect(dir) {
				for k, v := range l.Build(dir) {
					out[k] = v
				}
			}
		}
		a.logf("build %s: %d failing units in %s", filepath.Base(dir), len(out), time.Since(start).Round(time.Millisecond))
		return out
	})
}

// runTests runs every test suite in a checkout. As with probes, the label
// separates a first run from a re-run, which must really execute again.
func (a *Analyzer) runTests(label, commit, dir string) testRun {
	return a.tests.get(label+"\x00"+commit, func() testRun {
		unlock := a.WS.Lock(dir)
		defer unlock()
		start := time.Now()
		out := testRun{res: testResults{}}
		for _, l := range Languages {
			if l.Detect(dir) {
				res, problems := l.Tests(dir)
				for k, v := range res {
					out.res[k] = v
				}
				out.problems = append(out.problems, problems...)
			}
		}
		a.logf("tests %s %s: %d tests in %s", label, filepath.Base(dir), len(out.res), time.Since(start).Round(time.Millisecond))
		return out
	})
}

// runProbes runs one group of probes in a checkout. The label separates
// first runs from determinism re-runs, which must really execute again.
func (a *Analyzer) runProbes(label, dir string, probes []*ProbeSpec) (map[string][]string, error) {
	if len(probes) == 0 {
		return map[string][]string{}, nil
	}
	var sum [32]byte
	if probes[0].Lang == "ts" {
		var parts []string
		for _, p := range probes {
			parts = append(parts, p.Key, p.File, p.Export, strings.Join(p.Calls, "\x00"))
		}
		b, _ := json.Marshal(parts)
		sum = sha256.Sum256(b)
	} else {
		sum = sha256.Sum256(probeFile(probes[0].PkgName, probes))
	}
	r := a.probes.get(label+"\x00"+dir+"\x00"+string(sum[:]), func() probeRun {
		unlock := a.WS.Lock(dir)
		defer unlock()
		start := time.Now()
		res, err := languageOf(probes[0].Lang).Run(dir, probes)
		a.logf("probes %s %s: %d functions in %s (err=%v)", label, filepath.Base(dir), len(probes), time.Since(start).Round(time.Millisecond), err != nil)
		return probeRun{res, err}
	})
	return r.res, r.err
}

// RunPairs analyses pairs with a pool of workers, keeping their order.
func (a *Analyzer) RunPairs(pairs [][2]string, progress func(left, right string)) ([]*PairReport, error) {
	out := make([]*PairReport, len(pairs))
	errs := make([]error, len(pairs))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < a.Opt.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if progress != nil {
					progress(pairs[i][0], pairs[i][1])
				}
				out[i], errs[i] = a.AnalyzePair(pairs[i][0], pairs[i][1])
			}
		}()
	}
	for i := range pairs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
