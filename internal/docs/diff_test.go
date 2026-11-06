package docs_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// A diff matches items by what they say, so a paragraph inserted near the top
// shows as one line added, not as every later paragraph changed.
func TestDiffShowsWhatChangedItemByItem(t *testing.T) {
	sr := newServiceRig(t)
	before := put(t, sr.r.project, "before.docx", richDocx().zip(t))
	doc := string(richDocx().get("word/document.xml"))
	doc = strings.Replace(doc, wordP3, "The 2026 plan stays as it is.", 1)
	doc = strings.Replace(doc, `<w:body>`, `<w:body><w:p><w:r><w:t>An added line.</w:t></w:r></w:p>`, 1)
	after := put(t, sr.r.project, "after.docx", richDocx().set("word/document.xml", []byte(doc)).zip(t))

	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "diff", Files: []string{before, after}})
	if reply.Exit != docwire.ExitFailed {
		t.Fatalf("diff: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
	var minus, plus []string
	for _, l := range strings.Split(reply.Stdout, "\n") {
		switch {
		case strings.HasPrefix(l, "- "):
			minus = append(minus, l)
		case strings.HasPrefix(l, "+ "):
			plus = append(plus, l)
		}
	}
	if len(minus) != 1 || !strings.Contains(minus[0], "The 2025 plan") || !strings.HasPrefix(minus[0], "- p3 ") {
		t.Fatalf("removed: %q\n%s", minus, reply.Stdout)
	}
	if len(plus) != 2 || !strings.Contains(plus[0], "+ p1 An added line.") || !strings.Contains(plus[1], "+ p4 The 2026 plan") {
		t.Fatalf("added: %q\n%s", plus, reply.Stdout)
	}

	same := put(t, sr.r.project, "same.docx", richDocx().zip(t))
	reply = call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "diff", Files: []string{before, same}})
	if reply.Exit != 0 || !strings.Contains(reply.Stdout, "Their views are the same") {
		t.Fatalf("same: %d %q", reply.Exit, reply.Stdout)
	}
	reply = call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "diff", Files: []string{before}})
	if reply.Exit != docwire.ExitUsage {
		t.Fatalf("one file: %d %q", reply.Exit, reply.Error)
	}
}

func TestRenderDrawsPagesWhereTheSessionCanReadThem(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	path := put(t, r.project, "deck.pptx", richPptx().zip(t))
	reply := call(t, svc, s, docwire.CLIRequest{Verb: "render", Files: []string{path}, Pages: []int{2}})
	if reply.Exit != 0 || !strings.Contains(reply.Stdout, "1 of 3 pages") {
		t.Fatalf("render: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
	pngs, _ := filepath.Glob(filepath.Join(svc.Renders, "deck-*", "page-0002.png"))
	if len(pngs) != 1 {
		t.Fatalf("drawn: %v\n%s", pngs, reply.Stdout)
	}
	data, err := os.ReadFile(pngs[0])
	if err != nil || len(data) < 8 || string(data[1:4]) != "PNG" {
		t.Fatalf("%s isn't a PNG", pngs[0])
	}
	// Somewhere the session can't write is refused.
	reply = call(t, svc, s, docwire.CLIRequest{Verb: "render", Files: []string{path}, Out: r.home})
	if reply.Exit == 0 {
		t.Fatalf("rendered into %s", r.home)
	}
}
