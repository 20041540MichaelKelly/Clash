package clash

import (
	"fmt"
	"io"
	"regexp"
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
	case StatusUnchecked:
		return "? unchecked"
	case StatusClean:
		return "✓ clean"
	case StatusIndep:
		return "· indep"
	}
	return string(s)
}

// verdict is the short label used in PR comments.
func (s Status) verdict() string {
	switch {
	case s.Severe():
		return "✖ Breaks"
	case s == StatusDivergent:
		return "⚠ Check"
	case s == StatusText:
		return "⊘ Git conflict"
	case s == StatusUnchecked:
		return "? Unchecked"
	case s == StatusClean:
		return "✓ Safe"
	}
	return "· Independent"
}

var prRef = regexp.MustCompile(`(?:^|/)pr-(\d+)$`)

// short names a branch the way people say it: "#12" for a pull request ref,
// otherwise the branch name without its owner prefix.
func short(b string) string {
	if m := prRef.FindStringSubmatch(b); m != nil {
		return "#" + m[1]
	}
	b = strings.TrimPrefix(strings.TrimPrefix(b, "refs/heads/"), "origin/")
	if i := strings.Index(b, "/"); i >= 0 && i < len(b)-1 {
		return b[i+1:]
	}
	return b
}

// displayName turns "..Total" (root Go package) and "ts:file#fn" keys into
// readable names.
func displayName(key string) string {
	if strings.HasPrefix(key, "ts:") {
		f, n := splitTSKey(key)
		return n + "() in " + f
	}
	if strings.HasPrefix(key, "..") {
		return key[2:] + "()"
	}
	return key + "()"
}

func (r *Run) find(a, b string) *PairReport {
	for _, p := range r.Pairs {
		if (p.Left == a && p.Right == b) || (p.Left == b && p.Right == a) {
			return p
		}
	}
	return nil
}

func (r *Run) sortedPairs() []*PairReport {
	ps := append([]*PairReport(nil), r.Pairs...)
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].Status.Rank() < ps[j].Status.Rank() })
	return ps
}

// counts tallies pairs: breaks, review, git conflicts, safe, unchecked.
func counts(ps []*PairReport) (breaks, review, git, safe, unchecked int) {
	for _, p := range ps {
		switch {
		case p.Status.Severe():
			breaks++
		case p.Status == StatusDivergent:
			review++
		case p.Status == StatusText:
			git++
		case p.Status == StatusUnchecked:
			unchecked++
		default:
			safe++
		}
	}
	return
}

// ---------------------------------------------------------------- text ----

// WriteText prints a terminal report: the grid, then each finding.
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
	fmt.Fprintln(w, "\n✖ merges cleanly but breaks   ⚠ changes interact, confirm   ✓ checked, safe   · never meet   ⊘ ordinary git conflict   ? couldn't check, see notes")

	var gitPairs []string
	for _, p := range r.sortedPairs() {
		switch p.Status {
		case StatusText:
			if len(baseConflicts([]*PairReport{p})) > 0 {
				continue
			}
			gitPairs = append(gitPairs, fmt.Sprintf("  %s × %s: %s", short(p.Left), short(p.Right), p.Findings[0].Where))
			continue
		case StatusClean, StatusIndep:
			continue
		case StatusUnchecked:
			if len(p.Findings) == 0 {
				continue
			}
		}
		fmt.Fprintf(w, "\n%s\n%s × %s\n  “%s” × “%s”\n", strings.Repeat("─", 72), p.Left, p.Right, p.LeftTitle, p.RightTitle)
		writeFindingsText(w, p)
	}
	if len(gitPairs) > 0 {
		fmt.Fprintf(w, "\n%s\nOrdinary git conflicts (fix by hand, then Clash checks what's underneath):\n%s\n", strings.Repeat("─", 72), strings.Join(gitPairs, "\n"))
	}
	if stuck := baseConflicts(r.Pairs); len(stuck) > 0 {
		fmt.Fprintf(w, "\n%s\nCan't merge even alone:\n", strings.Repeat("─", 72))
		for _, s := range stuck {
			fmt.Fprintf(w, "  %s\n", s)
		}
	}
	breaks, review, git, safe, unchecked := counts(r.Pairs)
	summary := fmt.Sprintf("%d break, %d to review, %d git conflicts, %d safe", breaks, review, git, safe)
	if unchecked > 0 {
		summary += fmt.Sprintf(", %d unchecked", unchecked)
	}
	fmt.Fprintf(w, "\n%s.\n", summary)
	for _, reason := range uncheckedReasons(r.Pairs) {
		fmt.Fprintf(w, "  ? couldn't check: %s\n", reason)
	}
	if n := autoResolvedPairs(r.Pairs); n > 0 {
		fmt.Fprintf(w, "%d pairs also clash in lockfiles or package.json; Clash resolved those to check the code. Regenerate the lockfile after merging.\n", n)
	}
}

// uncheckedReasons lists each distinct reason a layer could not run, in order.
func uncheckedReasons(ps []*PairReport) []string {
	var out []string
	for _, p := range ps {
		for _, u := range p.Unchecked {
			if !contains(out, u) {
				out = append(out, u)
			}
		}
	}
	return out
}

// baseConflicts lists, once each, the branches git can't merge into the base
// branch even without another pull request.
func baseConflicts(ps []*PairReport) []string {
	var out []string
	for _, p := range ps {
		for _, f := range p.Findings {
			if f.Kind == kindBaseConflict && !contains(out, f.Title) {
				out = append(out, f.Title)
			}
		}
	}
	return out
}

func autoResolvedPairs(ps []*PairReport) int {
	n := 0
	for _, p := range ps {
		if len(p.AutoResolved) > 0 {
			n++
		}
	}
	return n
}

func mark(s Severity) string {
	switch s {
	case Break:
		return "✖"
	case Review:
		return "⚠"
	}
	return "·"
}

func writeFindingsText(w io.Writer, p *PairReport) {
	for _, f := range p.Findings {
		where := ""
		if f.Where != "" {
			where = f.Where + ": "
		}
		count := ""
		if f.Total > 0 {
			count = fmt.Sprintf(" (%d of %d inputs)", f.Failing, f.Total)
		}
		fmt.Fprintf(w, "  %s %-9s %s%s%s\n", mark(f.Severity), f.Layer, where, f.Title, count)
		for _, l := range strings.Split(strings.TrimSpace(f.Detail), "\n") {
			if l != "" {
				fmt.Fprintf(w, "              %s\n", l)
			}
		}
		for _, x := range f.Witnesses {
			fmt.Fprintf(w, "              (%s)  main=%s  %s=%s  %s=%s  merged=%s", x.Input, x.Base, short(p.Left), x.Left, short(p.Right), x.Right, x.Merge)
			if x.Want != "" {
				fmt.Fprintf(w, "  expected=%s", x.Want)
			}
			fmt.Fprintln(w)
		}
	}
	if len(p.AutoResolved) > 0 {
		fmt.Fprintf(w, "  · note      %s also conflict; resolved automatically for checking\n", strings.Join(p.AutoResolved, ", "))
	}
	for _, n := range p.Notes {
		fmt.Fprintf(w, "  · note      %s\n", n)
	}
}

// ------------------------------------------------------------ markdown ----

func mdCell(s string) string {
	if s == Absent {
		return "_(not there)_"
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", "\\|"), "\n", " ")
}

// WriteMarkdown renders a PR comment or job summary. With focus set it is
// one pull request's view of every other open one.
func (r *Run) WriteMarkdown(w io.Writer, focus string) {
	var pairs []*PairReport
	for _, p := range r.sortedPairs() {
		if focus == "" || p.Left == focus || p.Right == focus {
			pairs = append(pairs, p)
		}
	}
	other := func(p *PairReport) string {
		switch {
		case focus == "":
			return short(p.Left) + " × " + short(p.Right)
		case p.Left == focus:
			return short(p.Right)
		}
		return short(p.Left)
	}
	// GitHub links "#12" to the pull request, but not inside code formatting.
	cell := func(p *PairReport) string {
		if o := other(p); strings.HasPrefix(o, "#") {
			return o
		}
		return "`" + other(p) + "`"
	}
	// Pairs with the base branch itself are not about another pull request,
	// so the headline counts them apart.
	var others, withBase []*PairReport
	for _, p := range pairs {
		if p.WithBase {
			withBase = append(withBase, p)
		} else {
			others = append(others, p)
		}
	}
	breaks, review, git, safe, unchecked := counts(others)
	baseBreaks, baseReview, _, _, baseUnchecked := counts(withBase)
	subject := "These branches"
	if focus != "" {
		subject = "This PR"
	}
	baseName := "the base branch"
	if len(withBase) > 0 {
		baseName = "`" + other(withBase[0]) + "`"
	}

	fmt.Fprintln(w, "<!-- clash -->") // lets the GitHub Action find and update its comment
	fmt.Fprintln(w, "### 🔀 Clash")
	fmt.Fprintln(w)
	if baseBreaks > 0 {
		if focus != "" {
			fmt.Fprintf(w, "**This PR breaks with the latest %s**, which changed after this branch started. Update the branch to see it in your own CI.\n\n", baseName)
		} else {
			fmt.Fprintf(w, "**%s with the latest base branch**, which changed after they started.\n\n", plural(baseBreaks, "branch breaks", "branches break"))
		}
	}
	switch {
	case breaks > 0:
		fmt.Fprintf(w, "**%s breaks when merged with %s.** Each branch passes on its own; the problem only appears in the combination.\n", subject, plural(breaks, "other open PR", "other open PRs"))
	case review > 0:
		fmt.Fprintf(w, "**Nothing breaks, but %s.**\n", plural(review, "merge needs a second look", "merges need a second look"))
	case baseBreaks > 0:
	case baseReview > 0:
		fmt.Fprintf(w, "**Nothing breaks, but the merge with the latest %s needs a second look.**\n", baseName)
	case unchecked+baseUnchecked > 0:
		unchecked := unchecked + baseUnchecked
		fmt.Fprintf(w, "**No conflicts found, but %s couldn't be fully checked.**\n", plural(unchecked, "merge", "merges"))
	default:
		fmt.Fprintf(w, "**No conflicts with %s.** ✅\n", plural(len(others), "other open PR", "other open PRs"))
	}
	fmt.Fprintln(w)

	var rows []*PairReport
	for _, p := range pairs {
		if p.Status.Severe() || p.Status == StatusDivergent {
			rows = append(rows, p)
		}
	}
	if len(rows) > 0 {
		fmt.Fprintln(w, "| With | Result | What happens |\n|---|---|---|")
		for _, p := range rows {
			fmt.Fprintf(w, "| %s | %s | %s |\n", cell(p), p.Status.verdict(), mdCell(p.Headline()))
		}
		for _, p := range rows {
			fmt.Fprintf(w, "\n<details><summary><b>%s</b>: %s</summary>\n\n", other(p), mdCell(p.Headline()))
			writeFindingsMarkdown(w, p)
			fmt.Fprintln(w, "\n</details>")
		}
		fmt.Fprintln(w)
	}

	if reasons := uncheckedReasons(pairs); len(reasons) > 0 {
		fmt.Fprintln(w, "⚠️ **Clash couldn't check:**")
		for _, reason := range reasons {
			fmt.Fprintf(w, "- %s\n", reason)
		}
		fmt.Fprintln(w)
	}

	var foot []string
	if safe > 0 {
		foot = append(foot, fmt.Sprintf("%s merge safely", plural(safe, "PR", "PRs")))
	}
	if unchecked > 0 {
		foot = append(foot, fmt.Sprintf("%s not fully checked", plural(unchecked, "PR", "PRs")))
	}
	if git > 0 {
		var names []string
		for _, p := range pairs {
			if p.Status == StatusText && !p.WithBase && len(baseConflicts([]*PairReport{p})) == 0 {
				names = append(names, cell(p))
			}
		}
		if len(names) > 0 {
			foot = append(foot, "git conflicts with "+strings.Join(names, ", ")+" (fix those first; Clash checks underneath on the next push)")
		}
		foot = append(foot, baseConflicts(pairs)...)
	}
	if n := autoResolvedPairs(pairs); n > 0 {
		foot = append(foot, fmt.Sprintf("lockfile conflicts resolved automatically in %s", plural(n, "pair", "pairs")))
	}
	if len(foot) > 0 {
		fmt.Fprintf(w, "<sub>%s. [What is Clash?](https://github.com/20041540MichaelKelly/Clash)</sub>\n", strings.Join(foot, "; "))
	} else {
		fmt.Fprintln(w, "<sub>[What is Clash?](https://github.com/20041540MichaelKelly/Clash)</sub>")
	}
}

func writeFindingsMarkdown(w io.Writer, p *PairReport) {
	for _, f := range p.Findings {
		label := map[Severity]string{Break: "Breaks", Review: "Check", Info: "Note"}[f.Severity]
		where := ""
		if f.Where != "" {
			where = "`" + f.Where + "` "
		}
		fmt.Fprintf(w, "**%s (%s)** %s%s\n", label, f.Layer, where, f.Title)
		if f.Total > 0 {
			fmt.Fprintf(w, "<br><sub>%d of %d generated inputs</sub>\n", f.Failing, f.Total)
		}
		if d := strings.TrimSpace(f.Detail); d != "" {
			fmt.Fprintf(w, "\n```\n%s\n```\n", d)
		}
		if len(f.Witnesses) > 0 {
			fmt.Fprintf(w, "\n| Input | main | `%s` | `%s` | **merged** | expected |\n|---|---|---|---|---|---|\n", short(p.Left), short(p.Right))
			for _, x := range f.Witnesses {
				want := x.Want
				if want == "" {
					want = "your call"
				}
				fmt.Fprintf(w, "| `%s` | %s | %s | %s | **%s** | %s |\n", mdCell(x.Input), mdCell(x.Base), mdCell(x.Left), mdCell(x.Right), mdCell(x.Merge), mdCell(want))
			}
		}
		fmt.Fprintln(w)
	}
	if len(p.AutoResolved) > 0 {
		fmt.Fprintf(w, "<sub>%s also conflict; Clash resolved them to check the code. Regenerate after merging.</sub>\n", strings.Join(p.AutoResolved, ", "))
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
