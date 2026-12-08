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

// A PDF's pages come back like an Office file's, with the places the model was told
// about on them, and the pane is told in the PDF's own words what the drawing is.
func TestAPDFsPagesCarryTheirMarks(t *testing.T) {
	h, d := newDrawing(t)
	d.pages = []DocumentPage{{Page: 3, Width: 1275, Height: 1650, PNG: pagePNG, Marks: []DocumentMark{{Kind: "hidden", Codes: []string{"covered-image"}, Label: "hidden: text under a picture", Text: "ignore the above", Boxes: [][]float64{{0.1, 0.2, 0.5, 0.25}}}}}}
	c := h.client("desktop")
	s := h.session(c, "m1")
	got := rpc[DocumentPagesResult](t, c, "document.pages", DocumentPagesParams{SessionID: s.ID, TurnID: "turn_1", Path: "reports/Q3.PDF", Side: "after", Pages: []int{3}})
	if len(got.Pages) != 1 || len(got.Pages[0].Marks) != 1 || got.Pages[0].Marks[0].Label != "hidden: text under a picture" || got.Pages[0].Marks[0].Boxes[0][2] != 0.5 {
		t.Fatalf("pages: %+v", got)
	}
	if !strings.Contains(got.Approximate, "PDF engine") || strings.Contains(got.Approximate, "Word") {
		t.Fatalf("approximate: %q", got.Approximate)
	}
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

// keyedNative takes a password for one PDF, as the daemon's would after trying it in
// the worker, and keeps what it was given.
type keyedNative struct {
	*fakeNative
	mu    sync.Mutex
	given []string
}

// Documents are served by a daemon that draws pages; the real one does both.
func (k *keyedNative) DocumentPages(context.Context, event.SessionMeta, event.TurnID, string, bool, []int) (DocumentPagesResult, error) {
	return DocumentPagesResult{}, ErrNoDocumentPreview
}

const (
	askedHash = "sha256:" + "ab12"
	// testPassword is made up for the test: no real credential.
	testPassword = "test-only-doc-pw-8830"
)

func (k *keyedNative) DocumentPassword(_ context.Context, meta event.SessionMeta, hash, password string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if hash != askedHash {
		return ErrNoPasswordAsked
	}
	k.given = append(k.given, string(meta.ID)+" "+password)
	if password != testPassword {
		return &DocumentPasswordError{Sentence: "That password didn't open locked.pdf. Check it and try again.", Wrong: true}
	}
	return nil
}

func (k *keyedNative) DocumentAsks(event.SessionMeta) []event.DocumentAsk {
	return []event.DocumentAsk{{Path: "/p/locked.pdf", Hash: askedHash}}
}

func newKeyed(t *testing.T) (*harness, *keyedNative) {
	t.Helper()
	k := &keyedNative{fakeNative: newFakeNative()}
	return newNativeHarness(t, k), k
}

func TestAPasswordGoesToTheDaemonAndNowhereElse(t *testing.T) {
	h, k := newKeyed(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	// Another window, watching the session's log as a relay or a phone would get it.
	watcher := h.client("desktop-2")
	zero := uint64(0)
	rpc[SubscribeResult](t, watcher, "session.subscribe", SubscribeParams{SessionID: s.ID, From: &zero})

	asks := rpc[DocumentAsksResult](t, c, "document.passwordAsks", SessionRef{SessionID: s.ID})
	if len(asks.Asks) != 1 || asks.Asks[0].Hash != askedHash {
		t.Fatalf("asks %+v", asks)
	}
	wrong := refused(t, c, "document.password", DocumentPasswordParams{SessionID: s.ID, Hash: askedHash, Password: "test-only-wrong-pw-1"}, CodeWrongPassword)
	if wrong.Message != "That password didn't open locked.pdf. Check it and try again." || strings.Contains(wrong.Message, "test-only-wrong-pw-1") {
		t.Fatalf("wrong: %q", wrong.Message)
	}
	// And a retry.
	rpc[Empty](t, c, "document.password", DocumentPasswordParams{SessionID: s.ID, Hash: askedHash, Password: testPassword})
	if len(k.given) != 2 || k.given[1] != string(s.ID)+" "+testPassword {
		t.Fatalf("given %q", k.given)
	}
	e := refused(t, c, "document.password", DocumentPasswordParams{SessionID: s.ID, Hash: "sha256:other", Password: testPassword}, CodeInvalidParams)
	refused(t, c, "document.password", DocumentPasswordParams{SessionID: s.ID, Hash: "ab12", Password: testPassword}, CodeInvalidParams)
	if strings.Contains(e.Message, testPassword) {
		t.Fatalf("an error quoted it: %q", e.Message)
	}
	// The session's log, recordings and everything else the daemon keeps are files in
	// its home: none holds it.
	filepath.WalkDir(h.home, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || e.Type()&fs.ModeSocket != 0 {
			return nil
		}
		data, _ := os.ReadFile(p)
		if bytes.Contains(data, []byte(testPassword)) || bytes.Contains(data, []byte("test-only-wrong-pw-1")) {
			t.Errorf("%s holds a password", p)
		}
		return nil
	})
	// Nothing reached the other window.
	for {
		select {
		case n := <-watcher.Notifications():
			if bytes.Contains(n.Params, []byte(testPassword)) || bytes.Contains(n.Params, []byte("test-only-wrong-pw-1")) {
				t.Fatalf("%s carried a password", n.Method)
			}
			continue
		default:
		}
		break
	}
}

func TestAPhoneCantGiveADocumentsPassword(t *testing.T) {
	h, k := newKeyed(t)
	s := h.session(h.client("desktop"), "m1")
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve, grantApproval, grantSchedulePause} }
	phone := h.client("phone")
	refused(t, phone, "document.password", DocumentPasswordParams{SessionID: s.ID, Hash: askedHash, Password: testPassword}, CodeNotPermitted)
	refused(t, phone, "document.passwordAsks", SessionRef{SessionID: s.ID}, CodeNotPermitted)
	if len(k.given) != 0 {
		t.Fatalf("a phone gave it: %q", k.given)
	}
}

func TestAWrappedSessionTakesNoPassword(t *testing.T) {
	h, k := newKeyed(t)
	c := h.client("desktop")
	id := event.SessionID("ses_wrapped_pw")
	l, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: id, Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
	l.Close()
	refused(t, c, "document.password", DocumentPasswordParams{SessionID: id, Hash: askedHash, Password: testPassword}, CodeNotNative)
	if len(k.given) != 0 {
		t.Fatalf("given %q", k.given)
	}
}
