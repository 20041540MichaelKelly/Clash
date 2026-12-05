package clash

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Language is everything Clash needs from one programming language. Parsing
// is shared (ParseRepo); each language adds how to build, test and probe.
type Language interface {
	Name() string
	// Detect reports whether a checkout contains this language.
	Detect(dir string) bool
	// Build returns load/compile errors keyed by the file that owns them, so
	// an error can be attributed to code that exists on a branch or not.
	Build(dir string) map[string]string
	// Tests runs the test suite and reports each test's outcome.
	Tests(dir string) testResults
	// Probe prepares generated inputs for a function, or returns nil.
	Probe(merged *Code, key string, litDirs []string, n int) *ProbeSpec
	// Run executes probes (all from one group) in a checkout.
	Run(dir string, probes []*ProbeSpec) (map[string][]string, error)
}

// Languages lists the supported languages.
var Languages = []Language{goLang{}, tsLang{}}

func languageOf(name string) Language {
	for _, l := range Languages {
		if l.Name() == name {
			return l
		}
	}
	return nil
}

type testOutcome struct {
	pass   bool
	output string
}

type testResults map[string]testOutcome // "<suite> <test>" → outcome

func fileExists(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, rel))
	return err == nil
}

// ---- Go ----

type goLang struct{}

func (goLang) Name() string           { return "go" }
func (goLang) Detect(dir string) bool { return fileExists(dir, "go.mod") }

func (goLang) Build(dir string) map[string]string {
	cmd := exec.Command("go", "test", "-count=1", "-run", "^$", "./...")
	cmd.Dir = dir
	cmd.Env = goEnv()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if cmd.Run() == nil {
		return nil
	}
	var keep []string
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(l, "ok ") || strings.HasPrefix(l, "?") || strings.HasPrefix(l, "FAIL") || strings.TrimSpace(l) == "" {
			continue
		}
		keep = append(keep, l)
	}
	msg := firstLines(strings.Join(keep, "\n"), 8)
	if msg == "" {
		msg = "build failed"
	}
	return map[string]string{"go.mod": msg}
}

func (goLang) Tests(dir string) testResults {
	cmd := exec.Command("go", "test", "-count=1", "-json", "./...")
	cmd.Dir = dir
	cmd.Env = goEnv()
	var out bytes.Buffer
	cmd.Stdout = &out
	_ = cmd.Run()
	res := testResults{}
	logs := map[string]*strings.Builder{}
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var ev struct{ Action, Package, Test, Output string }
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Test == "" || strings.Contains(ev.Test, "/") {
			continue
		}
		k := ev.Package + " " + ev.Test
		switch ev.Action {
		case "output":
			if logs[k] == nil {
				logs[k] = &strings.Builder{}
			}
			logs[k].WriteString(ev.Output)
		case "pass":
			res[k] = testOutcome{pass: true}
		case "fail":
			o := ""
			if logs[k] != nil {
				o = cleanTestOutput(logs[k].String())
			}
			res[k] = testOutcome{pass: false, output: o}
		}
	}
	return res
}

func cleanTestOutput(s string) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "=== RUN") || strings.HasPrefix(t, "--- FAIL") {
			continue
		}
		keep = append(keep, t)
	}
	return firstLines(strings.Join(keep, "\n"), 3)
}

func (goLang) Probe(merged *Code, key string, litDirs []string, n int) *ProbeSpec {
	if s := merged.Symbols[key]; s == nil || s.Lang == "ts" {
		return nil
	}
	return BuildProbe(merged, key, litDirs, n)
}

// Run runs a package's probes together; if the probe file does not compile
// in this version, each function is retried alone so one bad probe cannot
// hide the rest.
func (goLang) Run(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	res, err := RunProbes(dir, probes)
	if err == nil || len(probes) <= 1 {
		return res, err
	}
	res = map[string][]string{}
	var firstErr error
	for _, p := range probes {
		one, err := RunProbes(dir, []*ProbeSpec{p})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		res[p.rk()] = one[p.rk()]
	}
	return res, firstErr
}

// ---- TypeScript / JavaScript (Node) ----

type tsLang struct{}

func (tsLang) Name() string                       { return "ts" }
func (tsLang) Detect(dir string) bool             { return HasNode(dir) }
func (tsLang) Build(dir string) map[string]string { return NodeLoadErrors(dir) }
func (tsLang) Tests(dir string) testResults       { return NodeTests(dir) }

func (tsLang) Probe(merged *Code, key string, _ []string, n int) *ProbeSpec {
	return BuildTSProbe(merged, key, n)
}

func (tsLang) Run(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	return RunTSProbes(dir, probes)
}
