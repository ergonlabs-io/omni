package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, text string) {
	t.Helper()
	at := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A bundle builds only when every package has a licence text and every compiled file
// has notices: its own, one licences.json names, or a gap licences.json says is
// missing, which the build reports.
func TestABundleWithoutALicenceTextFails(t *testing.T) {
	dir, texts := t.TempDir(), t.TempDir()
	writeFile(t, dir, "node_modules/bare/index.js", "")
	writeFile(t, dir, "node_modules/@s/native-darwin-arm64/lib.darwin-arm64.node", "")
	writeFile(t, dir, "node_modules/own/LICENSE.md", "own terms")
	writeFile(t, dir, "node_modules/own/NOTICES.md", "what is in it")
	writeFile(t, dir, "node_modules/own/dist/x_bg.wasm", "")
	packages := []string{"bare", "@s/native-darwin-arm64", "own"}

	_, err := addLicences(dir, Licences{}, texts, packages)
	for _, want := range []string{"bare has no licence file", "@s/native-darwin-arm64 has no licence file", "node_modules/own/dist/x_bg.wasm is compiled code", "lib.darwin-arm64.node is compiled code"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no licences: want %q in %v", want, err)
		}
	}
	if err != nil && strings.Contains(err.Error(), "own has no licence") {
		t.Errorf("a package with its own LICENSE.md was refused: %v", err)
	}

	l := Licences{
		Packages: map[string]Cover{
			"bare":        {Missing: "bare's MIT text"},
			"@s/native-*": {Texts: []string{"native.LICENSE"}},
		},
		Compiled: map[string]Cover{
			"node_modules/own/dist/*.wasm":        {Texts: []string{"node_modules/own/NOTICES.md"}},
			"node_modules/@s/native-*/lib.*.node": {Texts: []string{"native.LICENSE"}, Missing: "the engine's BSD text"},
		},
	}
	if _, err := addLicences(dir, l, texts, packages); err == nil || !strings.Contains(err.Error(), "native.LICENSE, which can't be read") {
		t.Fatalf("a text that isn't there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, LicencesDir)); err == nil {
		t.Error("a failed build wrote texts")
	}
	writeFile(t, texts, "native.LICENSE", "native terms")
	if gaps, err := CheckLicences(dir, l, texts, packages); err != nil || len(gaps) != 2 {
		t.Fatalf("check: %v %v", gaps, err)
	}
	if _, err := os.Stat(filepath.Join(dir, LicencesDir)); err == nil {
		t.Error("a check wrote texts")
	}
	gaps, err := addLicences(dir, l, texts, packages)
	if err != nil {
		t.Fatal(err)
	}
	if len(gaps) != 2 || gaps[0] != "bare: bare's MIT text" || !strings.Contains(gaps[1], "lib.darwin-arm64.node: the engine's BSD text") {
		t.Errorf("gaps: %q", gaps)
	}
	if b, err := os.ReadFile(filepath.Join(dir, LicencesDir, "native.LICENSE")); err != nil || string(b) != "native terms" {
		t.Errorf("the text wasn't copied: %q %v", b, err)
	}

	// Notices in the bundle that aren't there fail it too.
	l.Compiled["node_modules/own/dist/*.wasm"] = Cover{Texts: []string{"node_modules/own/THIRD-PARTY.md"}}
	if _, err := addLicences(dir, l, texts, packages); err == nil || !strings.Contains(err.Error(), "THIRD-PARTY.md aren't in the bundle") {
		t.Errorf("missing notices in the bundle: %v", err)
	}
}

// bundleDirs are the two Node bundles, by where their pins are.
var bundleDirs = map[string]string{
	"document-engine": "../../documentengine",
	"browser-driver":  "../../driver",
}

// Every licence text the bundles need is there. Each gap licences.json lists is a
// text that should be in the bundle and isn't, so this fails while there is one.
func TestBundleLicencesHaveNoGaps(t *testing.T) {
	for name, dir := range bundleDirs {
		t.Run(name, func(t *testing.T) {
			l, err := ReadLicences(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range []map[string]Cover{l.Packages, l.Compiled} {
				for key, c := range m {
					for _, text := range c.Texts {
						if strings.HasPrefix(text, "node_modules/") {
							continue
						}
						if _, err := os.Stat(filepath.Join(dir, LicenceTexts, text)); err != nil {
							t.Errorf("%s names %s: %v", key, text, err)
						}
					}
				}
			}
			for _, g := range l.Gaps() {
				t.Errorf("licence text missing from the %s bundle: %s", name, g)
			}
		})
	}
}

// The bundles last built, where make browser-driver and make document-engine left
// them, need nothing licences.json doesn't cover. This runs without a rebuild: it
// reads what is built, and writes nothing.
func TestBuiltBundlesHaveNoUndeclaredLicences(t *testing.T) {
	found := false
	for name, dir := range bundleDirs {
		built, _ := filepath.Glob(filepath.Join("..", "..", "..", "..", "..", "dist", name, "*-*", "node_modules"))
		for _, modules := range built {
			found = true
			t.Run(name+"/"+filepath.Base(filepath.Dir(modules)), func(t *testing.T) {
				l, err := ReadLicences(dir)
				if err != nil {
					t.Fatal(err)
				}
				var packages []string
				entries, err := os.ReadDir(modules)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					if !strings.HasPrefix(e.Name(), "@") {
						packages = append(packages, e.Name())
						continue
					}
					scoped, err := os.ReadDir(filepath.Join(modules, e.Name()))
					if err != nil {
						t.Fatal(err)
					}
					for _, s := range scoped {
						packages = append(packages, e.Name()+"/"+s.Name())
					}
				}
				if _, err := CheckLicences(filepath.Dir(modules), l, filepath.Join(dir, LicenceTexts), packages); err != nil {
					t.Error(err)
				}
			})
		}
	}
	if !found {
		t.Skip("no bundle is built in dist: run make browser-driver or make document-engine")
	}
}
