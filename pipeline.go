package clash

import (
	"fmt"
	"go/ast"
	"path"
	"path/filepath"
	"slices"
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

// AnalyzePair merges two branches in memory and runs every check. With
// Options.Base set, both are first brought up to date with the base branch;
// when one of the two is the base branch, the pair shows what merging the
// other one now would do.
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
	if a.Opt.Base != "" {
		tip, err := g.Resolve(a.Opt.Base)
		if err != nil {
			return nil, err
		}
		if r.WithBase = lc == tip || rc == tip; !r.WithBase {
			var ok bool
			if lc, rc, bc, ok, err = a.updatePair(r, lc, rc, bc, tip); err != nil || !ok {
				return r, err
			}
		}
	}
	m, err := g.VirtualMerge(lc, rc)
	if err != nil {
		return nil, err
	}
	for _, f := range m.AutoResolved {
		if !contains(r.AutoResolved, f) {
			r.AutoResolved = append(r.AutoResolved, f)
		}
	}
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

// updatePair brings both branches, and the commit they share, up to date with
// the tip of the base branch. ok is false when a branch conflicts with the
// base by itself, which is reported.
func (a *Analyzer) updatePair(r *PairReport, left, right, base, tip string) (l, rr, b string, ok bool, err error) {
	ok = true
	var out [2]string
	for i, side := range []struct{ name, commit string }{{r.Left, left}, {r.Right, right}} {
		m, err := a.update(side.commit, tip)
		if err != nil {
			return "", "", "", false, err
		}
		if len(m.Conflicts) > 0 {
			ok = false
			files := strings.Join(m.Conflicts, ", ")
			r.add(Finding{Layer: LayerGit, Severity: Info, Kind: kindBaseConflict, Where: files,
				Title: fmt.Sprintf("%s conflicts with %s itself in %s; deeper checks run once it's updated", short(side.name), short(a.Opt.Base), files)})
		}
		for _, f := range m.AutoResolved {
			if !contains(r.AutoResolved, f) {
				r.AutoResolved = append(r.AutoResolved, f)
			}
		}
		out[i] = m.Commit
	}
	if !ok {
		return "", "", "", false, nil
	}
	// Work both branches already share (a stack of pull requests, say) belongs
	// to the starting point, not to either of them.
	if m, err := a.update(base, tip); err == nil && len(m.Conflicts) == 0 {
		return out[0], out[1], m.Commit, true, nil
	}
	b, err = a.WS.Git.MergeBase(out[0], out[1])
	return out[0], out[1], b, err == nil, err
}

// ---- build ----

// checkBuild reports compile and load errors that exist only in the merge:
// for each failing unit, every branch that has it must build it cleanly.
// Type-checked files are judged by their errors instead, since large
// projects rarely type-check cleanly on any branch.
func (p *pair) checkBuild() bool {
	a := p.a
	mb, lb, rb := a.build(p.merge.commit, p.merge.dir), a.build(p.left.commit, p.left.dir), a.build(p.right.commit, p.right.dir)
	skipTS := p.noteWholeCheckFailure(mb, lb, rb)
	var bb map[string]string
	found := false
	var broken []string
	for _, f := range sortedKeys(mb) {
		if wholeCheck(f) || (skipTS && !strings.HasPrefix(f, "go:")) {
			continue
		}
		inL, inR := unitExists(p.left.dir, f), unitExists(p.right.dir, f)
		if file, ok := strings.CutPrefix(f, "tsc:"); ok && (inL || inR) {
			if bb == nil {
				bb = a.build(p.base.commit, p.base.dir)
			}
			if added := newErrors(bb[f], lb[f], rb[f], mb[f]); len(added) > 0 {
				p.report.add(Finding{Layer: LayerBuild, Severity: Break, Kind: "build", Where: file,
					Title: "doesn't type-check after merging", Detail: firstLines(strings.Join(added, "\n"), 8)})
				found = true
			}
			continue
		}
		if (inL && lb[f] != "") || (inR && rb[f] != "") || (!inL && !inR) {
			broken = append(broken, f)
			continue
		}
		where, title := f, "doesn't load after merging"
		if d, ok := strings.CutPrefix(f, "go:"); ok {
			where, title = "Go package "+d, "doesn't compile after merging"
			if d == "." {
				where = "the root Go package"
			}
		}
		p.report.add(Finding{Layer: LayerBuild, Severity: Break, Kind: "build", Where: where, Title: title, Detail: mb[f]})
		found = true
	}
	if len(broken) > 0 {
		p.noteBroken(broken)
	}
	p.noteBuiltPackages()
	return found
}

// noteBuiltPackages marks the build layer unchecked when a branch changes a
// workspace package the others only see through its build output.
func (p *pair) noteBuiltPackages() {
	built := p.a.WS.BuiltPackages()
	if len(built) == 0 {
		return
	}
	l, r, ok := p.changedFiles()
	if !ok || !slices.ContainsFunc(l, buildInput) || !slices.ContainsFunc(r, buildInput) {
		return
	}
	for _, dir := range sortedKeys(built) {
		if slices.ContainsFunc(append(l[:len(l):len(l)], r...), func(f string) bool { return strings.HasPrefix(f, dir+"/") && buildInput(f) }) {
			p.report.markUnchecked(fmt.Sprintf("build: %s is imported through build output that isn't in git, so changes to its source aren't seen by the packages using it", built[dir]))
		}
	}
}

// changedFiles lists what each branch changed since the base.
func (p *pair) changedFiles() (left, right []string, ok bool) {
	g := p.a.WS.Git
	l, errL := g.ChangedFiles(p.base.commit, p.left.commit)
	r, errR := g.ChangedFiles(p.base.commit, p.right.commit)
	return l, r, errL == nil && errR == nil
}

// noteBroken records units that fail on a branch by themselves. A merge-only
// failure needs changes from both branches, so the build layer is unchecked
// only when both change build inputs and one changes a broken unit.
func (p *pair) noteBroken(broken []string) {
	names := func(units []string) string {
		out := make([]string, len(units))
		for i, u := range units {
			out[i] = strings.TrimPrefix(strings.TrimPrefix(u, "go:"), "tsc:")
		}
		return truncateList(out, 5)
	}
	hidden := p.changedBroken(broken)
	if len(hidden) == 0 {
		p.report.Notes = append(p.report.Notes, "already broken on a branch by itself, so not checked: "+names(broken))
		return
	}
	total := max(p.buildUnits(), len(broken))
	p.report.markUnchecked(fmt.Sprintf("build: %d of %d units already fail on a branch by themselves, including ones these branches change (%s)",
		len(broken), total, names(hidden)))
}

// changedBroken returns the broken units either branch changes, or none when
// a branch changes no build input.
func (p *pair) changedBroken(broken []string) []string {
	l, r, ok := p.changedFiles()
	if !ok {
		return broken
	}
	if !slices.ContainsFunc(l, buildInput) || !slices.ContainsFunc(r, buildInput) {
		return nil
	}
	var out []string
	for _, u := range broken {
		if changesUnit(l, u) || changesUnit(r, u) {
			out = append(out, u)
		}
	}
	return out
}

// notBuildInputs are file types the build layer never reads.
var notBuildInputs = map[string]bool{".sql": true, ".prisma": true, ".md": true, ".mdx": true, ".txt": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".svg": true, ".ico": true, ".webp": true}

// buildInput reports whether a changed file can affect the build layer.
func buildInput(f string) bool {
	return !notBuildInputs[strings.ToLower(path.Ext(f))]
}

// changesUnit reports whether changed files include a build unit: a file, or
// any Go file of a "go:<dir>" package.
func changesUnit(changed []string, unit string) bool {
	if d, ok := strings.CutPrefix(unit, "go:"); ok {
		return slices.ContainsFunc(changed, func(f string) bool { return strings.HasSuffix(f, ".go") && path.Dir(f) == d })
	}
	return slices.Contains(changed, strings.TrimPrefix(unit, "tsc:"))
}

const loadCheckUnit = "(load check)"

// wholeCheck reports a unit that stands for a load or type check that failed
// as a whole rather than for one file.
func wholeCheck(unit string) bool {
	return unit == loadCheckUnit || strings.HasPrefix(unit, "tsc:(type check ")
}

// noteWholeCheckFailure marks the build layer unchecked when the load check or
// a type check failed as a whole on a version. It reports whether a branch
// failed, since its TS units then have no baseline to compare against.
func (p *pair) noteWholeCheckFailure(merge, left, right map[string]string) (noBaseline bool) {
	for _, v := range []struct {
		who    string
		build  map[string]string
		branch bool
	}{{"the merge", merge, false}, {p.report.Left, left, true}, {p.report.Right, right, true}} {
		for _, k := range sortedKeys(v.build) {
			if !wholeCheck(k) {
				continue
			}
			what := strings.Trim(strings.TrimPrefix(k, "tsc:"), "()")
			reason, _, _ := strings.Cut(strings.TrimSpace(v.build[k]), "\n")
			p.report.markUnchecked(fmt.Sprintf("build: the %s failed on %s (%s)", what, v.who, reason))
			noBaseline = noBaseline || v.branch
		}
	}
	return noBaseline
}

// buildUnits counts what the build layer checks: TS/JS files and Go packages.
func (p *pair) buildUnits() int {
	n := 0
	if HasNode(p.merge.dir) {
		for _, f := range TSFiles(p.merge.dir) {
			if !strings.HasSuffix(f, ".tsx") && !strings.HasSuffix(f, ".jsx") {
				n++
			}
		}
	}
	pkgs := map[string]bool{}
	for _, s := range p.merge.code.Symbols {
		if s.Lang != "ts" {
			pkgs[s.Pkg] = true
		}
	}
	return n + len(pkgs)
}

// truncateList joins up to max names and says how many were left out.
func truncateList(xs []string, max int) string {
	if len(xs) <= max {
		return strings.Join(xs, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(xs[:max], ", "), len(xs)-max)
}

// unitExists reports whether a build unit (a file, "tsc:<file>", or
// "go:<dir>" for a Go package) exists in a checkout.
func unitExists(dir, unit string) bool {
	unit = strings.TrimPrefix(unit, "tsc:")
	if d, ok := strings.CutPrefix(unit, "go:"); ok {
		m, _ := filepath.Glob(filepath.Join(dir, d, "*.go"))
		return len(m) > 0
	}
	return fileExists(dir, unit)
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
	l, r, m := a.runTests("first", p.left.commit, p.left.dir), a.runTests("first", p.right.commit, p.right.dir), a.runTests("first", p.merge.commit, p.merge.dir)
	p.noteTestProblems(l, r, m)
	lt, rt, mt := l.res, r.res, m.res
	var flaky []string
	for _, k := range sortedKeys(mt) {
		if mt[k].pass {
			continue
		}
		lo, inL := lt[k]
		ro, inR := rt[k]
		if (!inL && !inR) || (inL && !lo.pass) || (inR && !ro.pass) {
			continue
		}
		// A failure seen once may be a flaky test: it must repeat.
		if again, ran := a.runTests("again", p.merge.commit, p.merge.dir).res[k]; ran && again.pass {
			flaky = append(flaky, strings.SplitN(k, " ", 2)[1])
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
		if parts[1] == testFileLoads {
			p.report.add(Finding{Layer: LayerTests, Severity: Break, Kind: "test", Where: strings.TrimPrefix(parts[0], "node:"),
				Title: fmt.Sprintf("runs on %s, doesn't load after merging", from), Detail: mt[k].output})
			continue
		}
		p.report.add(Finding{Layer: LayerTests, Severity: Break, Kind: "test",
			Where:  fmt.Sprintf("“%s”", parts[1]),
			Title:  fmt.Sprintf("passes on %s, fails after merging", from),
			Detail: strings.TrimSpace(strings.TrimPrefix(parts[0], "node:") + "\n" + mt[k].output)})
	}
	if len(flaky) > 0 {
		p.report.Notes = append(p.report.Notes, "failed once after merging and passed on a second run, so treated as flaky: "+truncateList(flaky, 5))
	}
	return false
}

// noteTestProblems marks the tests layer unchecked when a suite could not run
// and both branches change something a test could notice.
func (p *pair) noteTestProblems(runs ...testRun) {
	l, r, ok := p.changedFiles()
	if ok && (!slices.ContainsFunc(l, buildInput) || !slices.ContainsFunc(r, buildInput)) {
		return
	}
	for _, run := range runs {
		for _, reason := range run.problems {
			p.report.markUnchecked("tests: " + reason)
		}
	}
}

// ---- database ----

func (p *pair) checkDatabase() bool {
	fs := p.a.analyzeSchema(p)
	for _, f := range fs {
		if f.Layer == LayerDatabase && f.Kind == "note" {
			p.report.markUnchecked("database: a branch's migrations fail on their own")
		}
	}
	p.report.add(fs...)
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
	renames := map[string]string{}
	if !a.Opt.NoRenames {
		renames = Renames(p.base.code, p.left.code)
		for k, v := range Renames(p.base.code, p.right.code) {
			renames[k] = v
		}
	}
	graphs := []*Code{p.base.code, p.left.code, p.right.code, p.merge.code}
	if a.Opt.MergeGraph {
		graphs = graphs[3:]
	}
	reachL, reachR := ReachesAny(graphs, chL), ReachesAny(graphs, chR)
	r.Stats.ChangedLeft, r.Stats.ChangedRight = len(chL), len(chR)
	var cands []string
	for k, s := range p.merge.code.Symbols {
		if fn := s.Kind == "func" || s.Kind == "method"; fn && (reachL[k] || reachR[k]) {
			r.Stats.Reachable++
			if reachL[k] && reachR[k] {
				r.Stats.Interacting++
			}
		}
		meets := reachL[k] && reachR[k]
		if a.Opt.NoPrefilter {
			meets = reachL[k] || reachR[k]
		}
		if meets && (s.Kind == "func" || s.Kind == "method") && (s.Lang != "ts" || s.ExportAs != "") {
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
	shared := map[string]map[string][]string{}
	cfg := ProbeConfig{Inputs: a.Opt.Inputs, Seed: a.Opt.Seed, Dirs: []string{p.base.dir, p.left.dir, p.right.dir},
		Literals: !a.Opt.NoLiterals, CallSites: !a.Opt.NoCallSites, Stable: p.stable,
		Conditions: !a.Opt.NoConditions, Codes: []*Code{p.base.code, p.left.code, p.right.code, p.merge.code}}
	for _, k := range cands {
		if r.Probed >= a.Opt.MaxProbe {
			r.Notes = append(r.Notes, fmt.Sprintf("probe limit reached (%d functions)", a.Opt.MaxProbe))
			break
		}
		lang := languageOf(p.merge.code.Symbols[k].Lang)
		if lang == nil {
			lang = goLang{}
		}
		if a.Opt.NoMethods && p.merge.code.Symbols[k].Kind == "method" {
			r.Skipped = append(r.Skipped, k)
			continue
		}
		probe := lang.Probe(p.merge.code, k, cfg)
		if probe != nil && probe.Lang == "go" && !a.Opt.NoShapeProj {
			if shared[probe.Pkg] == nil {
				shared[probe.Pkg] = p.sharedFields(probe.Pkg)
			}
			probe.Shared = shared[probe.Pkg]
		}
		if probe != nil && probe.Lang == "go" && probe.RecvType != "" {
			probe.State = p.sharedState(probe.Pkg, probe.RecvType)
			if a.Opt.NoShapeProj {
				probe.State = []string{"*"}
			}
			if probe.nres == 0 && len(probe.State) == 0 {
				probe = nil // a method with no results and no state to compare
			}
		}
		if probe == nil {
			r.Skipped = append(r.Skipped, k)
			continue
		}
		groups[probe.group()] = append(groups[probe.group()], probe)
		r.Probed++
		r.Stats.Inputs += len(probe.Inputs)
		r.Stats.Seeded += probe.Seeded
		r.Stats.Conditions += probe.CondSeeded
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
			if f := JudgeWith(displayName(probe.Key), probe.Inputs, o, !a.Opt.NoCompFilter); f != nil {
				f.Title = names.Replace(f.Title)
				r.add(*f)
			}
		}
	}
	return false
}

// stable reports whether a symbol is declared identically in all versions.
func (p *pair) stable(key string) bool {
	m := p.merge.code.Symbols[key]
	for _, v := range p.all() {
		if s := v.code.Symbols[key]; s == nil || m == nil || s.Hash != m.Hash {
			return false
		}
	}
	return true
}

// sharedState lists the fields of a receiver type that every version
// declares, so recorded state compares like with like: a field a branch
// adds is not, by itself, a difference in behaviour. A non-struct type is
// recorded whole ("*") when it is identical everywhere.
func (p *pair) sharedState(pkg, typ string) []string {
	if f, ok := p.sharedFields(pkg)[typ]; ok {
		return f
	}
	for _, v := range p.all() {
		s := v.code.Symbols[pkg+"."+typ]
		if s == nil || s.Type == nil || s.Hash != p.base.code.Symbols[pkg+"."+typ].Hash {
			return nil
		}
	}
	return []string{"*"}
}

// sharedFields maps each struct type of a package, present in all four
// versions, to the field names all four declare.
func (p *pair) sharedFields(pkg string) map[string][]string {
	out := map[string][]string{}
	for k, s := range p.base.code.Symbols {
		if s.Pkg != pkg || s.Kind != "type" || s.Lang == "ts" {
			continue
		}
		var common []string
		ok := true
		for i, v := range p.all() {
			vs := v.code.Symbols[k]
			if vs == nil || vs.Type == nil {
				ok = false
				break
			}
			st, isStruct := vs.Type.Type.(*ast.StructType)
			if !isStruct {
				ok = false
				break
			}
			var names []string
			for _, f := range st.Fields.List {
				if len(f.Names) == 0 {
					names = append(names, recvName(f.Type))
				}
				for _, n := range f.Names {
					if n.Name != "_" {
						names = append(names, n.Name)
					}
				}
			}
			if i == 0 {
				common = names
				continue
			}
			var keep []string
			for _, n := range common {
				if contains(names, n) {
					keep = append(keep, n)
				}
			}
			common = keep
		}
		if ok {
			out[s.Name] = common
		}
	}
	return out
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
			if old.Signature() != p.Sig || (p.RecvType != "" && old.Recv != p.RecvType) {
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
