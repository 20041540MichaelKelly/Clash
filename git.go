package clash

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Git runs git commands against one repository.
type Git struct {
	Dir string
}

func (g Git) run(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = g.Dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// Resolve turns a ref into a commit id.
func (g Git) Resolve(ref string) (string, error) {
	return g.run("rev-parse", "--verify", ref+"^{commit}")
}

func (g Git) MergeBase(a, b string) (string, error) {
	return g.run("merge-base", a, b)
}

// MergeResult is a merge computed without touching any working tree.
type MergeResult struct {
	Commit    string   // synthetic merge commit (empty if conflicted)
	Conflicts []string // files with textual conflicts
}

// VirtualMerge merges two commits in memory with `git merge-tree` and, if it
// is clean, records a dangling merge commit so the result can be checked out.
func (g Git) VirtualMerge(a, b string) (MergeResult, error) {
	cmd := exec.Command("git", "merge-tree", "--write-tree", "--name-only", "--no-messages", a, b)
	cmd.Dir = g.Dir
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			var files []string
			for _, l := range lines[1:] {
				if l = strings.TrimSpace(l); l != "" {
					files = append(files, l)
				}
			}
			return MergeResult{Conflicts: files}, nil
		}
		return MergeResult{}, fmt.Errorf("git merge-tree: %v", err)
	}
	tree := lines[0]
	commit, err := g.run("-c", "user.name=clash", "-c", "user.email=clash@localhost",
		"commit-tree", tree, "-p", a, "-p", b, "-m", "clash virtual merge")
	if err != nil {
		return MergeResult{}, err
	}
	return MergeResult{Commit: commit}, nil
}

// Checkout materialises a commit into a fresh directory with `git archive`,
// which is faster and leaves no worktree bookkeeping behind.
func (g Git) Checkout(commit, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	archive := exec.Command("git", "archive", "--format=tar", commit)
	archive.Dir = g.Dir
	untar := exec.Command("tar", "-x", "-C", dir)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	untar.Stdin = pipe
	var errb bytes.Buffer
	untar.Stderr = &errb
	if err := untar.Start(); err != nil {
		return err
	}
	if err := archive.Run(); err != nil {
		return fmt.Errorf("git archive %s: %w", commit, err)
	}
	if err := untar.Wait(); err != nil {
		return fmt.Errorf("tar: %v %s", err, errb.String())
	}
	return nil
}

// Subject returns a commit's first line, for reports.
func (g Git) Subject(ref string) string {
	s, _ := g.run("log", "-1", "--format=%s", ref)
	return s
}

// Workspace hands out checkouts, one per commit, reused across pairs.
type Workspace struct {
	Git  Git
	Root string
	dirs map[string]string
}

func NewWorkspace(g Git) (*Workspace, error) {
	root, err := os.MkdirTemp("", "clash-")
	if err != nil {
		return nil, err
	}
	return &Workspace{Git: g, Root: root, dirs: map[string]string{}}, nil
}

func (w *Workspace) Dir(commit string) (string, error) {
	if d, ok := w.dirs[commit]; ok {
		return d, nil
	}
	d := filepath.Join(w.Root, commit[:12])
	if err := w.Git.Checkout(commit, d); err != nil {
		return "", err
	}
	w.dirs[commit] = d
	return d, nil
}

func (w *Workspace) Close() { os.RemoveAll(w.Root) }
