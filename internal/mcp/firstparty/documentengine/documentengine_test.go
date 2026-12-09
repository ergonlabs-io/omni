package documentengine_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

func TestPinsAndAllPackageSignatures(t *testing.T) {
	p := documentengine.Pinned()
	if !reflect.DeepEqual(p.Node, driver.Pinned().Node) {
		t.Fatal("Node pins differ")
	}
	if !reflect.DeepEqual(p.NPM.Keys, driver.Pinned().NPM.Keys) {
		t.Fatal("registry keys differ")
	}
	if p.CooldownDays != 7 {
		t.Fatalf("cooldown=%d", p.CooldownDays)
	}
	locked, err := documentengine.CheckLockfile(documentengine.Lockfile, documentengine.Package, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(locked) != 124 {
		t.Fatalf("locked %d packages, expected 124 after deduplication", len(locked))
	}
	data, err := os.ReadFile("testdata/signatures.json")
	if err != nil {
		t.Fatal(err)
	}
	var signatures map[string][]nodebundle.Signature
	if err := json.Unmarshal(data, &signatures); err != nil {
		t.Fatal(err)
	}
	// The timestamp of the complete registry preflight, independent of the test clock.
	pinnedAt := time.Date(2026, 11, 4, 18, 34, 46, 594535000, time.UTC)
	// Packages bumped after that preflight, each checked on the day it was bumped.
	bumped := map[string]time.Time{"@hono/node-server": time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC), "hono": time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC), "cross-spawn": time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	for _, l := range locked {
		t.Run(l.Name, func(t *testing.T) {
			r := p.NPM.Packages[l.Name]
			checkedAt := pinnedAt
			if at, ok := bumped[l.Name]; ok {
				checkedAt = at
			}
			if r.Published.IsZero() || r.Published.After(checkedAt.Add(-7*24*time.Hour)) || r.SecurityFix != "" {
				t.Fatalf("cooldown not satisfied: %+v", r)
			}
			if r.License == "" {
				t.Fatal("missing licence")
			}
			if err := nodebundle.VerifySignature(p.NPM.Keys, l, r.Published, signatures[l.Name]); err != nil {
				t.Fatal(err)
			}
		})
	}
	expected := map[string]string{"darwin-amd64": "@napi-rs/canvas-darwin-x64", "darwin-arm64": "@napi-rs/canvas-darwin-arm64", "linux-amd64": "@napi-rs/canvas-linux-x64-gnu", "linux-arm64": "@napi-rs/canvas-linux-arm64-gnu"}
	if len(p.Node.Archives) != 4 || len(p.Bundle) != 4 {
		t.Fatal("missing platform pins")
	}
	for platform, want := range expected {
		b := p.Bundle[platform]
		if !nodebundle.ValidHash(b.Manifest) || !nodebundle.ValidHash(b.Archive) || b.Size <= 0 || b.Unpacked <= b.Size {
			t.Errorf("invalid bundle pin %s: %+v", platform, b)
		}
		list, err := nodebundle.ForPlatform(locked, p, platform)
		if err != nil {
			t.Fatal(err)
		}
		var canvas []string
		for _, l := range list {
			if strings.HasPrefix(l.Name, "@napi-rs/canvas-") {
				canvas = append(canvas, l.Name)
			}
		}
		if !reflect.DeepEqual(canvas, []string{want}) {
			t.Errorf("%s canvas %v, want %s alone", platform, canvas, want)
		}
	}
	if p.NPM.Packages["@betteroffice/fonts"].License != "(Apache-2.0 AND OFL-1.1)" {
		t.Fatal("fonts licences not pinned")
	}
}

func TestOptionalPackagesAndOverridesFailClosed(t *testing.T) {
	for _, mode := range []string{"install script", "link", "nested", "range version", "bad sha512", "override range", "override reason", "override absent", "outside dependent range"} {
		t.Run(mode, func(t *testing.T) {
			var lock map[string]any
			json.Unmarshal(documentengine.Lockfile, &lock)
			entries := lock["packages"].(map[string]any)
			key := "node_modules/@napi-rs/canvas-linux-x64-gnu"
			e := entries[key].(map[string]any)
			var pkg map[string]any
			json.Unmarshal(documentengine.Package, &pkg)
			var p nodebundle.Pins
			json.Unmarshal(documentengine.PinsJSON(), &p)
			switch mode {
			case "install script":
				e["hasInstallScript"] = true
			case "link":
				e["link"] = true
			case "nested":
				entries["node_modules/@napi-rs/canvas/"+key] = e
				delete(entries, key)
			case "range version":
				e["version"] = "^0.1.100"
			case "bad sha512":
				e["integrity"] = "sha512-AAAA"
			case "override range":
				pkg["overrides"].(map[string]any)["@hono/node-server"] = "^2.1.5"
			case "override reason":
				o := p.NPM.Overrides["@hono/node-server"]
				o.Reason = ""
				p.NPM.Overrides["@hono/node-server"] = o
			case "override absent":
				delete(p.NPM.Overrides, "@hono/node-server")
			case "outside dependent range":
				entries["node_modules/@modelcontextprotocol/sdk"].(map[string]any)["dependencies"].(map[string]any)["@hono/node-server"] = "^3.0.0"
			}
			l, _ := json.Marshal(lock)
			j, _ := json.Marshal(pkg)
			if _, err := documentengine.CheckLockfile(l, j, p); err == nil {
				t.Fatal("invalid lockfile/override accepted")
			}
		})
	}
}

func fake(t *testing.T) (documentengine.Bundle, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"bin/node": "mock node\n", "node_modules/@ironcalc/wasm/index.js": "// mock module\n", "NOTICES": "mock notices\n"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0600)
		if name == "bin/node" {
			mode = 0700
		}
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	hash, err := documentengine.WriteManifest(dir, "test-platform")
	if err != nil {
		t.Fatal(err)
	}
	b := documentengine.Bundle{Root: t.TempDir(), Platform: "test-platform", Manifest: hash}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	if err := w.AddFS(os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b, &buf
}
func TestInstallVerifyStageAndTamper(t *testing.T) {
	for _, mode := range []string{"valid", "tampered file", "wrong manifest", "other pin", "added file", "missing file"} {
		t.Run(mode, func(t *testing.T) {
			b, archive := fake(t)
			if err := b.Install(archive); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "tampered file":
				os.WriteFile(filepath.Join(b.Dir(), "bin/node"), []byte("mock Xode\n"), 0700)
			case "wrong manifest":
				os.WriteFile(filepath.Join(b.Dir(), documentengine.ManifestName), []byte("wrong\n"), 0600)
			case "other pin":
				old := b.Dir()
				b.Manifest = strings.Repeat("0", 64)
				if err := os.Rename(old, b.Dir()); err != nil {
					t.Fatal(err)
				}
			case "added file":
				os.WriteFile(filepath.Join(b.Dir(), "extra.js"), []byte("x"), 0600)
			case "missing file":
				os.Remove(filepath.Join(b.Dir(), "NOTICES"))
			}
			into := filepath.Join(t.TempDir(), "launch")
			d, err := b.Stage(into)
			if mode == "valid" {
				if err != nil {
					t.Fatal(err)
				}
				if d.Node != filepath.Join(into, "bin/node") {
					t.Fatal(d)
				}
				if err := b.Verify(); err != nil {
					t.Fatal(err)
				}
			} else {
				if !errors.Is(err, documentengine.ErrNotPinned) {
					t.Fatalf("tampered bundle staged: %v", err)
				}
				if _, err := os.Stat(into); !errors.Is(err, fs.ErrNotExist) {
					t.Fatal("refused stage left files")
				}
				if err := b.Verify(); !errors.Is(err, documentengine.ErrNotPinned) {
					t.Fatalf("verify: %v", err)
				}
			}
		})
	}
}
func TestForThisBuild(t *testing.T) {
	b, err := documentengine.ForThisBuild(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b.Manifest != documentengine.Pinned().Bundle[documentengine.Platform()].Manifest {
		t.Fatal("wrong manifest pin")
	}
	if !strings.Contains(b.Dir(), string(filepath.Separator)+documentengine.DirName+string(filepath.Separator)) {
		t.Fatal("wrong bundle namespace")
	}
	if err := b.Verify(); !errors.Is(err, documentengine.ErrNotInstalled) {
		t.Fatal(err)
	}
}
