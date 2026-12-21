package clash

import (
	"fmt"
	"sort"
	"strings"
)

// Severity says what a finding asks of the reader.
type Severity int

const (
	Info   Severity = iota // worth knowing; never fails a check
	Review                 // the changes interact; a person should confirm
	Break                  // the merge is broken and neither branch is
)

func (s Severity) String() string { return [...]string{"info", "review", "break"}[s] }

func (s Severity) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// Layer is where in the pipeline a finding came from.
type Layer string

const (
	LayerGit       Layer = "git"
	LayerBuild     Layer = "build"
	LayerDatabase  Layer = "database"
	LayerTests     Layer = "tests"
	LayerBehaviour Layer = "behaviour"
)

// Finding is one thing Clash learned about merging a pair of branches.
// Every check reports the same shape, so reports never need to know which
// check produced what.
type Finding struct {
	Layer     Layer     `json:"layer"`
	Severity  Severity  `json:"severity"`
	Kind      string    `json:"kind"`            // e.g. "duplicate", "migration-fails"
	Title     string    `json:"title"`           // one line, plain language
	Where     string    `json:"where,omitempty"` // function, test, file or migration
	Detail    string    `json:"detail,omitempty"`
	Witnesses []Witness `json:"witnesses,omitempty"`
	Failing   int       `json:"failingInputs,omitempty"`
	Total     int       `json:"totalInputs,omitempty"`
}

// kindBaseConflict marks a branch git can't merge into the base branch, with
// or without the other branch of the pair.
const kindBaseConflict = "base-conflict"

// Witness is one input on which the merge misbehaves.
type Witness struct {
	Input string `json:"input"`
	Base  string `json:"base"`
	Left  string `json:"left"`
	Right string `json:"right"`
	Merge string `json:"merge"`
	Want  string `json:"want,omitempty"`
}

// Status summarises a pair for the grid, worst first.
type Status string

const (
	StatusText      Status = "git-conflict"       // git cannot merge the files (GitHub shows these too)
	StatusBuild     Status = "build-conflict"     // merge does not compile or load, each side does
	StatusSchema    Status = "migration-conflict" // database migrations or Prisma schema break
	StatusTest      Status = "test-conflict"      // a test passes on each side, fails on the merge
	StatusBehavior  Status = "behavior-conflict"  // probes show the merge breaks one side's change
	StatusDivergent Status = "needs-review"       // interacting changes a person should confirm
	StatusUnchecked Status = "unchecked"          // a layer could not run, so nothing is claimed
	StatusClean     Status = "clean"              // interacting code, no conflict found
	StatusIndep     Status = "independent"        // changes never meet
)

var statusOrder = []Status{StatusText, StatusBuild, StatusSchema, StatusTest, StatusBehavior, StatusDivergent, StatusUnchecked, StatusClean, StatusIndep}

func (s Status) Rank() int {
	for i, x := range statusOrder {
		if s == x {
			return i
		}
	}
	return len(statusOrder)
}

// Severe reports a breakage that a normal git merge would not show. Plain
// git conflicts are reported but are not Clash findings: GitHub already
// flags them.
func (s Status) Severe() bool { return s != StatusText && s.Rank() <= StatusBehavior.Rank() }

// PairReport is everything found for one pair of branches.
type PairReport struct {
	Left         string    `json:"left"`
	Right        string    `json:"right"`
	LeftTitle    string    `json:"leftTitle"`
	RightTitle   string    `json:"rightTitle"`
	WithBase     bool      `json:"withBase,omitempty"` // one side is the base branch itself
	Status       Status    `json:"status"`
	Findings     []Finding `json:"findings,omitempty"`
	AutoResolved []string  `json:"autoResolved,omitempty"` // dependency files resolved to keep checking
	Interacting  []string  `json:"interactingSymbols,omitempty"`
	Probed       int       `json:"probedFunctions"`
	Skipped      []string  `json:"skippedFunctions,omitempty"`
	Notes        []string  `json:"notes,omitempty"`
	Unchecked    []string  `json:"unchecked,omitempty"` // layers that could not run, with the reason
	Stats        Stats     `json:"stats"`
}

// Stats measures how much work the analysis did for a pair.
type Stats struct {
	ChangedLeft  int `json:"changedLeft"`  // functions the left branch changed
	ChangedRight int `json:"changedRight"` // functions the right branch changed
	Reachable    int `json:"reachable"`    // functions either branch's changes reach
	Interacting  int `json:"interacting"`  // functions both branches' changes reach
	Inputs       int `json:"inputs"`       // inputs generated across probed functions
	Seeded       int `json:"seeded"`       // of which came from call sites
	Conditions   int `json:"conditions"`   // and from branch conditions
}

func (r *PairReport) add(fs ...Finding) { r.Findings = append(r.Findings, fs...) }

func (r *PairReport) markUnchecked(reason string) {
	if !contains(r.Unchecked, reason) {
		r.Unchecked = append(r.Unchecked, reason)
	}
}

// Of returns the findings from one layer.
func (r *PairReport) Of(l Layer) []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.Layer == l {
			out = append(out, f)
		}
	}
	return out
}

// Worst is the most severe finding, or nil.
func (r *PairReport) Worst() *Finding {
	if len(r.Findings) == 0 {
		return nil
	}
	return &r.Findings[0]
}

var layerOrder = map[Layer]int{LayerGit: 0, LayerBuild: 1, LayerDatabase: 2, LayerTests: 3, LayerBehaviour: 4}

// finish sorts findings worst first and derives the pair's status.
func (r *PairReport) finish() {
	sort.SliceStable(r.Findings, func(i, j int) bool {
		a, b := r.Findings[i], r.Findings[j]
		if a.Layer == LayerGit || b.Layer == LayerGit {
			return a.Layer == LayerGit && b.Layer != LayerGit
		}
		if a.Severity != b.Severity {
			return a.Severity > b.Severity
		}
		if layerOrder[a.Layer] != layerOrder[b.Layer] {
			return layerOrder[a.Layer] < layerOrder[b.Layer]
		}
		return kindRank(a.Kind) < kindRank(b.Kind)
	})
	r.Status = StatusIndep
	if len(r.Interacting) > 0 {
		r.Status = StatusClean
	}
	for _, f := range r.Findings {
		s := StatusIndep
		switch {
		case f.Layer == LayerGit:
			s = StatusText
		case f.Severity == Break && f.Layer == LayerBuild:
			s = StatusBuild
		case f.Severity == Break && f.Layer == LayerDatabase:
			s = StatusSchema
		case f.Severity == Break && f.Layer == LayerTests:
			s = StatusTest
		case f.Severity == Break && f.Layer == LayerBehaviour:
			s = StatusBehavior
		case f.Severity == Review:
			s = StatusDivergent
		}
		if s.Rank() < r.Status.Rank() {
			r.Status = s
		}
	}
	if len(r.Unchecked) > 0 && r.Status.Rank() > StatusUnchecked.Rank() {
		r.Status = StatusUnchecked
	}
}

// Headline is a one-line summary of the worst finding.
func (r *PairReport) Headline() string {
	w := r.Worst()
	if w == nil {
		if r.Status == StatusUnchecked {
			return "couldn't check: " + strings.Join(r.Unchecked, "; ")
		}
		if r.Status == StatusClean {
			return "touch the same code; checked, no conflict"
		}
		return "changes never meet"
	}
	if w.Where != "" && !strings.Contains(w.Title, w.Where) {
		return fmt.Sprintf("%s: %s", w.Where, w.Title)
	}
	return w.Title
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
