package documentengine

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

func prunedSet(t *testing.T) (shipped []nodebundle.Locked, pruned []string) {
	t.Helper()
	locked, err := CheckLockfile(Lockfile, Package, Pinned())
	if err != nil {
		t.Fatal(err)
	}
	shipped, pruned, err = nodebundle.Prune(locked, Package, Pinned().NPM.Prune)
	if err != nil {
		t.Fatal(err)
	}
	return
}

// (a) The engine script names only packages the bundle ships, and of the
// @betteroffice/agents entries only the main one and ./render, never ./mcp.
func TestEngineScriptImportsOnlyWhatShips(t *testing.T) {
	script, err := os.ReadFile("../../../docs/engine.mjs")
	if err != nil {
		t.Fatal(err)
	}
	shipped, pruned := prunedSet(t)
	have := map[string]bool{}
	for _, l := range shipped {
		have[l.Name] = true
	}
	allowedAgents := []string{".", "./render"}
	for _, spec := range nodebundle.Specifiers(script) {
		name, sub, ok := nodebundle.PackageOf(spec)
		if !ok {
			continue
		}
		if slices.Contains(pruned, name) {
			t.Errorf("engine.mjs imports %q, which the bundle prunes", spec)
		}
		if _, node := nodeBuiltin(name); node {
			continue
		}
		if !have[name] {
			t.Errorf("engine.mjs imports %q, which is not a shipped package", spec)
		}
		if name == "@betteroffice/agents" && !slices.Contains(allowedAgents, sub) {
			t.Errorf("engine.mjs imports %q; only the main entry and /render are free of the pruned MCP code", spec)
		}
	}
}

func nodeBuiltin(name string) (string, bool) {
	return name, name == "fs" || name == "path" || name == "url" || name == "os" || name == "crypto" || name == "buffer" || name == "stream" || name == "util"
}

// (b) The prune list is only the MCP SDK's side of the tree, and a pruned package
// is a dependency of nothing shipped, except the one declared edge from agents.
//
// This catches the lockfile changing so that a kept package starts to depend on a
// pruned one (Prune would then keep it, and the SDK's own name would stop being
// pruned, which Prune reports as an error), and a dependency bump that moves
// shared packages. It can't see imports inside package files: that is checked
// when the bundle is built, from the extracted files (see build.checkReach).
func TestPrunedPackagesAreNotNeededByWhatShips(t *testing.T) {
	shipped, pruned := prunedSet(t)
	for _, want := range []string{"@modelcontextprotocol/sdk", "express", "hono"} {
		if !slices.Contains(pruned, want) {
			t.Errorf("%s should be pruned", want)
		}
	}
	for _, keep := range []string{"@betteroffice/agents", "@betteroffice/docx", "@betteroffice/pptx", "@betteroffice/xlsx", "@betteroffice/fonts", "@napi-rs/canvas", "@usejunior/docx-core", "@ironcalc/wasm", "zod", "jszip", "image-size"} {
		if slices.Contains(pruned, keep) {
			t.Errorf("%s must ship", keep)
		}
	}
	for _, l := range shipped {
		for _, deps := range []map[string]string{l.Dependencies, l.OptionalDependencies, l.PeerDependencies} {
			for d := range deps {
				// The one declared edge: agents lists the SDK for its ./mcp entry and
				// its CLI, which omni never imports (guard (a), and the build's reach check).
				if l.Name == "@betteroffice/agents" && d == "@modelcontextprotocol/sdk" {
					continue
				}
				if slices.Contains(pruned, d) {
					t.Errorf("shipped %s depends on pruned %s", l.Name, d)
				}
			}
		}
		if strings.Contains(l.Name, "modelcontextprotocol") {
			t.Errorf("%s ships", l.Name)
		}
	}
	if len(pruned) < 50 || len(shipped) > 40 {
		t.Errorf("prune left %d, cut %d: expected a small kept tree", len(shipped), len(pruned))
	}
}
