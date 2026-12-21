package clash

import (
	"fmt"
	"path"
	"strings"
	"time"
)

// Replay: what would Clash have said about the merges a project already made?
//
// A two-parent merge commit records a real pair of branches that were
// developed in parallel and then combined. Replaying the pair through Clash
// (the same procedure Accioly et al., MSR 2018, and the MergeDataset
// studies use to mine merge scenarios) measures cost and noise on real
// history: how long a pair takes, how many functions the call-graph filter
// leaves, and which findings a reviewer would have seen.

// Scenario is one historical merge: two parents and their merge base.
type Scenario struct {
	Merge      string `json:"merge"`
	Left       string `json:"left"`
	Right      string `json:"right"`
	Base       string `json:"base"`
	Subject    string `json:"subject"`
	FilesLeft  int    `json:"filesLeft"`  // non-test source files the left side changed
	FilesRight int    `json:"filesRight"` // and the right side
}

// ReplayResult is Clash's report for one scenario.
type ReplayResult struct {
	Scenario
	Report  *PairReport `json:"report,omitempty"`
	Seconds float64     `json:"seconds"`
	Error   string      `json:"error,omitempty"`
}

// sourceFile reports whether a path is non-test source code Clash analyses.
func sourceFile(p string) bool {
	base := path.Base(p)
	switch {
	case strings.HasSuffix(p, ".go"):
		return !strings.HasSuffix(p, "_test.go") && !strings.Contains(p, "testdata/") && !strings.HasPrefix(p, "vendor/")
	case tsSourceFileRe.MatchString(base):
		return !strings.Contains(base, ".test.") && !strings.Contains(base, ".spec.") && !strings.HasSuffix(base, ".d.ts") &&
			!strings.Contains(p, "node_modules/")
	case strings.HasSuffix(p, ".sql") || strings.HasSuffix(p, ".prisma"):
		return true
	}
	return false
}

// MergeScenarios lists the merges reachable from ref, newest first, that
// have exactly two parents, a unique merge base, and source changes on both
// sides (merges where one side touched only docs or tests cannot interfere
// in code).
func (g Git) MergeScenarios(ref string) ([]Scenario, error) {
	out, err := g.run("rev-list", "--merges", "--parents", ref)
	if err != nil {
		return nil, err
	}
	var res []Scenario
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		bases, err := g.run("merge-base", "--all", f[1], f[2])
		if err != nil {
			continue
		}
		bs := strings.Fields(bases)
		if len(bs) != 1 {
			continue
		}
		count := func(side string) int {
			names, err := g.run("diff", "--name-only", bs[0], side)
			if err != nil {
				return 0
			}
			n := 0
			for _, p := range strings.Fields(names) {
				if sourceFile(p) {
					n++
				}
			}
			return n
		}
		s := Scenario{Merge: f[0], Left: f[1], Right: f[2], Base: bs[0], Subject: g.Subject(f[0])}
		if s.FilesLeft, s.FilesRight = count(s.Left), count(s.Right); s.FilesLeft == 0 || s.FilesRight == 0 {
			continue
		}
		res = append(res, s)
	}
	return res, nil
}

// Replay analyses each scenario in a fresh workspace (so disk use stays
// bounded) and returns one result per scenario, in order.
func Replay(g Git, scenarios []Scenario, opt Options, goModule string, progress func(i int, r *ReplayResult)) []*ReplayResult {
	out := make([]*ReplayResult, len(scenarios))
	jobs := make(chan int)
	done := make(chan struct{})
	workers := opt.Workers
	if workers < 1 {
		workers = 1
	}
	one := opt
	one.Workers = 1
	for w := 0; w < workers; w++ {
		go func() {
			for i := range jobs {
				s := scenarios[i]
				r := &ReplayResult{Scenario: s}
				start := time.Now()
				ws, err := NewWorkspace(g)
				if err == nil {
					ws.GoModule = goModule
					r.Report, err = NewAnalyzer(ws, one).AnalyzePair(s.Left, s.Right)
					ws.Close()
				}
				if err != nil {
					r.Error = err.Error()
				}
				r.Seconds = time.Since(start).Seconds()
				out[i] = r
				if progress != nil {
					progress(i, r)
				}
			}
			done <- struct{}{}
		}()
	}
	for i := range scenarios {
		jobs <- i
	}
	close(jobs)
	for w := 0; w < workers; w++ {
		<-done
	}
	return out
}

// ReplaySummary is a one-line count for the command line.
func ReplaySummary(rs []*ReplayResult) string {
	brk, review, git, unchecked, safe, errs := 0, 0, 0, 0, 0, 0
	for _, r := range rs {
		switch {
		case r.Report == nil:
			errs++
		case r.Report.Status.Severe():
			brk++
		case r.Report.Status == StatusDivergent:
			review++
		case r.Report.Status == StatusText:
			git++
		case r.Report.Status == StatusUnchecked:
			unchecked++
		default:
			safe++
		}
	}
	s := fmt.Sprintf("%d merges: %d break, %d to review, %d git conflicts, %d safe, %d errors",
		len(rs), brk, review, git, safe, errs)
	if unchecked > 0 {
		s += fmt.Sprintf(", %d unchecked", unchecked)
	}
	return s
}
