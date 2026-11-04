package firstparty_test

import (
	"context"
	"errors"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func installDocumentEngine(t *testing.T, r *rig) (*firstparty.Launcher, documentengine.Bundle) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	node, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(r.root, "build")
	for path, body := range map[string][]byte{documentengine.NodePath: node, driverScript: []byte("// mock server\n")} {
		p := filepath.Join(build, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := documentengine.WriteManifest(build, documentengine.Platform())
	if err != nil {
		t.Fatal(err)
	}
	b := documentengine.Bundle{Root: r.root, Platform: documentengine.Platform(), Manifest: sum}
	if err := os.MkdirAll(filepath.Dir(b.Dir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(build, b.Dir()); err != nil {
		t.Fatal(err)
	}
	def := firstparty.Definition{Name: name, Script: driverScript, Bundle: nodebundle.DocumentEngine, Level: enablement.Mock, Args: []string{"mock-arg"}}
	l := firstparty.New(firstparty.Options{Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def}, DocumentEngine: b, Enabled: func() []string { return *r.on.Load() }})
	t.Cleanup(l.Close)
	return l, b
}

func TestDocumentLaunchUsesCheckedCopy(t *testing.T) {
	r := newRig(t)
	l, b := installDocumentEngine(t, r)
	p := r.launch(t, l)
	got := firstpartytest.Whoami(t, p)
	staged := filepath.Join(filepath.Dir(p.Socket()), "engine")
	if exe, _ := filepath.EvalSymlinks(got.Executable); exe != filepath.Join(staged, "bin", "node") {
		t.Fatalf("ran %s, expected staged Node", got.Executable)
	}
	p.Stop()
	r.empty(t)
	if err := b.Verify(); err != nil {
		t.Fatal(err)
	}
}
func TestDocumentLaunchRefusesTamperAndWrongManifest(t *testing.T) {
	for _, mode := range []string{"tampered file", "wrong manifest"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t)
			l, b := installDocumentEngine(t, r)
			if mode == "tampered file" {
				if err := os.WriteFile(filepath.Join(b.Dir(), driverScript), []byte("// tampered\n"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(b.Dir(), documentengine.ManifestName), []byte("wrong manifest\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := l.Launch(context.Background(), name)
			if !errors.Is(err, documentengine.ErrNotPinned) || !strings.Contains(err.Error(), "won't run") {
				t.Fatalf("expected refusal, got %v", err)
			}
			r.empty(t)
		})
	}
}
