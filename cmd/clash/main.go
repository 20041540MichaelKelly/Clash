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
	"strings"

	"github.com/20041540MichaelKelly/clash"
)

func main() {
	repo := flag.String("repo", ".", "path to the git repository")
	base := flag.String("base", "main", "base branch (excluded by -all)")
	all := flag.Bool("all", false, "check every local branch except the base")
	focus := flag.String("focus", "", "only pair this branch with the others (PR mode)")
	format := flag.String("format", "text", "text | markdown | json")
	inputs := flag.Int("inputs", 200, "generated inputs per probed function")
	noTests := flag.Bool("no-tests", false, "skip running existing test suites")
	flag.Parse()

	g := clash.Git{Dir: *repo}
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
	defer ws.Close()
	opt := clash.DefaultOptions()
	opt.Inputs, opt.RunTests = *inputs, !*noTests
	an := clash.NewAnalyzer(ws, opt)

	run := &clash.Run{Branches: branches}
	for i := 0; i < len(branches); i++ {
		for j := i + 1; j < len(branches); j++ {
			if *focus != "" && branches[i] != *focus && branches[j] != *focus {
				continue
			}
			fmt.Fprintf(os.Stderr, "  merging %s × %s …\n", branches[i], branches[j])
			p, err := an.AnalyzePair(branches[i], branches[j])
			if err != nil {
				fail(err)
			}
			run.Pairs = append(run.Pairs, p)
		}
	}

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
		if p.Status.Severe() {
			os.Exit(1)
		}
	}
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
