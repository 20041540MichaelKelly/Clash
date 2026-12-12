package clash

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeJSON(t *testing.T) {
	base := `{"name":"app","dependencies":{"next":"15.0.0","react":"19.0.0","zod":"3.22.0"}}`
	left := `{"name":"app","dependencies":{"next":"15.1.0","react":"19.0.0","zod":"3.22.0"}}`
	right := `{"name":"app","dependencies":{"next":"15.0.0","react":"19.0.1","zod":"3.22.0"},"scripts":{"test":"vitest"}}`
	out, ok := MergeJSON([]byte(base), []byte(left), []byte(right))
	if !ok {
		t.Fatal("different keys should merge")
	}
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	deps := m["dependencies"].(map[string]any)
	if deps["next"] != "15.1.0" || deps["react"] != "19.0.1" || m["scripts"] == nil {
		t.Fatalf("merged = %s", out)
	}
	clash := `{"name":"app","dependencies":{"next":"15.2.0","react":"19.0.0","zod":"3.22.0"}}`
	if _, ok := MergeJSON([]byte(base), []byte(left), []byte(clash)); ok {
		t.Error("the same dependency bumped to two versions is a real conflict")
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Two PRs bump different dependencies on neighbouring lines (a git conflict
// in package.json and yarn.lock) and also both implement the same discount.
// Before, Clash stopped at the git conflict and never saw the real bug.
func TestLockfileConflictsDoNotHideRealBugs(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	pkg := func(next, react string) string {
		return `{
  "name": "shop",
  "type": "module",
  "dependencies": {
    "next": "` + next + `",
    "react": "` + react + `"
  }
}
`
	}
	lock := func(next, react string) string {
		return "next@^" + next + ":\n  version \"" + next + "\"\nreact@^" + react + ":\n  version \"" + react + "\"\n"
	}
	price := func(body string) string {
		return "export function price(cents: number, member: boolean): number {\n  let p = cents;\n" + body + "  return p;\n}\n"
	}
	checkout := func(body string) string {
		return "import { price } from './price.ts';\n\nexport function total(cents: number, member: boolean): number {\n  const p = price(cents, member);\n" + body + "  return p;\n}\n"
	}
	writeFiles(t, dir, map[string]string{
		"package.json":    pkg("15.0.0", "19.0.0"),
		"yarn.lock":       lock("15.0.0", "19.0.0"),
		"src/price.ts":    price(""),
		"src/checkout.ts": checkout(""),
	})
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "base")

	gitIn(t, dir, "checkout", "-q", "-b", "a", "main")
	writeFiles(t, dir, map[string]string{
		"package.json": pkg("15.1.0", "19.0.0"),
		"yarn.lock":    lock("15.1.0", "19.0.0"),
		"src/price.ts": price("  if (member) p = Math.round(p * 0.9);\n"),
	})
	gitIn(t, dir, "commit", "-q", "-am", "a")

	gitIn(t, dir, "checkout", "-q", "-b", "b", "main")
	writeFiles(t, dir, map[string]string{
		"package.json":    pkg("15.0.0", "19.0.1"),
		"yarn.lock":       lock("15.0.0", "19.0.1"),
		"src/checkout.ts": strings.Replace(checkout(""), "const p = price(cents, member);", "const p = member ? Math.round(price(cents, member) * 0.9) : price(cents, member);", 1),
	})
	gitIn(t, dir, "commit", "-q", "-am", "b")

	// Plain git really does conflict here.
	cmd := exec.Command("git", "merge-tree", "--write-tree", "a", "b")
	cmd.Dir = dir
	if cmd.Run() == nil {
		t.Fatal("test setup: expected git to report a conflict")
	}

	ws, _ := NewWorkspace(Git{Dir: dir})
	defer ws.Close()
	r, err := NewAnalyzer(ws, DefaultOptions()).AnalyzePair("a", "b")
	if err != nil {
		t.Fatal(err)
	}
	if b := r.Of(LayerBehaviour); r.Status != StatusBehavior || len(b) == 0 || b[0].Kind != KindDuplicate {
		t.Fatalf("status %s, findings %+v, notes %v", r.Status, r.Findings, r.Notes)
	}
	if !contains(r.AutoResolved, "yarn.lock") || !contains(r.AutoResolved, "package.json") {
		t.Errorf("auto-resolved = %v", r.AutoResolved)
	}
}

func TestCodeConflictsAreInformational(t *testing.T) {
	if StatusText.Severe() {
		t.Error("ordinary git conflicts should not fail the check by default")
	}
	if !StatusBuild.Severe() || !StatusSchema.Severe() || !StatusTest.Severe() || !StatusBehavior.Severe() {
		t.Error("Clash's own findings must stay severe")
	}
	if !IsLockfile("web/yarn.lock") || !IsLockfile("go.sum") || IsLockfile("package.json") {
		t.Error("lockfile detection")
	}
}

func TestInferModulePath(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"mux.go":            "package chi\n",
		"middleware/log.go": "package middleware\n",
		"chi_test.go":       "package chi\n\nimport _ \"github.com/pressly/chi/middleware\"\n",
	} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755)
		os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644)
	}
	if got := inferModulePath(dir); got != "github.com/pressly/chi" {
		t.Fatalf("got %q", got)
	}
	if err := synthesizeGoMod(dir, "github.com/go-chi/chi"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	if !strings.HasPrefix(string(b), "module github.com/pressly/chi\n") {
		t.Fatalf("go.mod = %q", b)
	}
}
