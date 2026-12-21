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
	// Tests runs the test suite and reports each test's outcome, and why any
	// part of it could not run.
	Tests(dir string) (testResults, []string)
	// Probe prepares generated inputs for a function, or returns nil.
	Probe(merged *Code, key string, cfg ProbeConfig) *ProbeSpec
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
	return goBuildFailures(out.String(), moduleName(dir))
}

// goBuildFailures splits "go test" output into one error per package, keyed
// "go:<package dir>", so a package that cannot build (say, a test imports a
// module that is not available) does not stop the checks of the others.
func goBuildFailures(out, module string) map[string]string {
	res := map[string]string{}
	msgs := map[string][]string{}
	cur := ""
	pkgDir := func(importPath string) string {
		if importPath == module {
			return "."
		}
		return strings.TrimPrefix(importPath, module+"/")
	}
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "# "):
			cur = pkgDir(strings.Fields(strings.TrimPrefix(l, "# "))[0])
		case strings.HasPrefix(l, "FAIL\t"):
			f := strings.Fields(l)
			if len(f) >= 3 && (f[2] == "[setup" || f[2] == "[build") {
				d := pkgDir(f[1])
				res["go:"+d] = ""
			}
			cur = ""
		case strings.HasPrefix(l, "ok ") || strings.HasPrefix(l, "?") || strings.TrimSpace(l) == "":
		default:
			if cur != "" {
				msgs[cur] = append(msgs[cur], l)
			} else if strings.Contains(l, ".go:") {
				// "dir/file.go:3:2: ..." without a header (setup errors).
				d := pathDir(strings.SplitN(l, ":", 2)[0])
				msgs[d] = append(msgs[d], l)
			}
		}
	}
	for d, m := range msgs {
		res["go:"+d] = firstLines(strings.Join(m, "\n"), 8)
	}
	if len(res) == 0 {
		res["go:."] = "build failed"
	}
	for k, v := range res {
		if v == "" {
			res[k] = "build failed"
		}
	}
	return res
}

func pathDir(file string) string {
	file = strings.TrimPrefix(file, "./")
	if i := strings.LastIndex(file, "/"); i >= 0 {
		return file[:i]
	}
	return "."
}

func (goLang) Tests(dir string) (testResults, []string) {
	cmd := exec.Command("go", "test", "-count=1", "-timeout=5m", "-json", "./...")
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
	return res, nil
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

func (goLang) Probe(merged *Code, key string, cfg ProbeConfig) *ProbeSpec {
	if s := merged.Symbols[key]; s == nil || s.Lang == "ts" {
		return nil
	}
	return BuildProbe(merged, key, cfg)
}

// Run runs a package's probes together; if the probe file does not compile
// in this version, each function is retried alone so one bad probe cannot
// hide the rest.
func (goLang) Run(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	return RunProbes(dir, probes)
}

// ---- TypeScript / JavaScript (Node) ----

type tsLang struct{}

func (tsLang) Name() string                             { return "ts" }
func (tsLang) Detect(dir string) bool                   { return HasNode(dir) }
func (tsLang) Tests(dir string) (testResults, []string) { return NodeTests(dir) }

// Build type-checks with the checkout's own tsc, keyed "tsc:<file>", and
// falls back to importing every module when there is no tsc.
func (tsLang) Build(dir string) map[string]string {
	errs, ok := TypeCheck(dir)
	if !ok {
		return NodeLoadErrors(dir)
	}
	res := map[string]string{}
	for f, e := range errs {
		res["tsc:"+f] = e
	}
	return res
}

func (tsLang) Probe(merged *Code, key string, cfg ProbeConfig) *ProbeSpec {
	return BuildTSProbe(merged, key, cfg)
}

func (tsLang) Run(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	return RunTSProbes(dir, probes)
}
