package nodebundle

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Prune is the packages a bundle ships when pins.json names packages to leave
// out (npm.prune). Everything is still locked, signature-checked and hash-checked;
// pruning only changes what is extracted into the bundle and listed in its manifest.
//
// What stays is computed from the lockfile: whatever package.json's own
// dependencies reach without passing through a pruned package. A package that
// something kept also needs therefore stays, and the packages only a pruned one
// needed go with it. Dependencies, optional dependencies and peers all count.
func Prune(locked []Locked, pkg []byte, roots []string) (shipped []Locked, pruned []string, err error) {
	if len(roots) == 0 {
		return locked, nil, nil
	}
	var manifest packageJSON
	if err := json.Unmarshal(pkg, &manifest); err != nil {
		return nil, nil, fmt.Errorf("package.json: %w", err)
	}
	byName := map[string]Locked{}
	for _, l := range locked {
		byName[l.Name] = l
	}
	cut := map[string]bool{}
	for _, r := range roots {
		if _, ok := byName[r]; !ok {
			return nil, nil, fmt.Errorf("npm.prune names %s, which isn't locked", r)
		}
		if _, direct := manifest.Dependencies[r]; direct {
			return nil, nil, fmt.Errorf("npm.prune names %s, which package.json asks for itself", r)
		}
		cut[r] = true
	}
	keep := map[string]bool{}
	var walk func(name string)
	walk = func(name string) {
		if keep[name] || cut[name] {
			return
		}
		l, ok := byName[name]
		if !ok {
			return
		}
		keep[name] = true
		for _, deps := range []map[string]string{l.Dependencies, l.OptionalDependencies, l.PeerDependencies} {
			for d := range deps {
				walk(d)
			}
		}
	}
	for name := range manifest.Dependencies {
		walk(name)
	}
	for _, l := range locked {
		if keep[l.Name] {
			shipped = append(shipped, l)
		} else {
			pruned = append(pruned, l.Name)
		}
	}
	slices.Sort(pruned)
	// A named root must really be cut, and something must remain.
	for _, r := range roots {
		if !slices.Contains(pruned, r) {
			return nil, nil, fmt.Errorf("npm.prune: %s is still needed", r)
		}
	}
	return shipped, pruned, nil
}

var importForms = []*regexp.Regexp{
	regexp.MustCompile(`\bfrom\s*["']([^"']+)["']`),
	regexp.MustCompile(`\bimport\s*["']([^"']+)["']`),
	regexp.MustCompile(`\bimport\s*\(\s*["']([^"']+)["']\s*\)`),
	regexp.MustCompile(`\brequire\s*\(\s*["']([^"']+)["']\s*\)`),
	regexp.MustCompile(`\bimport\.meta\.resolve\s*\(\s*["']([^"']+)["']\s*\)`),
}

// Specifiers is every module name a JavaScript file names as a string literal:
// static imports, re-exports, import(), require() and import.meta.resolve().
// It reads text, so it can't see a name built at run time.
func Specifiers(src []byte) []string {
	seen := map[string]bool{}
	var out []string
	for _, re := range importForms {
		for _, m := range re.FindAllSubmatch(src, -1) {
			if s := string(m[1]); !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	slices.Sort(out)
	return out
}

// PackageOf splits a bare specifier into its package name and the subpath
// ("." for the package itself). Relative, absolute and node: names have no package.
func PackageOf(spec string) (name, sub string, ok bool) {
	if spec == "" || strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "node:") || strings.HasPrefix(spec, "#") {
		return "", "", false
	}
	spec = strings.TrimSuffix(spec, "/")
	parts := strings.SplitN(spec, "/", 3)
	if strings.HasPrefix(spec, "@") {
		if len(parts) < 2 {
			return "", "", false
		}
		name = parts[0] + "/" + parts[1]
		if len(parts) == 3 {
			return name, "./" + parts[2], true
		}
		return name, ".", true
	}
	name = parts[0]
	if len(parts) > 1 {
		return name, "./" + strings.Join(parts[1:], "/"), true
	}
	return name, ".", true
}
