package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// LicencesName is the file beside a bundle's pins that says where the licence texts
// come from that a bundle can't take from its packages' own files: a package whose
// tarball has none, and what is compiled into a native or WASM file, whose notices a
// package's own licence doesn't give. The texts it names from the repository live in
// the folder LicenceTexts beside it, and go into the bundle's LicencesDir.
const (
	LicencesName = "licences.json"
	LicenceTexts = "licences"
	LicencesDir  = "LICENSES"
)

// Licences is a bundle's licences.json.
type Licences struct {
	// Packages is by package name, or a path.Match pattern of one: what covers a
	// package whose tarball holds no licence file at its root.
	Packages map[string]Cover `json:"packages"`
	// Compiled is by a file's path in the bundle, or a pattern of one: the notices of
	// what is built into a native (.node) or WASM (.wasm) file. Every such file needs
	// an entry, even when its package's licence covers it all.
	Compiled map[string]Cover `json:"compiled"`
}

// Cover is the texts that cover one thing, and what is known to be missing.
type Cover struct {
	// Texts are files in the bundle (node_modules/...), or in LicenceTexts by name.
	Texts []string `json:"texts,omitempty"`
	// Missing says which texts this should have and doesn't, because none is to hand
	// offline. The build goes on and says so; TestBundleLicencesHaveNoGaps fails.
	Missing string `json:"missing,omitempty"`
	// Why is what the texts are, for a reader of licences.json.
	Why string `json:"why,omitempty"`
}

// ReadLicences reads the licences.json in dir. A bundle with none has nothing
// covered beyond its packages' own files.
func ReadLicences(dir string) (Licences, error) {
	var l Licences
	b, err := os.ReadFile(filepath.Join(dir, LicencesName))
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return l, fmt.Errorf("%s: %w", LicencesName, err)
	}
	for _, m := range []map[string]Cover{l.Packages, l.Compiled} {
		for key, c := range m {
			if _, err := path.Match(key, ""); err != nil {
				return l, fmt.Errorf("%s: %q isn't a pattern: %w", LicencesName, key, err)
			}
			if len(c.Texts) == 0 && c.Missing == "" {
				return l, fmt.Errorf("%s: %q names no text and nothing missing", LicencesName, key)
			}
		}
	}
	return l, nil
}

// Gaps are what licences.json says is missing, by what it is about.
func (l Licences) Gaps() []string {
	var out []string
	for _, m := range []map[string]Cover{l.Packages, l.Compiled} {
		for key, c := range m {
			if c.Missing != "" {
				out = append(out, key+": "+c.Missing)
			}
		}
	}
	slices.Sort(out)
	return out
}

// licenceFile is a file at a package's root that holds its licence, by name.
var licenceFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying)([-._][^/]*)?$`)

// compiledFile is a file whose code was compiled from sources its package doesn't
// carry, so its notices are a matter of their own.
func compiledFile(name string) bool {
	return strings.HasSuffix(name, ".wasm") || strings.HasSuffix(name, ".node")
}

// cover is the entry of m whose key is name, or else the one pattern that matches it.
func cover(m map[string]Cover, name string) (Cover, bool) {
	if c, ok := m[name]; ok {
		return c, true
	}
	var found []string
	for key := range m {
		if ok, _ := path.Match(key, name); ok {
			found = append(found, key)
		}
	}
	if len(found) != 1 {
		return Cover{}, false
	}
	return m[found[0]], true
}

// addLicences checks that a laid-out bundle in dir has a licence text for each of
// packages and notices for every compiled file, and copies the texts licences.json
// names from texts into the bundle's LicencesDir. Anything with no text and no
// entry fails the build. It returns what licences.json says is missing.
func addLicences(dir string, l Licences, texts string, packages []string) (gaps []string, err error) {
	return licences(dir, l, texts, packages, true)
}

// CheckLicences is addLicences on a bundle already built, which it doesn't change.
func CheckLicences(dir string, l Licences, texts string, packages []string) (gaps []string, err error) {
	return licences(dir, l, texts, packages, false)
}

func licences(dir string, l Licences, texts string, packages []string, write bool) (gaps []string, err error) {
	var errs []error
	need := map[string]bool{}
	take := func(what string, c Cover) {
		for _, t := range c.Texts {
			if strings.HasPrefix(t, "node_modules/") {
				if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(t))); err != nil {
					errs = append(errs, fmt.Errorf("%s: its notices %s aren't in the bundle", what, t))
				}
				continue
			}
			if !fs.ValidPath(t) || strings.Contains(t, "/") {
				errs = append(errs, fmt.Errorf("%s: %q isn't a file in %s", what, t, LicenceTexts))
				continue
			}
			need[t] = true
		}
		if c.Missing != "" {
			gaps = append(gaps, what+": "+c.Missing)
		}
	}
	for _, name := range packages {
		entries, err := os.ReadDir(filepath.Join(dir, "node_modules", filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		own := slices.ContainsFunc(entries, func(e os.DirEntry) bool { return !e.IsDir() && licenceFile.MatchString(e.Name()) })
		c, ok := cover(l.Packages, name)
		switch {
		case ok:
			take(name, c)
		case !own:
			errs = append(errs, fmt.Errorf("%s has no licence file, and %s names no text for it", name, LicencesName))
		}
	}
	err = filepath.WalkDir(dir, func(at string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !compiledFile(d.Name()) {
			return err
		}
		rel, err := filepath.Rel(dir, at)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		c, ok := cover(l.Compiled, rel)
		if !ok {
			errs = append(errs, fmt.Errorf("%s is compiled code, and %s doesn't say whose notices cover what is built into it", rel, LicencesName))
			return nil
		}
		take(rel, c)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, t := range slices.Sorted(func(yield func(string) bool) {
		for t := range need {
			if !yield(t) {
				return
			}
		}
	}) {
		b, err := os.ReadFile(filepath.Join(texts, t))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s names %s, which can't be read: %w", LicencesName, t, err))
			continue
		}
		if !write {
			continue
		}
		if err := os.MkdirAll(filepath.Join(dir, LicencesDir), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, LicencesDir, t), b, 0o644); err != nil {
			return nil, err
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	slices.Sort(gaps)
	return gaps, nil
}
