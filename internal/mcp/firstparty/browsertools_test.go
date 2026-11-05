package firstparty

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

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
