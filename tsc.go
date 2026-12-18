package clash

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const tscTimeout = 3 * time.Minute

var (
	tscDiagRe    = regexp.MustCompile(`^(.+?)\((\d+),(\d+)\): error (TS\d+): (.*)$`)
	tscGlobalRe  = regexp.MustCompile(`^error (TS\d+): (.*)$`)
	tscExtendsRe = regexp.MustCompile(`"extends"\s*:\s*"([^"]+)"`)
	tscScopeRe   = regexp.MustCompile(`"(include|files)"\s*:`)
	errPosRe     = regexp.MustCompile(`^\d+:\d+: `)
)

func tscBinary(dir string) string {
	p := filepath.Join(dir, "node_modules", ".bin", "tsc")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// tsProjects finds the tsconfig.json files to check, at most two levels deep.
// A config that only serves as a base for the others is not a project.
func tsProjects(dir string) []string {
	var found []string
	for _, pat := range []string{"tsconfig.json", "*/tsconfig.json", "*/*/tsconfig.json"} {
		m, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, p := range m {
			rel, _ := filepath.Rel(dir, p)
			rel = filepath.ToSlash(rel)
			if !skippedPath(rel) {
				found = append(found, rel)
			}
		}
	}
	extended := map[string]bool{}
	scoped := map[string]bool{}
	for _, f := range found {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		scoped[f] = tscScopeRe.Match(b)
		if m := tscExtendsRe.FindSubmatch(b); m != nil && strings.HasPrefix(string(m[1]), ".") {
			t := filepath.ToSlash(filepath.Join(filepath.Dir(f), string(m[1])))
			if !strings.HasSuffix(t, ".json") {
				t += ".json"
			}
			extended[t] = true
		}
	}
	var out []string
	for _, f := range found {
		pkg := fileExists(dir, filepath.Join(filepath.Dir(f), "package.json"))
		if scoped[f] || (pkg && !extended[f]) {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

func skippedPath(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if tsSkipDirs[part] || strings.HasPrefix(part, ".") {
			return true
		}
	}
	return false
}

// TypeCheck runs `tsc --noEmit` on every project in a checkout and returns
// its errors by file, one "line:col: TSxxxx: message" per line. It returns
// nil, false when the checkout has no tsc or no project to check.
func TypeCheck(dir string) (map[string]string, bool) {
	tsc := tscBinary(dir)
	projects := tsProjects(dir)
	if tsc == "" || len(projects) == 0 {
		return nil, false
	}
	byFile := map[string][]string{}
	seen := map[string]bool{}
	for _, proj := range projects {
		out, err := runTSC(dir, tsc, proj)
		out = relativeToCheckout(out, dir)
		if err != nil {
			byFile["(type check "+proj+")"] = []string{err.Error() + ": " + firstLines(out, 4)}
			continue
		}
		for file, errs := range parseTSCOutput(out, proj) {
			for _, e := range errs {
				if !seen[file+"\x00"+e] { // projects that share files report them twice
					seen[file+"\x00"+e] = true
					byFile[file] = append(byFile[file], e)
				}
			}
		}
	}
	res := map[string]string{}
	for f, errs := range byFile {
		res[f] = strings.Join(errs, "\n")
	}
	return res, true
}

func runTSC(dir, tsc, project string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tscTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, tsc, "--noEmit", "--pretty", "false", "-p", project)
	cmd.Dir = dir
	inOwnGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return out.String(), fmt.Errorf("tsc -p %s timed out after %s", project, tscTimeout)
	}
	if _, exit := err.(*exec.ExitError); exit && strings.Contains(out.String(), "error TS") {
		err = nil // errors are reported in the output
	}
	return out.String(), err
}

// relativeToCheckout strips the checkout's path from messages, so the same
// error reads the same in every checkout.
func relativeToCheckout(out, dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		out = strings.ReplaceAll(out, real+string(filepath.Separator), "")
	}
	return strings.ReplaceAll(out, dir+string(filepath.Separator), "")
}

// parseTSCOutput groups tsc diagnostics by file. Errors without a file are
// charged to the project's tsconfig; continuation lines are dropped.
func parseTSCOutput(out, project string) map[string][]string {
	res := map[string][]string{}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimRight(l, "\r")
		if m := tscDiagRe.FindStringSubmatch(l); m != nil {
			f := filepath.ToSlash(strings.TrimPrefix(m[1], "./"))
			res[f] = append(res[f], m[2]+":"+m[3]+": "+m[4]+": "+m[5])
		} else if m := tscGlobalRe.FindStringSubmatch(l); m != nil {
			res[project] = append(res[project], m[1]+": "+m[2])
		}
	}
	return res
}

// errorCounts counts a unit's errors by identity: the message without its
// position, so errors that only moved are the same error.
func errorCounts(errs string) map[string]int {
	c := map[string]int{}
	for _, l := range strings.Split(errs, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			c[errPosRe.ReplaceAllString(l, "")]++
		}
	}
	return c
}

// newErrors returns the merge's errors that neither branch brings with it:
// more of an identity than left and right add to base between them.
func newErrors(base, left, right, merge string) []string {
	b, l, r := errorCounts(base), errorCounts(left), errorCounts(right)
	extra := map[string]int{}
	for id, n := range errorCounts(merge) {
		if x := n - max(l[id]+r[id]-b[id], l[id], r[id]); x > 0 {
			extra[id] = x
		}
	}
	var out []string
	for _, line := range strings.Split(merge, "\n") {
		id := errPosRe.ReplaceAllString(strings.TrimSpace(line), "")
		if extra[id] > 0 {
			extra[id]--
			out = append(out, line)
		}
	}
	return out
}
