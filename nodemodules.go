package clash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// nodeModulesCaches are written by tools as they run. They are not linked, so
// each checkout gets its own and the project's node_modules stays untouched.
var nodeModulesCaches = map[string]bool{".vite": true, ".vite-temp": true, ".vitest": true, ".vitest-cache": true, ".cache": true}

// linkNodeModules gives a checkout the npm packages installed in src, and in
// any node_modules up to two levels below src's parent (workspaces).
func (w *Workspace) linkNodeModules(src, dir string) error {
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	root := filepath.Dir(src)
	for _, pat := range []string{"*/node_modules", "*/*/node_modules"} {
		m, _ := filepath.Glob(filepath.Join(root, pat))
		for _, nm := range m {
			rel, _ := filepath.Rel(root, nm)
			if strings.Contains(filepath.Dir(rel), "node_modules") || !fileExists(dir, filepath.Dir(rel)) || fileExists(dir, rel) {
				continue
			}
			if err := w.linkPackages(root, nm, dir, filepath.Join(dir, rel)); err != nil {
				return err
			}
		}
	}
	if fileExists(dir, "node_modules") {
		return nil
	}
	return w.linkPackages(root, src, dir, filepath.Join(dir, "node_modules"))
}

// linkPackages fills dst, a node_modules of the checkout dir, with one link
// per package of from, a node_modules of the project at root.
//
// npm, yarn and pnpm install a monorepo's own packages as links to their
// source. Linking node_modules as a whole would send those imports to the
// project's working tree, so every version would be checked against the same
// copy of the package. They are pointed at the checkout instead.
func (w *Workspace) linkPackages(root, from, dir, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if nodeModulesCaches[name] {
			continue
		}
		src := filepath.Join(from, name)
		if strings.HasPrefix(name, "@") {
			if st, err := os.Stat(src); err == nil && st.IsDir() {
				if err := w.linkPackages(root, src, dir, filepath.Join(dst, name)); err != nil {
					return err
				}
				continue
			}
		}
		if e.Type()&os.ModeSymlink != 0 {
			if rel, ok := workspacePackage(root, src); ok {
				own := filepath.Join(dir, rel)
				if !fileExists(own, "package.json") {
					continue // this version does not have the package
				}
				if missingBuild(filepath.Join(root, rel), own) {
					w.builtMu.Lock()
					w.built[filepath.ToSlash(rel)] = packageName(own)
					w.builtMu.Unlock()
				} else {
					src = own
				}
			}
		}
		if err := os.Symlink(src, filepath.Join(dst, name)); err != nil {
			return err
		}
	}
	return nil
}

// workspacePackage reports the project directory a link in node_modules
// leads to, if it is one of the project's own packages.
func workspacePackage(root, link string) (string, bool) {
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return "", false
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "node_modules" {
			return "", false
		}
	}
	return rel, true
}

// BuiltPackages lists workspace packages (directory → name) that others
// import through build output that is not in git, such as dist/. Clash does
// not run a project's build scripts, so those imports use the copy built in
// the working tree whatever the version.
func (w *Workspace) BuiltPackages() map[string]string {
	w.builtMu.Lock()
	defer w.builtMu.Unlock()
	out := map[string]string{}
	for k, v := range w.built {
		out[k] = v
	}
	return out
}

// missingBuild reports whether an entry point of the package exists in the
// project's working tree but not in the checkout.
func missingBuild(project, checkout string) bool {
	for _, e := range entryPoints(checkout) {
		if fileExists(project, e) && !fileExists(checkout, e) {
			return true
		}
	}
	return false
}

func entryPoints(pkg string) []string {
	var m map[string]any
	b, _ := os.ReadFile(filepath.Join(pkg, "package.json"))
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			if !strings.Contains(v, "*") {
				out = append(out, filepath.FromSlash(v))
			}
		case map[string]any:
			for _, k := range sortedKeys(v) {
				walk(v[k])
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	for _, k := range []string{"main", "module", "types", "typings", "exports"} {
		walk(m[k])
	}
	return out
}

func packageName(pkg string) string {
	var m struct{ Name string }
	b, _ := os.ReadFile(filepath.Join(pkg, "package.json"))
	if json.Unmarshal(b, &m) != nil || m.Name == "" {
		return filepath.Base(pkg)
	}
	return m.Name
}
