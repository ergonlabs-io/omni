package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// agents has an entry, a render subpath, and a separate MCP file that does
// import the SDK, as @betteroffice/agents has.
func fakeBundle(t *testing.T, indexBody string) string {
	dir := t.TempDir()
	write(t, dir, "node_modules/agents/package.json", `{"exports":{".":{"import":"./dist/index.js"},"./render":{"import":"./dist/render.js"},"./mcp":{"import":"./dist/mcp.js"}}}`)
	write(t, dir, "node_modules/agents/dist/index.js", indexBody)
	write(t, dir, "node_modules/agents/dist/chunk.js", `import x from "fmt"; export default x;`)
	write(t, dir, "node_modules/agents/dist/render.js", `import "./chunk.js"; import "canvas";`)
	write(t, dir, "node_modules/agents/dist/mcp.js", `import "sdk/server/index.js";`)
	write(t, dir, "node_modules/fmt/package.json", `{"main":"index.js"}`)
	write(t, dir, "node_modules/fmt/index.js", `export default 1;`)
	write(t, dir, "node_modules/canvas/package.json", `{"main":"c.js"}`)
	write(t, dir, "node_modules/canvas/c.js", `module.exports = {};`)
	write(t, dir, "node_modules/sdk/package.json", `{"main":"i.js"}`)
	return dir
}

func TestReachAllowsAnUnimportedMCPFile(t *testing.T) {
	dir := fakeBundle(t, `export * from "./chunk.js";`)
	notes, err := checkReach(dir, []string{"agents", "agents/render", "node:fs"}, []string{"sdk"})
	if err != nil {
		t.Fatalf("mcp.js is shipped but unreachable: %v", err)
	}
	if len(notes) != 0 {
		t.Errorf("notes %v", notes)
	}
}

func TestReachFailsWhenTheEntryImportsAPrunedPackage(t *testing.T) {
	dir := fakeBundle(t, `export * from "./chunk.js"; import("sdk/types.js");`)
	_, err := checkReach(dir, []string{"agents"}, []string{"sdk"})
	if err == nil || !strings.Contains(err.Error(), "sdk") {
		t.Fatalf("an import of a pruned package from the main entry passed: %v", err)
	}
}

func TestReachFailsFromTheEngineScriptAndThroughAChunk(t *testing.T) {
	dir := fakeBundle(t, `export * from "./chunk.js";`)
	if _, err := checkReach(dir, []string{"sdk"}, []string{"sdk"}); err == nil {
		t.Error("the engine importing a pruned package passed")
	}
	write(t, dir, "node_modules/agents/dist/chunk.js", `import "sdk";`)
	if _, err := checkReach(dir, []string{"agents/render"}, []string{"sdk"}); err == nil {
		t.Error("a pruned package reached through a shared chunk passed")
	}
}

func TestReachSaysWhatItDidNotFollow(t *testing.T) {
	dir := fakeBundle(t, `import "./gone.js";`)
	notes, err := checkReach(dir, []string{"agents"}, []string{"sdk"})
	if err != nil || len(notes) != 1 {
		t.Errorf("notes %v, err %v: a missing file should be reported, not hidden", notes, err)
	}
}
