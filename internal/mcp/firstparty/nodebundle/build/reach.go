package build

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

// checkReach fails if any of entries (bare specifiers, as the engine script names
// them) can reach a pruned package through the JavaScript files in dir/node_modules.
// It follows string-literal imports across relative files and into other shipped
// packages, using each package's "exports" (import, node, default) or "main".
//
// It reads source text. It cannot see a module name built at run time, a
// createRequire call on a computed path, or an import in a file type it doesn't
// read; those, and anything it could not resolve, come back as notes so that the
// build says what it did not follow.
func checkReach(dir string, entries []string, pruned []string) (notes []string, err error) {
	cut := map[string]bool{}
	for _, p := range pruned {
		cut[p] = true
	}
	type item struct{ file, from string }
	seenFile := map[string]bool{}
	var queue []item
	enter := func(spec, from string) error {
		name, sub, ok := nodebundle.PackageOf(spec)
		if !ok {
			return nil
		}
		if cut[name] {
			return fmt.Errorf("%s imports %q, but %s is pruned from the bundle", from, spec, name)
		}
		pkgDir := filepath.Join(dir, "node_modules", filepath.FromSlash(name))
		file, ok := resolveExport(pkgDir, sub)
		if !ok {
			if _, err := os.Stat(pkgDir); err == nil {
				notes = append(notes, fmt.Sprintf("%s: not followed from %s (no JavaScript entry for %s)", spec, from, sub))
			}
			return nil
		}
		queue = append(queue, item{file, from + " > " + spec})
		return nil
	}
	for _, e := range entries {
		if err := enter(e, "the engine script"); err != nil {
			return nil, err
		}
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		if seenFile[it.file] {
			continue
		}
		seenFile[it.file] = true
		switch filepath.Ext(it.file) {
		case ".js", ".mjs", ".cjs":
		default:
			continue
		}
		src, err := os.ReadFile(it.file)
		if err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(dir, it.file)
		for _, spec := range nodebundle.Specifiers(src) {
			if strings.HasPrefix(spec, ".") {
				// Native binaries (and the platform ones left out of the bundle)
				// hold no imports to follow.
				if ext := filepath.Ext(spec); ext == ".node" || ext == ".wasm" || ext == ".json" {
					continue
				}
				next, ok := resolveFile(filepath.Join(filepath.Dir(it.file), filepath.FromSlash(spec)))
				if !ok {
					notes = append(notes, fmt.Sprintf("%s: relative %s not found", filepath.ToSlash(rel), spec))
					continue
				}
				queue = append(queue, item{next, it.from})
				continue
			}
			if err := enter(spec, filepath.ToSlash(rel)+" (via "+it.from+")"); err != nil {
				return nil, err
			}
		}
	}
	slices.Sort(notes)
	return slices.Compact(notes), nil
}

func resolveFile(p string) (string, bool) {
	for _, c := range []string{p, p + ".js", p + ".mjs", p + ".cjs", filepath.Join(p, "index.js")} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, true
		}
	}
	return "", false
}

// resolveExport is the file a package's subpath names for an ES import.
func resolveExport(pkgDir, sub string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if err != nil {
		return "", false
	}
	var pj struct {
		Main    string          `json:"main"`
		Module  string          `json:"module"`
		Exports json.RawMessage `json:"exports"`
	}
	if json.Unmarshal(raw, &pj) != nil {
		return "", false
	}
	if len(pj.Exports) > 0 {
		var m map[string]json.RawMessage
		if json.Unmarshal(pj.Exports, &m) == nil && len(m) > 0 && strings.HasPrefix(firstKey(m), ".") {
			t, ok := m[sub]
			if !ok {
				return "", false
			}
			return targetFile(pkgDir, t)
		}
		if sub == "." {
			return targetFile(pkgDir, pj.Exports)
		}
		return "", false
	}
	if sub != "." {
		return resolveFile(filepath.Join(pkgDir, filepath.FromSlash(sub)))
	}
	for _, m := range []string{pj.Module, pj.Main, "index.js"} {
		if m == "" {
			continue
		}
		if f, ok := resolveFile(filepath.Join(pkgDir, filepath.FromSlash(m))); ok {
			return f, true
		}
	}
	return "", false
}

func firstKey(m map[string]json.RawMessage) string {
	for k := range m {
		return k
	}
	return ""
}

// targetFile picks the file an exports target names, trying the conditions an
// ES import under Node meets, in order.
func targetFile(pkgDir string, t json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(t, &s) == nil {
		return resolveFile(filepath.Join(pkgDir, filepath.FromSlash(path.Clean(s))))
	}
	var conds map[string]json.RawMessage
	if json.Unmarshal(t, &conds) != nil {
		return "", false
	}
	for _, c := range []string{"import", "node", "default", "require"} {
		if v, ok := conds[c]; ok {
			if f, ok := targetFile(pkgDir, v); ok {
				return f, true
			}
		}
	}
	return "", false
}
