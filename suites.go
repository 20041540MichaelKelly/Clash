package clash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const suiteTimeout = 5 * time.Minute

// suite is a package whose tests run with Vitest or Jest.
type suite struct {
	dir    string // slash-separated, relative to the checkout; "." for the root
	runner string // "vitest" or "jest"
	config string // from the test script's --config, if it has one
	esm    bool   // the test script turns on Node's VM modules (Jest with ES modules)
}

var (
	runnerRe       = regexp.MustCompile(`(?:^|[\s;&|/])(vitest|jest)(?:\s|$)`)
	runnerConfigRe = regexp.MustCompile(`(?:--config|-c)(?:=|\s+)(\S+)`)
	ansiRe         = regexp.MustCompile("\x1b\\[[0-9;]*m")
	nodeTestRe     = regexp.MustCompile(`['"]node:test['"]`)
	// Scripts that run unit tests, most specific to a plain test run first.
	testScripts   = []string{"test", "test:unit", "unit", "test:ci"}
	runnerConfigs = map[string][]string{
		"vitest": {"vitest.config.*", "vitest.workspace.*"},
		"jest":   {"jest.config.*"},
	}
)

// testSuites finds the Vitest and Jest suites of a checkout, looking for
// package.json files at most two levels deep.
func testSuites(dir string) []suite {
	var out []suite
	var byDep *suite
	for _, pat := range []string{"package.json", "*/package.json", "*/*/package.json"} {
		m, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, p := range m {
			rel, _ := filepath.Rel(dir, p)
			if rel = filepath.ToSlash(rel); skippedPath(rel) {
				continue
			}
			s, declared := suiteOf(dir, path.Dir(rel))
			switch {
			case s.runner == "":
			case declared:
				if s.dir == "." && coversPackages(dir, s) {
					return []suite{s}
				}
				out = append(out, s)
			case s.dir == ".":
				byDep = &s
			}
		}
	}
	// A root that only lists the runner as a dependency usually shares it
	// with its packages; it is a suite itself only when none of them is.
	if len(out) == 0 && byDep != nil {
		out = append(out, *byDep)
	}
	return out
}

// suiteOf reads one package's test runner. declared is false when the runner
// is only a dependency, with no script or configuration that uses it.
func suiteOf(dir, pkg string) (s suite, declared bool) {
	s.dir = pkg
	abs := filepath.Join(dir, filepath.FromSlash(pkg))
	var m struct {
		Scripts         map[string]string
		Dependencies    map[string]string
		DevDependencies map[string]string
		Jest            json.RawMessage
	}
	b, _ := os.ReadFile(filepath.Join(abs, "package.json"))
	_ = json.Unmarshal(b, &m)
	for _, name := range testScripts {
		script := m.Scripts[name]
		if mm := runnerRe.FindStringSubmatch(script); mm != nil {
			s.runner = mm[1]
			s.esm = strings.Contains(script, "experimental-vm-modules")
			if c := runnerConfigRe.FindStringSubmatch(script); c != nil {
				s.config = c[1]
			}
			return s, true
		}
	}
	for _, r := range []string{"vitest", "jest"} {
		for _, pat := range runnerConfigs[r] {
			if f, _ := filepath.Glob(filepath.Join(abs, pat)); len(f) > 0 {
				s.runner = r
				return s, true
			}
		}
	}
	if len(m.Jest) > 0 {
		s.runner = "jest"
		return s, true
	}
	for _, r := range []string{"vitest", "jest"} {
		if m.Dependencies[r] != "" || m.DevDependencies[r] != "" {
			s.runner = r
			return s, false
		}
	}
	return s, false
}

// coversPackages reports whether the root suite's configuration lists
// projects, so that one run covers the packages below it.
func coversPackages(dir string, root suite) bool {
	if root.runner == "vitest" {
		if f, _ := filepath.Glob(filepath.Join(dir, "vitest.workspace.*")); len(f) > 0 {
			return true
		}
	}
	files := []string{}
	for _, pat := range append([]string{"vite.config.*"}, runnerConfigs[root.runner]...) {
		f, _ := filepath.Glob(filepath.Join(dir, pat))
		files = append(files, f...)
	}
	if root.config != "" {
		files = append(files, filepath.Join(dir, root.config))
	}
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && regexp.MustCompile(`\bprojects\b`).Match(b) {
			return true
		}
	}
	return false
}

// suiteFor returns the innermost suite a test file belongs to, or nil.
func suiteFor(suites []suite, file string) *suite {
	var best *suite
	for i, s := range suites {
		if s.dir != "." && !strings.HasPrefix(file, s.dir+"/") {
			continue
		}
		if best == nil || len(s.dir) > len(best.dir) || best.dir == "." {
			best = &suites[i]
		}
	}
	return best
}

// label names a suite in messages: "Vitest" or "Jest in apps/web".
func (s suite) label() string {
	n := map[string]string{"vitest": "Vitest", "jest": "Jest"}[s.runner]
	if s.dir != "." {
		n += " in " + s.dir
	}
	return n
}

// binary finds the installed runner, from the package up to the checkout.
func (s suite) binary(dir string) string {
	for d := s.dir; ; d = path.Dir(d) {
		rel := path.Join(d, "node_modules/.bin", s.runner)
		if fileExists(dir, rel) {
			return filepath.Join(dir, filepath.FromSlash(rel))
		}
		if d == "." {
			return ""
		}
	}
}

// run executes a suite in a checkout and adds each test's outcome to res. It
// returns why the suite could not run, or "".
func (s suite) run(dir string, res testResults) string {
	bin := s.binary(dir)
	if bin == "" {
		return s.label() + " isn't installed; install the project's dependencies before running Clash, or pass -node-modules"
	}
	f, err := os.CreateTemp("", "clash-tests-*.json")
	if err != nil {
		return err.Error()
	}
	f.Close()
	defer os.Remove(f.Name())
	var args []string
	if s.runner == "vitest" {
		args = []string{"run", "--reporter=json", "--outputFile=" + f.Name()}
	} else {
		args = []string{"--ci", "--json", "--outputFile=" + f.Name(), "--coverage=false", "--watchman=false"}
	}
	if s.config != "" {
		args = append(args, "--config="+s.config)
	}
	ctx, cancel := context.WithTimeout(context.Background(), suiteTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = filepath.Join(dir, filepath.FromSlash(s.dir))
	cmd.Env = append(os.Environ(), "NODE_ENV=test", "CI=true", "CLASH=1", "NO_COLOR=1", "FORCE_COLOR=0")
	if s.esm {
		cmd.Env = append(cmd.Env, "NODE_OPTIONS="+strings.TrimSpace(os.Getenv("NODE_OPTIONS")+" --experimental-vm-modules"))
	}
	inOwnGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	runErr := cmd.Run() // a failing test also exits non-zero; the report decides
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Sprintf("%s timed out after %s", s.label(), suiteTimeout)
	}
	b, _ := os.ReadFile(f.Name())
	if !parseJestJSON(b, dir, res) {
		// Vitest writes no report when there are no test files.
		if out := ansiRe.ReplaceAllString(log.String(), ""); !strings.Contains(strings.ToLower(out), "no test") {
			return fmt.Sprintf("%s didn't finish (%v): %s", s.label(), runErr, firstLines(strings.TrimSpace(out), 1))
		}
	}
	return ""
}

// testFileLoads is the name under which a test file's own loading is
// recorded, since a file that fails to load reports no tests.
const testFileLoads = "(test file)"

// parseJestJSON reads the report format Jest defines and Vitest shares.
func parseJestJSON(b []byte, dir string, res testResults) bool {
	var rep struct {
		TestResults []struct {
			Name, Status, Message string
			AssertionResults      []struct {
				FullName, Status string
				FailureMessages  []string
			}
		}
	}
	if json.Unmarshal(b, &rep) != nil {
		return false
	}
	roots := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		roots = append(roots, real)
	}
	clean := func(s string) string {
		for _, r := range roots {
			s = strings.ReplaceAll(s, r+string(filepath.Separator), "")
		}
		return s
	}
	for _, f := range rep.TestResults {
		key := "node:" + filepath.ToSlash(clean(f.Name)) + " "
		if len(f.AssertionResults) == 0 && f.Status == "failed" {
			res[key+testFileLoads] = testOutcome{output: failureMessage(clean(f.Message))}
			continue
		}
		res[key+testFileLoads] = testOutcome{pass: true}
		for _, t := range f.AssertionResults {
			switch t.Status {
			case "passed":
				res[key+t.FullName] = testOutcome{pass: true}
			case "failed":
				res[key+t.FullName] = testOutcome{output: failureMessage(clean(strings.Join(t.FailureMessages, "\n")))}
			}
		}
	}
	return true
}

// failureMessage keeps what went wrong and drops stack traces and code frames.
func failureMessage(s string) string {
	var keep []string
	for _, l := range strings.Split(ansiRe.ReplaceAllString(s, ""), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "at ") || strings.HasPrefix(l, "●") {
			continue
		}
		keep = append(keep, strings.TrimPrefix(l, "Error: "))
	}
	return firstLines(strings.Join(keep, "\n"), 3)
}

// NodeTests runs the JavaScript and TypeScript tests of a checkout: Vitest
// and Jest suites with the project's own runner, and files written for
// node:test with Node. It also returns why any suite could not run.
func NodeTests(dir string) (testResults, []string) {
	res := testResults{}
	var problems []string
	suites := testSuites(dir)
	for _, s := range suites {
		if p := s.run(dir, res); p != "" {
			problems = append(problems, p)
		}
	}
	for _, f := range NodeTestFiles(dir) {
		if suiteFor(suites, f) != nil {
			if b, _ := os.ReadFile(filepath.Join(dir, f)); !nodeTestRe.Match(b) {
				continue
			}
		}
		out, _ := runNode(dir, 2*time.Minute, "--test", "--test-reporter=tap", f)
		parseTAP(out, "node:"+f, res)
	}
	return res, problems
}
