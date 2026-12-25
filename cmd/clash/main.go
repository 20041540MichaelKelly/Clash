// Command clash finds pull requests that break each other: pairs of branches
// that are each green, merge without a textual conflict, and still fail
// together — at build time, in tests, or in behaviour.
//
//	clash -repo . feature/a feature/b feature/c     # every pair
//	clash -repo . -focus feature/a feature/b ...    # one PR against the others
//	clash -repo . -all                               # every local branch except the base
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/20041540MichaelKelly/clash"
)

func main() {
	repo := flag.String("repo", ".", "path to the git repository")
	base := flag.String("base", "main", "branch the others merge into; they are brought up to date with it before checking")
	baseCheck := flag.Bool("base-check", true, "also check branches that are behind the base branch against its latest commit")
	all := flag.Bool("all", false, "check every local branch except the base")
	focus := flag.String("focus", "", "only pair this branch with the others (PR mode)")
	format := flag.String("format", "text", "text | markdown | json")
	inputs := flag.Int("inputs", 200, "generated inputs per probed function")
	noTests := flag.Bool("no-tests", false, "skip running existing test suites")
	workers := flag.Int("j", defaultWorkers(), "pairs to analyse in parallel")
	failOnGit := flag.Bool("fail-on-git-conflict", false, "also exit 1 on ordinary git conflicts")
	var excludes multiFlag
	flag.Var(&excludes, "exclude", "skip branches matching a glob, e.g. 'dependabot/*' (repeatable)")
	replay := flag.Int("replay", 0, "replay the last N two-parent merges of -base through Clash (0 = off, -1 = all)")
	skip := flag.Int("replay-skip", 0, "with -replay: skip the newest K merges first (to resume or split a long replay)")
	module := flag.String("module", "", "with -replay: module path written into commits that predate go.mod")
	seed := flag.Int64("seed", 0, "varies generated inputs (for repeated trials)")
	nodeModules := flag.String("node-modules", "", "node_modules to link into each checkout (default: the repo's own, if it has one)")
	verbose := flag.Bool("v", false, "log each build, test and probe run with its duration")
	flag.Parse()

	g := clash.Git{Dir: *repo}
	if *replay != 0 {
		runReplay(g, *base, *skip, *replay, *module, *inputs, !*noTests, *workers, *seed, *format, *verbose)
		return
	}
	baseRef := resolveBase(g, *base)
	if baseRef != "" {
		*base = baseRef
	}
	branches := flag.Args()
	if *all {
		out, err := exec.Command("git", "-C", *repo, "branch", "--format=%(refname:short)").Output()
		if err != nil {
			fail(err)
		}
		for _, b := range strings.Fields(string(out)) {
			if b != *base {
				branches = append(branches, b)
			}
		}
	}
	branches = filterBranches(branches, excludes, *focus)
	if *focus != "" && !contains(branches, *focus) {
		branches = append([]string{*focus}, branches...)
	}
	if len(branches) < 2 {
		fmt.Fprintln(os.Stderr, "usage: clash [-repo dir] [-focus branch] branch1 branch2 [...] | -all")
		os.Exit(2)
	}

	ws, err := clash.NewWorkspace(g)
	if err != nil {
		fail(err)
	}
	ws.NodeModules = *nodeModules
	if nm := filepath.Join(*repo, "node_modules"); ws.NodeModules == "" && isDir(nm) {
		ws.NodeModules = nm
	}
	opt := clash.DefaultOptions()
	opt.Inputs, opt.RunTests, opt.Workers, opt.Seed = *inputs, !*noTests, *workers, *seed
	opt.Base = baseRef
	if *verbose {
		opt.Log = logStderr
	}
	an := clash.NewAnalyzer(ws, opt)

	var pairs [][2]string
	for i := 0; i < len(branches); i++ {
		for j := i + 1; j < len(branches); j++ {
			if *focus == "" || branches[i] == *focus || branches[j] == *focus {
				pairs = append(pairs, [2]string{branches[i], branches[j]})
			}
		}
	}
	if *baseCheck && baseRef != "" && !contains(branches, baseRef) {
		stale := false
		for _, b := range branches {
			if (*focus == "" || b == *focus) && g.Behind(b, baseRef) {
				pairs = append(pairs, [2]string{baseRef, b})
				stale = true
			}
		}
		if stale {
			branches = append([]string{baseRef}, branches...)
		}
	}
	var mu sync.Mutex
	done := 0
	results, err := an.RunPairs(pairs, func(l, r string) {
		mu.Lock()
		done++
		fmt.Fprintf(os.Stderr, "  [%d/%d] %s × %s\n", done, len(pairs), l, r)
		mu.Unlock()
	})
	ws.Close() // the exits below skip deferred calls
	if err != nil {
		fail(err)
	}
	run := &clash.Run{Branches: branches, Pairs: results}

	switch *format {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(run)
	case "markdown":
		run.WriteMarkdown(os.Stdout, *focus)
	default:
		run.WriteText(os.Stdout)
	}
	for _, p := range run.Pairs {
		if p.Status.Severe() || (*failOnGit && p.Status == clash.StatusText) {
			os.Exit(1)
		}
	}
}

// runReplay replays historical merges and prints one line per merge (or JSON).
func runReplay(g clash.Git, base string, skip, n int, module string, inputs int, tests bool, workers int, seed int64, format string, verbose bool) {
	scenarios, err := g.MergeScenarios(base)
	if err != nil {
		fail(err)
	}
	if skip > 0 {
		scenarios = scenarios[min(skip, len(scenarios)):]
	}
	if n > 0 && len(scenarios) > n {
		scenarios = scenarios[:n]
	}
	fmt.Fprintf(os.Stderr, "replaying %d merges with source changes on both sides\n", len(scenarios))
	opt := clash.DefaultOptions()
	opt.Inputs, opt.RunTests, opt.Workers, opt.Seed = inputs, tests, workers, seed
	if verbose {
		opt.Log = logStderr
	}
	var mu sync.Mutex
	done := 0
	results := clash.Replay(g, scenarios, opt, module, func(i int, r *clash.ReplayResult) {
		mu.Lock()
		defer mu.Unlock()
		done++
		status := "error: " + r.Error
		if r.Report != nil {
			status = string(r.Report.Status)
		}
		fmt.Fprintf(os.Stderr, "  [%d/%d] %s %-18s %5.1fs  %s\n", done, len(scenarios), r.Merge[:9], status, r.Seconds, r.Subject)
	})
	if format == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(results)
		return
	}
	for _, r := range results {
		if r.Report == nil || len(r.Report.Findings) == 0 {
			continue
		}
		fmt.Printf("%s  %s\n", r.Merge[:9], r.Subject)
		for _, f := range r.Report.Findings {
			fmt.Printf("    %s %s\n", f.Severity, f.Title)
		}
	}
	fmt.Println(clash.ReplaySummary(results))
}

// resolveBase finds the base branch: the name given, or its remote copy when
// there is no local one. Without -base, it also tries the remote's default
// branch and master. It returns "" when a default can't be found, and then
// pairs are judged from the commit the two branches share.
func resolveBase(g clash.Git, name string) string {
	explicit := false
	flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "base" })
	try := []string{name, "origin/" + name}
	if !explicit {
		try = append(try, "origin/HEAD", "master", "origin/master")
	}
	for _, ref := range try {
		if _, err := g.Resolve(ref); err == nil {
			if ref == "origin/HEAD" { // name the branch it points to
				if out, err := exec.Command("git", "-C", g.Dir, "rev-parse", "--abbrev-ref", ref).Output(); err == nil {
					ref = strings.TrimSpace(string(out))
				}
			}
			return ref
		}
	}
	if explicit {
		fail(fmt.Errorf("base branch %q not found", name))
	}
	fmt.Fprintln(os.Stderr, "clash: no main or master branch found; pass -base to check branches against the latest base")
	return ""
}

func logStderr(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "    "+format+"\n", args...)
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// excluded reports whether a branch matches a glob. A trailing /* takes in
// everything below it, because "dependabot/*" is meant to skip
// "dependabot/npm_and_yarn/lodash-4.17.21" too.
func excluded(pat, branch string) bool {
	if ok, _ := path.Match(pat, branch); ok {
		return true
	}
	parts, depth := strings.Split(branch, "/"), strings.Count(pat, "/")+1
	if !strings.HasSuffix(pat, "/*") || len(parts) <= depth {
		return false
	}
	ok, _ := path.Match(pat, strings.Join(parts[:depth], "/"))
	return ok
}

// filterBranches drops branches matching any exclude glob (never the focus).
func filterBranches(branches []string, excludes []string, focus string) []string {
	var out []string
	for _, b := range branches {
		skip := false
		for _, pat := range excludes {
			if b != focus && excluded(pat, b) {
				skip = true
			}
		}
		if !skip {
			out = append(out, b)
		}
	}
	return out
}

func defaultWorkers() int {
	n := runtime.NumCPU() / 2
	if n < 1 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	return n
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "clash:", err)
	os.Exit(2)
}
