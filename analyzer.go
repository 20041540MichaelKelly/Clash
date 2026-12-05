package clash

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"
)

// Options tune an analysis.
type Options struct {
	Inputs   int  // generated inputs per probed function
	MaxProbe int  // functions probed per pair
	RunTests bool // run the existing test suites
	Workers  int  // pairs analysed in parallel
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
	tests   memo[testResults]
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

// build returns compile/load errors for every language in a checkout.
func (a *Analyzer) build(commit, dir string) map[string]string {
	return a.builds.get(commit, func() map[string]string {
		unlock := a.WS.Lock(dir)
		defer unlock()
		out := map[string]string{}
		for _, l := range Languages {
			if l.Detect(dir) {
				for k, v := range l.Build(dir) {
					out[k] = v
				}
			}
		}
		return out
	})
}

func (a *Analyzer) runTests(commit, dir string) testResults {
	return a.tests.get(commit, func() testResults {
		unlock := a.WS.Lock(dir)
		defer unlock()
		out := testResults{}
		for _, l := range Languages {
			if l.Detect(dir) {
				for k, v := range l.Tests(dir) {
					out[k] = v
				}
			}
		}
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
		res, err := languageOf(probes[0].Lang).Run(dir, probes)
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
