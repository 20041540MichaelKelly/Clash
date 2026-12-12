package clash

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scenario builds a repository with a base commit and two branches, each
// given as the files that differ from base ("" deletes a file), and
// analyses the pair.
func scenario(t *testing.T, opt Options, base, left, right map[string]string) *PairReport {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(files map[string]string) {
		for name, src := range files {
			p := filepath.Join(dir, name)
			if src == "" {
				_ = os.Remove(p)
				continue
			}
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	git("init", "-q", "-b", "main")
	if _, ok := base["go.mod"]; !ok {
		base["go.mod"] = "module example.com/m\n\ngo 1.22\n"
	}
	write(base)
	git("add", "-A")
	git("commit", "-qm", "base")
	for _, side := range []struct {
		name  string
		files map[string]string
	}{{"left", left}, {"right", right}} {
		git("checkout", "-qb", side.name, "main")
		write(side.files)
		git("add", "-A")
		git("commit", "-qm", side.name)
	}
	ws, err := NewWorkspace(Git{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ws.Close)
	r, err := NewAnalyzer(ws, opt).AnalyzePair("left", "right")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func fastOptions() Options {
	o := DefaultOptions()
	o.Inputs, o.RunTests = 60, false
	return o
}

// Found by replaying spf13/pflag: one branch added fields to a struct and
// the other removed one, so every printed *FlagSet differed in shape.
func TestStructShapeChangesAreNotBehaviour(t *testing.T) {
	base := map[string]string{"flags.go": `package m

type Set struct {
	Name string
	// options
	// below
	exitErr bool
}

func New(name string) *Set {
	s := &Set{Name: name}
	// done
	return s
}
`}
	left := map[string]string{"flags.go": `package m

type Set struct {
	Name   string
	Sorted bool
	// options
	// below
	exitErr bool
}

func New(name string) *Set {
	s := &Set{Name: name}
	s.Sorted = true
	// done
	return s
}
`}
	right := map[string]string{"flags.go": `package m

type Set struct {
	Name string
	// options
	// below
}

func New(name string) *Set {
	s := &Set{Name: name}
	// done
	return s
}
`}
	r := scenario(t, fastOptions(), base, left, right)
	if len(r.Findings) != 0 {
		t.Fatalf("a change of shape alone is not a conflict: %+v", r.Findings)
	}
	if r.Probed == 0 {
		t.Fatal("New should have been probed")
	}
}

// The method version of the classic semantic conflict: both branches add
// the same member discount in different places, and the merge applies it
// twice. Only the receiver's state shows it: Add returns nothing.
func TestMethodStateConflictIsFound(t *testing.T) {
	base := map[string]string{"cart.go": `package m

type Cart struct {
	items []string
	total int
}

func (c *Cart) Add(item string, price int) {
	c.items = append(c.items, item)
	// pricing
	c.total += price
}
`}
	left := map[string]string{"cart.go": `package m

type Cart struct {
	items []string
	total int
}

func (c *Cart) Add(item string, price int) {
	c.items = append(c.items, item)
	// pricing
	c.total += price - price/10 // members save 10%
}
`}
	right := map[string]string{"cart.go": `package m

type Cart struct {
	items []string
	total int
}

func (c *Cart) Add(item string, price int) {
	price -= price / 10 // members save 10%
	c.items = append(c.items, item)
	// pricing
	c.total += price
}
`}
	r := scenario(t, fastOptions(), base, left, right)
	if r.Status != StatusBehavior {
		t.Fatalf("want a behaviour conflict on Cart.Add, got %s %+v", r.Status, r.Findings)
	}
	if f := r.Findings[0]; f.Kind != KindDuplicate || !strings.Contains(f.Where, "Add") {
		t.Fatalf("want the discount applied twice in Add, got %+v", f)
	}
}
