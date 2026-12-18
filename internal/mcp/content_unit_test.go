package mcp

import (
	"os"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A browser's answer puts nothing in the session's folders: a sound or a resource's
// bytes are named, not saved. The browser's bytes reach a file only as a download,
// which omni writes with a download's mark, and that is why a page doesn't count as
// a fetch of the documents a session writes. Another server's are kept, as before.
func TestABrowsersBytesAreNotSaved(t *testing.T) {
	blocks := []sdk.Content{
		&sdk.AudioContent{Data: []byte("sound"), MIMEType: "audio/wav"},
		&sdk.EmbeddedResource{Resource: &sdk.ResourceContents{URI: "https://site.example/a.pdf", MIMEType: "application/pdf", Blob: []byte("%PDF-1.7")}},
		&sdk.EmbeddedResource{Resource: &sdk.ResourceContents{URI: "https://site.example/a.txt", MIMEType: "text/plain", Text: "words"}},
	}
	dir := t.TempDir()
	m := &Servers{opts: Options{OutputDir: dir}}

	out, _ := m.renderAs(blocks, nil, false)
	if got, _ := os.ReadDir(dir); len(got) != 0 {
		t.Fatalf("a browser's answer left files: %v", got)
	}
	joined := strings.Join(out, "\n")
	for _, want := range []string{"[audio, 5 bytes: not saved", "[resource https://site.example/a.pdf, 8 bytes: not saved", "words"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the answer doesn't say %q: %s", want, joined)
		}
	}

	m.renderAs(blocks, nil, true)
	if got, _ := os.ReadDir(dir); len(got) != 2 {
		t.Errorf("another server's sound and resource: %d files kept", len(got))
	}
}
