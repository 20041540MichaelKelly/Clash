package clash

import (
	"fmt"
	"sort"
	"strings"
)

// version is one of the four programs a pair is judged on.
type version struct {
	name   string // base | left | right | merge
	commit string
	dir    string
	code   *Code
}

// pair carries everything the checks share for one pair of branches.
type pair struct {
	a      *Analyzer
	report *PairReport
	base   version
	left   version
	right  version
	merge  version
}

func (p *pair) all() []*version { return []*version{&p.base, &p.left, &p.right, &p.merge} }

// check is one stage of the pipeline. A stage returns stop=true when later
// stages cannot run (for example, merged code that does not build cannot be
// probed).
type check struct {
	name string
	run  func(*pair) (stop bool)
}

// pipeline is the whole analysis after the merge, cheapest and most
// decisive first. It is the speculative analysis of Crystal (Brun et al.,
// FSE 2011): merge, build and test before anyone merges, extended with
// database replay and behavioural probing.
var pipeline = []check{
	{"build", (*pair).checkBuild},
	{"database", (*pair).checkDatabase},
	{"tests", (*pair).checkTests},
	{"behaviour", (*pair).checkBehaviour},
}

// AnalyzePair merges two branches in memory and runs every check.
func (a *Analyzer) AnalyzePair(left, right string) (*PairReport, error) {
	g := a.WS.Git
	r := &PairReport{Left: left, Right: right, LeftTitle: g.Subject(left), RightTitle: g.Subject(right)}
	defer r.finish()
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
		r.add(Finding{Layer: LayerGit, Severity: Info, Kind: "git-conflict", Where: strings.Join(m.Conflicts, ", "),
			Title: "git can't merge " + strings.Join(m.Conflicts, ", ") + "; deeper checks run once that's fixed"})
		return r, nil
	}
	p := &pair{a: a, report: r,
		base: version{name: "base", commit: bc}, left: version{name: "left", commit: lc},
		right: version{name: "right", commit: rc}, merge: version{name: "merge", commit: m.Commit}}
	for _, v := range p.all() {
		if v.code, v.dir, err = a.parse(v.commit); err != nil {
			return nil, err
		}
	}
	for _, c := range pipeline {
		if c.run(p) {
			break
		}
	}
	return r, nil
}

// ---- build ----

// checkBuild reports compile and load errors that exist only in the merge:
// for each failing unit, every branch that has it must build it cleanly.
func (p *pair) checkBuild() bool {
	a := p.a
	mb, lb, rb := a.build(p.merge.commit, p.merge.dir), a.build(p.left.commit, p.left.dir), a.build(p.right.commit, p.right.dir)
	found := false
	for _, f := range sortedKeys(mb) {
		inL, inR := fileExists(p.left.dir, f), fileExists(p.right.dir, f)
		if (inL && lb[f] != "") || (inR && rb[f] != "") || (!inL && !inR) {
			if f == "go.mod" {
				p.report.Notes = append(p.report.Notes, "the Go code does not build on a branch by itself; Go checks skipped")
			}
			continue
		}
		where, title := f, "doesn't load after merging"
		if f == "go.mod" {
			where, title = "Go packages", "don't compile after merging"
		}
		p.report.add(Finding{Layer: LayerBuild, Severity: Break, Kind: "build", Where: where, Title: title, Detail: mb[f]})
		found = true
	}
	return found
}

// ---- tests ----

// checkTests reports tests that pass on every branch that has them and fail
// on the merge: the definition of a test conflict in the literature
// (Da Silva et al.).
func (p *pair) checkTests() bool {
	if !p.a.Opt.RunTests {
		return false
	}
	a := p.a
	lt, rt, mt := a.runTests(p.left.commit, p.left.dir), a.runTests(p.right.commit, p.right.dir), a.runTests(p.merge.commit, p.merge.dir)
	for _, k := range sortedKeys(mt) {
		if mt[k].pass {
			continue
		}
		lo, inL := lt[k]
		ro, inR := rt[k]
		if (!inL && !inR) || (inL && !lo.pass) || (inR && !ro.pass) {
			continue
		}
		from := "both branches"
		switch {
		case inL && !inR:
			from = short(p.report.Left)
		case inR && !inL:
			from = short(p.report.Right)
		}
		parts := strings.SplitN(k, " ", 2)
		p.report.add(Finding{Layer: LayerTests, Severity: Break, Kind: "test",
			Where:  fmt.Sprintf("“%s”", parts[1]),
			Title:  fmt.Sprintf("passes on %s, fails after merging", from),
			Detail: strings.TrimSpace(strings.TrimPrefix(parts[0], "node:") + "\n" + mt[k].output)})
	}
	return false
}

// ---- database ----

func (p *pair) checkDatabase() bool {
	p.report.add(p.a.analyzeSchema(p)...)
	return false
}

// ---- behaviour ----

// checkBehaviour probes every function both branches can affect, on all four
// versions, and judges the results. Like the conflict predictors of Accioly
// et al. (MSR 2018), only code where the two changes meet (the same
// function, or functions that depend on both) is worth the cost.
func (p *pair) checkBehaviour() bool {
	a, r := p.a, p.report
	chL, chR := Changed(p.base.code, p.left.code), Changed(p.base.code, p.right.code)
	renames := Renames(p.base.code, p.left.code)
	for k, v := range Renames(p.base.code, p.right.code) {
		renames[k] = v
	}
	reachL, reachR := p.merge.code.Reaches(chL), p.merge.code.Reaches(chR)
	var cands []string
	for k, s := range p.merge.code.Symbols {
		if reachL[k] && reachR[k] && (s.Kind == "func" || s.Kind == "method") && (s.Lang != "ts" || s.ExportAs != "") {
			cands = append(cands, k)
		}
	}
	// Most specific first: functions a branch changed, then the rest.
	sort.Slice(cands, func(i, j int) bool {
		ci, cj := chL[cands[i]] || chR[cands[i]], chL[cands[j]] || chR[cands[j]]
		if ci != cj {
			return ci
		}
		return cands[i] < cands[j]
	})
	r.Interacting = cands

	groups := map[string][]*ProbeSpec{}
	litDirs := []string{p.base.dir, p.left.dir, p.right.dir}
	for _, k := range cands {
		if r.Probed >= a.Opt.MaxProbe {
			r.Notes = append(r.Notes, fmt.Sprintf("probe limit reached (%d functions)", a.Opt.MaxProbe))
			break
		}
		lang := languageOf(p.merge.code.Symbols[k].Lang)
		if lang == nil {
			lang = goLang{}
		}
		probe := lang.Probe(p.merge.code, k, litDirs, a.Opt.Inputs)
		if probe == nil {
			r.Skipped = append(r.Skipped, k)
			continue
		}
		groups[probe.group()] = append(groups[probe.group()], probe)
		r.Probed++
	}

	// Findings name the branches instead of saying "left" and "right".
	names := strings.NewReplacer(
		"the left branch's", short(r.Left)+"'s", "the left branch", short(r.Left),
		"the right branch's", short(r.Right)+"'s", "the right branch", short(r.Right))
	for _, g := range sortedKeys(groups) {
		probes := groups[g]
		run := func(label string, v *version) map[string][]string {
			ok, back := probesFor(probes, v.code, p.merge.code, renames)
			res, err := a.runProbes(label, v.dir, ok)
			if err != nil && label == "first" {
				r.Notes = append(r.Notes, fmt.Sprintf("%s: %v", v.name, err))
			}
			return remapResults(res, back)
		}
		base, left, right, merge := run("first", &p.base), run("first", &p.left), run("first", &p.right), run("first", &p.merge)
		baseAgain, mergeAgain := run("again", &p.base), run("again", &p.merge)
		for _, probe := range probes {
			k := probe.rk()
			o := Outputs{Base: base[k], Left: left[k], Right: right[k], Merge: merge[k], BaseAgain: baseAgain[k], MergeAgain: mergeAgain[k]}
			if f := Judge(displayName(probe.Key), probe.Inputs, o); f != nil {
				f.Title = names.Replace(f.Title)
				r.add(*f)
			}
		}
	}
	return false
}

// probesFor picks the probes that compile against a version. A function a
// branch renamed or moved (a refactoring, which RefFilter shows must not
// count as interference) is called by its old name and place in versions
// that predate the change.
func probesFor(probes []*ProbeSpec, c, merged *Code, renames map[string]string) ([]*ProbeSpec, map[string]string) {
	var ok []*ProbeSpec
	back := map[string]string{} // result key in this version → probe result key
	for _, p := range probes {
		if p.compat(c, merged) {
			ok = append(ok, p)
			continue
		}
		oldKey, renamed := renames[p.Key]
		old := c.Symbols[oldKey]
		if !renamed || old == nil {
			continue
		}
		alt := *p
		alt.Key, alt.Name = oldKey, old.Name
		if p.Lang == "ts" {
			alt.Export, alt.File = old.ExportAs, old.File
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
	if res == nil {
		res = map[string][]string{}
	}
	for from, to := range back {
		if v, ok := res[from]; ok {
			res[to] = v
		}
	}
	return res
}
