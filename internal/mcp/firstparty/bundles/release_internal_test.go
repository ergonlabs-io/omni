package bundles

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

// builtDist writes, under a new dist, every archive the bundle builds leave, and
// pins that pin exactly those bytes.
func builtDist(t *testing.T) (string, map[nodebundle.Kind]map[string]nodebundle.Built) {
	t.Helper()
	dist := t.TempDir()
	pins := map[nodebundle.Kind]map[string]nodebundle.Built{}
	for _, kind := range []nodebundle.Kind{nodebundle.BrowserDriver, nodebundle.DocumentEngine, nodebundle.NodeRuntime} {
		pins[kind] = map[string]nodebundle.Built{}
		for _, p := range Platforms {
			body := []byte(string(kind) + " for " + p)
			sum := sha256.Sum256(body)
			pins[kind][p] = nodebundle.Built{Archive: hex.EncodeToString(sum[:]), Size: int64(len(body))}
		}
	}
	for _, dir := range BuiltDirs {
		os.MkdirAll(filepath.Join(dist, string(dir)), 0o755)
		for _, kind := range []nodebundle.Kind{dir, nodebundle.NodeRuntime} {
			for _, p := range Platforms {
				name := nodebundle.Bundle{Kind: kind, Platform: p}.ArchiveName()
				body := []byte(string(kind) + " for " + p)
				if err := os.WriteFile(filepath.Join(dist, string(dir), name), body, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return dist, pins
}

func TestCheckBuiltPassesThePinnedArchives(t *testing.T) {
	dist, pins := builtDist(t)
	if err := checkBuilt(dist, pins); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dist, "checksums.txt")); err == nil {
		t.Fatal("the check needs no checksums.txt, so the test must not write one")
	}
}

func TestCheckBuiltRefusesAStaleArchive(t *testing.T) {
	dist, pins := builtDist(t)
	// The pin moved on, and the archive was built before it did.
	newer := []byte("browser-driver for linux-arm64, rebuilt")
	sum := sha256.Sum256(newer)
	pins[nodebundle.BrowserDriver]["linux-arm64"] = nodebundle.Built{Archive: hex.EncodeToString(sum[:]), Size: int64(len(newer))}
	err := checkBuilt(dist, pins)
	if err == nil {
		t.Fatal("a stale archive passed")
	}
	want := filepath.Join(dist, "browser-driver", "browser-driver-linux-arm64.tar.gz") + " is stale"
	if !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "make browser-driver builds it") {
		t.Errorf("got %v", err)
	}
}

func TestCheckBuiltRefusesATamperedArchive(t *testing.T) {
	for _, tc := range []struct{ dir, name string }{
		{"document-engine", "document-engine-darwin-arm64.tar.gz"},
		// Each build's own copy of the Node runtime is checked, not only one of them.
		{"document-engine", "node-runtime-linux-amd64.tar.gz"},
		{"browser-driver", "node-runtime-darwin-amd64.tar.gz"},
	} {
		t.Run(tc.dir+"/"+tc.name, func(t *testing.T) {
			dist, pins := builtDist(t)
			path := filepath.Join(dist, tc.dir, tc.name)
			b, _ := os.ReadFile(path)
			b[0] ^= 1 // same size, other bytes
			os.WriteFile(path, b, 0o644)
			err := checkBuilt(dist, pins)
			if err == nil || !strings.Contains(err.Error(), path+" is ") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestCheckBuiltRefusesAMissingArchive(t *testing.T) {
	dist, pins := builtDist(t)
	path := filepath.Join(dist, "document-engine", "document-engine-linux-amd64.tar.gz")
	os.Remove(path)
	err := checkBuilt(dist, pins)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("got %v", err)
	}
}

func TestCheckBuiltRefusesAnArchiveNothingPins(t *testing.T) {
	dist, pins := builtDist(t)
	delete(pins[nodebundle.NodeRuntime], "darwin-arm64")
	err := checkBuilt(dist, pins)
	if err == nil || !strings.Contains(err.Error(), "pins.json pins no archive") {
		t.Fatalf("got %v", err)
	}
}

// This build's real pins refuse what isn't the pinned archive.
func TestCheckBuiltUsesThisBuildsPins(t *testing.T) {
	dist, _ := builtDist(t)
	err := CheckBuilt(dist)
	if err == nil {
		t.Fatal("fake archives passed this build's pins")
	}
	if n := strings.Count(err.Error(), " is stale"); n != 16 {
		t.Errorf("refused %d archives, want 2 builds of 4 platforms, each with its runtime: %v", n, err)
	}
}
