package clash

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// Run is the result for a set of branches.
type Run struct {
	Branches []string      `json:"branches"`
	Pairs    []*PairReport `json:"pairs"`
}

func (s Status) Icon() string {
	switch s {
	case StatusText:
		return "⊘ git"
	case StatusBuild:
		return "✖ build"
	case StatusSchema:
		return "✖ database"
	case StatusTest:
		return "✖ tests"
	case StatusBehavior:
		return "✖ behaviour"
	case StatusDivergent:
		return "⚠ review"
	case StatusClean:
		return "✓ clean"
	case StatusIndep:
		return "· indep"
	}
	return string(s)
}

// Severe reports a breakage Clash found that a normal git merge would not
// show. Plain git conflicts are reported but are not Clash findings: GitHub
// already flags them, and they are resolved by hand anyway.
func (s Status) Severe() bool { return s != StatusText && s.Rank() <= StatusBehavior.Rank() }

// displayName turns "..Total" (root package) into "Total".
func displayName(key string) string {
	if strings.HasPrefix(key, "ts:") {
		f, n := splitTSKey(key)
		return f + " › " + n
	}
	if strings.HasPrefix(key, "..") {
		return key[2:]
	}
	return key
}

func short(b string) string {
	if i := strings.Index(b, "/"); i >= 0 && i < len(b)-1 {
		return b[i+1:]
	}
	return b
}

func (r *Run) find(a, b string) *PairReport {
	for _, p := range r.Pairs {
		if (p.Left == a && p.Right == b) || (p.Left == b && p.Right == a) {
			return p
		}
	}
	return nil
}

// sortedPairs lists the worst pairs first.
func (r *Run) sortedPairs() []*PairReport {
	ps := append([]*PairReport(nil), r.Pairs...)
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].Status.Rank() < ps[j].Status.Rank() })
	return ps
}

// WriteText prints a terminal report: a matrix, then details.
func (r *Run) WriteText(w io.Writer) {
	fmt.Fprintf(w, "clash: %d branches, %d pairs merged in memory\n\n", len(r.Branches), len(r.Pairs))
	width := 12
	for i, b := range r.Branches {
		if l := len(fmt.Sprintf("[%d] %s", i+1, short(b))); l > width {
			width = l
		}
	}
	fmt.Fprintf(w, "%-*s", width+2, "")
	for i := range r.Branches {
		fmt.Fprintf(w, "%-12s", fmt.Sprintf("[%d]", i+1))
	}
	fmt.Fprintln(w)
	for i, a := range r.Branches {
		fmt.Fprintf(w, "%-*s", width+2, fmt.Sprintf("[%d] %s", i+1, short(a)))
		for j, b := range r.Branches {
			cell := ""
			if i == j {
				cell = "—"
			} else if p := r.find(a, b); p != nil {
				cell = p.Status.Icon()
			}
			fmt.Fprintf(w, "%-12s", cell)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "\n✖ = merges cleanly but breaks   ⚠ = changes interact, a human should confirm   ✓ = interacting, verified safe")
	fmt.Fprintln(w, "· = never meet   ⊘ = ordinary git conflict (GitHub shows these; Clash checks what's underneath once they're fixed)")

	var gitPairs []string
	for _, p := range r.sortedPairs() {
		if p.Status == StatusText {
			gitPairs = append(gitPairs, fmt.Sprintf("  %s × %s: %s", short(p.Left), short(p.Right), strings.Join(p.TextConflicts, ", ")))
			continue
		}
		if p.Status == StatusClean || p.Status == StatusIndep {
			continue
		}
		fmt.Fprintf(w, "\n%s\n%s  ×  %s   [%s]\n", strings.Repeat("─", 72), p.Left, p.Right, p.Status)
		fmt.Fprintf(w, "  %q  ×  %q\n", p.LeftTitle, p.RightTitle)
		writePairBody(w, p, false)
	}
	if len(gitPairs) > 0 {
		fmt.Fprintf(w, "\n%s\nOrdinary git conflicts (fix by hand; listed for completeness):\n%s\n", strings.Repeat("─", 72), strings.Join(gitPairs, "\n"))
	}
	clean, git, deps, found := 0, 0, 0, 0
	for _, p := range r.Pairs {
		switch {
		case p.Status == StatusClean || p.Status == StatusIndep:
			clean++
		case p.Status == StatusText:
			git++
		default:
			found++
		}
		if len(p.AutoResolved) > 0 {
			deps++
		}
	}
	fmt.Fprintf(w, "\nSummary: %d breakages or review items git would not show, %d ordinary git conflicts, %d pairs safe.\n", found, git, clean)
	if deps > 0 {
		fmt.Fprintf(w, "%d pairs only clashed in lockfiles or package.json; Clash resolved those automatically and checked the code underneath. Regenerate the lockfile after merging.\n", deps)
	}
}

func writePairBody(w io.Writer, p *PairReport, md bool) {
	code := func(s string) string {
		if md {
			return "`" + s + "`"
		}
		return s
	}
	ind := "  "
	if md {
		ind = ""
	}
	if len(p.AutoResolved) > 0 {
		fmt.Fprintf(w, "%snote: %s also conflict; resolved automatically for checking (regenerate after merge)\n", ind, strings.Join(p.AutoResolved, ", "))
	}
	switch p.Status {
	case StatusText:
		fmt.Fprintf(w, "%sgit cannot merge %s, so deeper checks wait until that is fixed\n", ind, strings.Join(p.TextConflicts, ", "))
		return
	case StatusBuild:
		fmt.Fprintf(w, "%sEach branch compiles alone; the merge does not:\n", ind)
		if md {
			fmt.Fprintf(w, "```\n%s\n```\n", p.BuildError)
		} else {
			for _, l := range strings.Split(p.BuildError, "\n") {
				fmt.Fprintf(w, "    %s\n", l)
			}
		}
		return
	}
	for _, f := range p.Schema {
		tag := "BREAKS: " + f.Kind
		if !f.Severe {
			tag = "REVIEW: " + f.Kind
		}
		if f.Kind == "note" {
			tag = "note"
		}
		fmt.Fprintf(w, "%s• [%s] %s\n", ind, tag, strings.ReplaceAll(f.Detail, "\n", "\n"+ind+"  "))
	}
	for _, t := range p.Tests {
		fmt.Fprintf(w, "%s• test %s (from %s branch) passes on its branch, FAILS after merge\n", ind, code(t.Test), t.From)
		if t.Output != "" {
			for _, l := range strings.Split(t.Output, "\n") {
				if md {
					fmt.Fprintf(w, "  > %s\n", l)
				} else {
					fmt.Fprintf(w, "      %s\n", l)
				}
			}
		}
	}
	for _, b := range p.Behavior {
		tag := "BREAKS: " + b.Kind
		if !SevereKind(b.Kind) {
			tag = "REVIEW: " + b.Kind
		}
		fmt.Fprintf(w, "%s• [%s] %s: %s (%d of %d generated inputs)\n", ind, tag, code(displayName(b.Function)), b.Explain, b.Failing, b.Total)
		if md {
			fmt.Fprintf(w, "\n  | input | main | %s | %s | **merged** | expected |\n  |---|---|---|---|---|---|\n", short(p.Left), short(p.Right))
		}
		for _, x := range b.Witnesses {
			want := x.Want
			if want == "" {
				want = "your call"
			}
			if md {
				cell := func(v string) string {
					if v == Absent {
						return "_(not in branch)_"
					}
					return strings.ReplaceAll(v, "|", "\\|")
				}
				fmt.Fprintf(w, "  | `%s` | %s | %s | %s | **%s** | %s |\n", x.Input, cell(x.Base), cell(x.Left), cell(x.Right), cell(x.Merge), cell(want))
			} else {
				fmt.Fprintf(w, "      (%s)  main=%s  left=%s  right=%s  → merged=%s", x.Input, x.Base, x.Left, x.Right, x.Merge)
				if x.Want != "" {
					fmt.Fprintf(w, "  expected=%s", x.Want)
				}
				fmt.Fprintln(w)
			}
		}
		if md {
			fmt.Fprintln(w)
		}
	}
	for _, n := range p.Notes {
		fmt.Fprintf(w, "%snote: %s\n", ind, n)
	}
}

// WriteMarkdown renders a PR comment. If focus is set, only pairs that
// include that branch are listed (one PR's view of the others).
func (r *Run) WriteMarkdown(w io.Writer, focus string) {
	var pairs []*PairReport
	for _, p := range r.sortedPairs() {
		if focus == "" || p.Left == focus || p.Right == focus {
			pairs = append(pairs, p)
		}
	}
	bad, review := 0, 0
	for _, p := range pairs {
		if p.Status.Severe() {
			bad++
		} else if p.Status == StatusDivergent {
			review++
		}
	}
	title := "### 🔀 Clash: cross-PR merge check"
	fmt.Fprintln(w, title)
	if bad+review == 0 {
		fmt.Fprintf(w, "\nNo conflicts across %d branch pairs. ✅\n", len(pairs))
		return
	}
	fmt.Fprintf(w, "\nEach branch is green on its own. Merged in pairs: **%d break**, **%d need a human decision**, %d are safe (%d pairs checked).\n\n",
		bad, review, len(pairs)-bad-review, len(pairs))
	fmt.Fprintln(w, "| with | result |\n|---|---|")
	for _, p := range pairs {
		other := p.Right
		if focus == "" {
			other = p.Left + " × " + p.Right
		} else if p.Right == focus {
			other = p.Left
		}
		fmt.Fprintf(w, "| `%s` | %s |\n", other, p.Status.Icon())
	}
	for _, p := range pairs {
		if p.Status == StatusClean || p.Status == StatusIndep || p.Status == StatusText {
			continue
		}
		fmt.Fprintf(w, "\n<details><summary><b>%s × %s</b>: %s</summary>\n\n", p.Left, p.Right, p.Status)
		writePairBody(w, p, true)
		fmt.Fprintln(w, "\n</details>")
	}
}
