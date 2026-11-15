package firstparty

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// BR-33. A wrapped agent is let call omni's browser's tools by exact name, so the
// list has to be the pinned server's: one it doesn't name would wait on the agent's
// own prompt, and one the server doesn't have would be allowed for nothing.
func TestBrowserToolsAreThePinnedServersTools(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("driver", filepath.FromSlash(driver.BrowserScript)))
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	start := strings.Index(text, "const TOOLS = [")
	end := strings.Index(text[start:], "\n];")
	if start < 0 || end < 0 {
		t.Fatal("the server's TOOLS list moved")
	}
	var listed []string
	for _, m := range regexp.MustCompile(`(?m)^    name: '([a-z_]+)',$`).FindAllStringSubmatch(text[start:start+end], -1) {
		listed = append(listed, m[1])
	}
	if !slices.Equal(listed, BrowserTools) {
		t.Fatalf("the server lists %q, BrowserTools has %q", listed, BrowserTools)
	}
}

// The practice browser's own tools, by exact name, are the pinned server's
// PRACTICE_TOOLS, and the practice definition is the mock level, held to this
// computer, in a tier of its own, and out of the catalog sessions get.
func TestPracticeToolsAreThePinnedServersPracticeTools(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("driver", filepath.FromSlash(driver.BrowserScript)))
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	start := strings.Index(text, "const PRACTICE_TOOLS = [")
	end := strings.Index(text[start:], "\n];")
	if start < 0 || end < 0 {
		t.Fatal("the server's PRACTICE_TOOLS list moved")
	}
	var listed []string
	for _, m := range regexp.MustCompile(`(?m)^    name: '([a-z_]+)',$`).FindAllStringSubmatch(text[start:start+end], -1) {
		listed = append(listed, m[1])
	}
	if !slices.Equal(listed, PracticeTools) {
		t.Fatalf("the server lists %q, PracticeTools has %q", listed, PracticeTools)
	}
	d := Practice()
	if d.Level != enablement.Mock || d.Tier != event.TierPractice || !slices.Contains(d.Args, "--loopback-only") || !slices.Contains(d.Args, "--practice") || !d.valid() {
		t.Fatalf("%+v", d)
	}
	for _, c := range Catalog() {
		if c.Name == d.Name {
			t.Fatal("the practice browser is in the catalog")
		}
	}
}
