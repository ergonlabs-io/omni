package api

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// drawingNative draws pages the test gives it, and keeps what it was asked.
type drawingNative struct {
	*fakeNative
	mu    sync.Mutex
	asked []string
	pages []DocumentPage
	err   error
}

func (d *drawingNative) DocumentPages(_ context.Context, meta event.SessionMeta, turn event.TurnID, path string, before bool, pages []int) (DocumentPagesResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	side := "after"
	if before {
		side = "before"
	}
	d.asked = append(d.asked, string(meta.ID)+" "+string(turn)+" "+path+" "+side)
	if d.err != nil {
		return DocumentPagesResult{}, d.err
	}
	return DocumentPagesResult{Hash: "sha256:abc", PageCount: 4, Pages: d.pages}, nil
}

// pagePNG is a page's bytes that no file should hold afterwards.
var pagePNG = []byte("\x89PNG-page-capture-5521")

func newDrawing(t *testing.T) (*harness, *drawingNative) {
	t.Helper()
	d := &drawingNative{fakeNative: newFakeNative(), pages: []DocumentPage{{Page: 2, Width: 816, Height: 1056, Warnings: []string{"a chart"}, PNG: pagePNG}}}
	return newNativeHarness(t, d), d
}

func TestADocumentsPagesGoToTheAskerOnly(t *testing.T) {
	h, d := newDrawing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	got := rpc[DocumentPagesResult](t, c, "document.pages", DocumentPagesParams{SessionID: s.ID, TurnID: "turn_1", Path: "docs/report.docx", Side: "before", Pages: []int{2}})
	if len(got.Pages) != 1 || !bytes.Equal(got.Pages[0].PNG, pagePNG) || got.Pages[0].Warnings[0] != "a chart" || got.PageCount != 4 || got.Left != 0 {
		t.Fatalf("pages: %+v", got)
	}
	if !strings.Contains(got.Approximate, "approximate") || !strings.Contains(got.Approximate, "0.82") || !strings.Contains(got.Approximate, "0.91") || !strings.Contains(got.Approximate, "watermarks") {
		t.Fatalf("approximate: %q", got.Approximate)
	}
	if d.asked[0] != string(s.ID)+" turn_1 docs/report.docx before" {
		t.Fatalf("asked: %v", d.asked)
	}
	// A page is a capture: no file in the daemon's home holds it, the session's log included.
	filepath.WalkDir(h.home, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || e.Type()&fs.ModeSocket != 0 {
			return nil
		}
		data, _ := os.ReadFile(p)
		if bytes.Contains(data, pagePNG) {
			t.Errorf("%s holds a page", p)
		}
		return nil
	})
}

func TestAPhoneCantSeeADocumentsPages(t *testing.T) {
	h, d := newDrawing(t)
	s := h.session(h.client("desktop"), "m1")
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve, grantApproval, grantSchedulePause} }
	phone := h.client("phone")
	refused(t, phone, "document.pages", DocumentPagesParams{SessionID: s.ID, TurnID: "turn_1", Path: "a.docx", Side: "after"}, CodeNotPermitted)
	if len(d.asked) != 0 {
		t.Fatalf("drawn for a phone: %v", d.asked)
	}
}

func TestADocumentPathIsTheTurnsOwn(t *testing.T) {
	h, d := newDrawing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	ask := func(path, side string, pages ...int) DocumentPagesParams {
		return DocumentPagesParams{SessionID: s.ID, TurnID: "turn_1", Path: path, Side: side, Pages: pages}
	}
	for _, p := range []string{"../out.docx", "/etc/x.docx", "a/../../b.docx", "a/./b.docx", `a\b.docx`, ""} {
		refused(t, c, "document.pages", ask(p, "after"), CodeInvalidParams)
	}
	if e := refused(t, c, "document.pages", ask("book.xlsx", "after"), CodeNoPreview); !strings.Contains(e.Message, "workbook") {
		t.Fatalf("workbook: %s", e.Message)
	}
	refused(t, c, "document.pages", ask("notes.txt", "after"), CodeNoPreview)
	refused(t, c, "document.pages", ask("a.docx", "middle"), CodeInvalidParams)
	refused(t, c, "document.pages", ask("a.docx", "after", 0), CodeInvalidParams)
	refused(t, c, "document.pages", ask("a.docx", "after", 1, 2, 3, 4, 5, 6, 7, 8, 9), CodeInvalidParams)
	refused(t, c, "document.pages", DocumentPagesParams{SessionID: s.ID, Path: "a.docx", Side: "after"}, CodeInvalidParams)
	if len(d.asked) != 0 {
		t.Fatalf("drawn: %v", d.asked)
	}

	d.err = ErrNotInTurn
	refused(t, c, "document.pages", ask("a.docx", "after"), CodeNotInTurn)
	d.err = &DocumentError{Sentence: "The document engine couldn't read this document."}
	if e := refused(t, c, "document.pages", ask("a.docx", "after"), CodeNoPreview); e.Message != "The document engine couldn't read this document." {
		t.Fatalf("worker's sentence: %q", e.Message)
	}
}

// A reply stays under the protocol's frame: pages past the bound are left to ask for.
func TestManyBigPagesAreLeftForTheNextCall(t *testing.T) {
	h, d := newDrawing(t)
	big := bytes.Repeat([]byte{7}, 4<<20)
	d.pages = []DocumentPage{{Page: 1, PNG: big}, {Page: 2, PNG: big}, {Page: 3, PNG: big}}
	c := h.client("desktop")
	s := h.session(c, "m1")
	got := rpc[DocumentPagesResult](t, c, "document.pages", DocumentPagesParams{SessionID: s.ID, TurnID: "turn_1", Path: "deck.pptx", Side: "after"})
	if len(got.Pages) != 1 || got.Left != 2 {
		t.Fatalf("got %d pages, %d left", len(got.Pages), got.Left)
	}
}

func TestAWrappedSessionHasNoPages(t *testing.T) {
	h, _ := newDrawing(t)
	c := h.client("desktop")
	id := event.SessionID("ses_wrapped_doc")
	l, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: id, Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
	l.Close()
	refused(t, c, "document.pages", DocumentPagesParams{SessionID: id, TurnID: "turn_1", Path: "a.docx", Side: "after"}, CodeNotNative)
}
