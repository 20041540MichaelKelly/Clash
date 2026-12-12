// Package bench is ClashBench: small, labelled merge scenarios, each a base
// commit and two branches, used to measure what Clash finds and what each of
// its design choices contributes (see cmd/clashbench and paper/).
//
// The scenarios were written by Clash's authors to exercise specific
// mechanisms, so results on them show that a mechanism works, not how often
// such conflicts occur in practice. The replay of real merge histories
// (clash -replay) is the complement.
package bench

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
)

// Scenario is one labelled merge.
type Scenario struct {
	Name     string
	Purpose  string // the mechanism or conflict class it exercises
	Conflict bool   // ground truth: the merge is broken
	Layer    string // where the conflict shows: build, tests, database, behaviour
	Base     map[string]string
	Left     map[string]string // files that differ from Base; "" deletes
	Right    map[string]string
}

// Build creates the scenario's repository in dir, with branches "left" and
// "right" off "main".
func (s Scenario) Build(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=bench", "GIT_AUTHOR_EMAIL=bench@example.com",
			"GIT_COMMITTER_NAME=bench", "GIT_COMMITTER_EMAIL=bench@example.com",
			"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %v\n%s", args, err, out)
		}
		return nil
	}
	write := func(files map[string]string) error {
		names := make([]string, 0, len(files))
		for n := range files {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			p := filepath.Join(dir, n)
			if files[n] == "" {
				_ = os.Remove(p)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(files[n]), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	steps := []func() error{
		func() error { return git("init", "-q", "-b", "main") },
		func() error { return write(s.Base) },
		func() error { return git("add", "-A") },
		func() error { return git("commit", "-qm", "base") },
		func() error { return git("checkout", "-qb", "left", "main") },
		func() error { return write(s.Left) },
		func() error { return git("add", "-A") },
		func() error { return git("commit", "-qm", "left") },
		func() error { return git("checkout", "-qb", "right", "main") },
		func() error { return write(s.Right) },
		func() error { return git("add", "-A") },
		func() error { return git("commit", "-qm", "right") },
	}
	for _, f := range steps {
		if err := f(); err != nil {
			return err
		}
	}
	return nil
}

const goMod = "module example.com/m\n\ngo 1.22\n"

// withMod adds a go.mod to a file set.
func withMod(files map[string]string) map[string]string {
	files["go.mod"] = goMod
	return files
}
