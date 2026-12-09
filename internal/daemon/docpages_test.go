package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
)

// drawing stands in for the worker: it says what it was given to draw.
type drawing struct {
	got   [][]byte
	paths []string
	pages [][]int
	err   error
}

func (d *drawing) Check(context.Context, []checkpoint.TurnFile) []event.DocumentFile { return nil }

func (d *drawing) Render(_ context.Context, path string, data []byte, pages []int, _ *docs.DrawnInput) (*docs.Rendered, error) {
	d.got, d.paths, d.pages = append(d.got, data), append(d.paths, path), append(d.pages, pages)
	if d.err != nil {
		return nil, d.err
	}
	return &docs.Rendered{Hash: "sha256:feed", PageCount: 3, Pages: []docs.RenderedPage{{Page: 2, Width: 10, Height: 14, PNG: append([]byte("png:"), data[:4]...)}}}, nil
}

// A turn's pages come from the checkpoint store, before and after, and never from the
// working tree, which may have changed since.
func TestPagesAreDrawnFromTheTurnsCheckpoints(t *testing.T) {
	root, work := t.TempDir(), t.TempDir()
	work, _ = filepath.EvalSymlinks(work)
	d := &drawing{}
	n := &Native{Root: root, Documents: d}
	meta := event.SessionMeta{ID: "ses_pages", Folders: []event.Folder{{Path: work, Access: event.AccessRW}}}
	file := filepath.Join(work, "docs", "report.docx")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("BEFORE the turn")
	store, err := n.openCheckpoints(meta, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	turn := event.TurnID("turn_1")
	if err := store.Before(ctx, turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	write("AFTER the turn")
	if err := store.After(ctx, turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	write("LATER, by the person") // not what the turn left

	after, err := n.DocumentPages(ctx, meta, turn, "docs/report.docx", false, []int{2})
	if err != nil {
		t.Fatal(err)
	}
	if after.PageCount != 3 || len(after.Pages) != 1 || !bytes.Equal(after.Pages[0].PNG, []byte("png:AFTE")) || after.Hash != "sha256:feed" {
		t.Fatalf("after: %+v", after)
	}
	before, err := n.DocumentPages(ctx, meta, turn, "docs/report.docx", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before.Pages[0].PNG, []byte("png:BEFO")) {
		t.Fatalf("before: %+v", before)
	}
	if d.paths[0] != "docs/report.docx" || len(d.pages[0]) != 1 || d.pages[0][0] != 2 || d.pages[1] != nil {
		t.Fatalf("asked: %v %v", d.paths, d.pages)
	}

	// A file the turn made has no before; one it didn't touch isn't the turn's.
	made := filepath.Join(work, "new.pptx")
	turn2 := event.TurnID("turn_2")
	if err := store.Before(ctx, turn2, "call_2"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(made, []byte("DECK made"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.After(ctx, turn2, "call_2"); err != nil {
		t.Fatal(err)
	}
	none, err := n.DocumentPages(ctx, meta, turn2, "new.pptx", true, nil)
	if err != nil || !none.Absent || len(none.Pages) != 0 {
		t.Fatalf("before a new file: %+v, %v", none, err)
	}
	if _, err := n.DocumentPages(ctx, meta, turn2, "docs/report.docx", false, nil); !errors.Is(err, api.ErrNotInTurn) {
		t.Fatalf("a file the turn didn't change: %v", err)
	}
	calls := len(d.got)

	// The worker's no is its own sentence.
	d.err = &docs.Error{Kind: docs.Unreadable, Sentence: "The document engine couldn't read this document."}
	_, err = n.DocumentPages(ctx, meta, turn2, "new.pptx", false, nil)
	var de *api.DocumentError
	if !errors.As(err, &de) || de.Sentence != "The document engine couldn't read this document." || len(d.got) != calls+1 {
		t.Fatalf("worker error: %v", err)
	}

	// Without a worker that draws, there are no pages.
	if _, err := (&Native{Root: root}).DocumentPages(ctx, meta, turn, "docs/report.docx", false, nil); !errors.Is(err, api.ErrNoDocumentPreview) {
		t.Fatalf("no worker: %v", err)
	}
}

// drawnSeen is a renderer that says what drawn-check results it was given.
type drawnSeen struct {
	drawing
	drawn []*docs.DrawnInput
}

func (d *drawnSeen) Render(ctx context.Context, path string, data []byte, pages []int, drawn *docs.DrawnInput) (*docs.Rendered, error) {
	d.drawn = append(d.drawn, drawn)
	return d.drawing.Render(ctx, path, data, pages, drawn)
}

// The pane shows what the session's drawn check already found of a PDF's bytes,
// and nothing for bytes it hasn't: it asks for no new check.
func TestPagesCarryTheDrawnChecksResultsForTheirBytes(t *testing.T) {
	root, work := t.TempDir(), t.TempDir()
	work, _ = filepath.EvalSymlinks(work)
	d := &drawnSeen{}
	n := &Native{Root: root, Documents: d}
	meta := event.SessionMeta{ID: "ses_drawn", Folders: []event.Folder{{Path: work, Access: event.AccessRW}}}
	store, err := n.openCheckpoints(meta, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	turn := event.TurnID("turn_1")
	if err := store.Before(ctx, turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"seen.pdf": "%PDF seen by the check", "unseen.pdf": "%PDF never checked", "seen.docx": "not a pdf"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.After(ctx, turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	asked := func(path string) *docs.DrawnInput {
		t.Helper()
		before := len(d.drawn)
		if _, err := n.DocumentPages(ctx, meta, turn, path, false, nil); err != nil {
			t.Fatal(err)
		}
		if len(d.drawn) != before+1 {
			t.Fatalf("%s was not drawn", path)
		}
		return d.drawn[before]
	}

	// With no check run in the session, nothing is passed.
	if got := asked("seen.pdf"); got != nil {
		t.Fatalf("results with no check: %+v", got)
	}

	hash := docs.HashOf([]byte("%PDF seen by the check"))
	found := &docs.DrawnInput{Hash: hash, Checks: []docs.DrawnCheck{{Page: 1, Runs: []docs.DrawnRun{{From: 0, To: 3, Kind: docs.DrawnMismatch, Reads: "900"}}}}}
	n.drawnResults.Store(meta.ID, func(h string) *docs.DrawnInput {
		if h == hash {
			return found
		}
		return nil
	})
	if got := asked("seen.pdf"); got != found {
		t.Fatalf("results for the checked bytes: %+v", got)
	}
	if got := asked("unseen.pdf"); got != nil {
		t.Fatalf("results for bytes never checked: %+v", got)
	}
	// Only PDFs are looked up.
	if got := asked("seen.docx"); got != nil {
		t.Fatalf("results for a document that isn't a PDF: %+v", got)
	}
}

// A session's store says where its documents came from, so that a turn's diff of the
// person's own files needn't taint while a download still does. This is the daemon's
// own wiring, which a store made by hand in a test wouldn't show.
func TestASessionsStoreSaysWhereItsDocumentsCameFrom(t *testing.T) {
	root, work := t.TempDir(), t.TempDir()
	work, _ = filepath.EvalSymlinks(work)
	n := &Native{Root: root, Documents: &drawing{}}
	meta := event.SessionMeta{ID: "ses_origins", Folders: []event.Folder{{Path: work, Access: event.AccessRW}}}
	own, attachment := filepath.Join(work, "report.docx"), filepath.Join(work, "attachment.xlsx")
	for _, p := range []string{own, attachment} {
		if err := os.WriteFile(p, []byte("v1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name, value := "com.apple.quarantine", "0083;6729a1b0;Mail;"
	if runtime.GOOS == "linux" {
		name, value = "user.xdg.origin.url", "https://example.com/attachment.xlsx"
	}
	if err := unix.Setxattr(attachment, name, []byte(value), 0); err != nil {
		t.Skipf("this file system keeps no %s: %v", name, err)
	}
	store, err := n.openCheckpoints(meta, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	turn := event.TurnID("turn_1")
	if err := store.Before(ctx, turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{own, attachment} {
		if err := os.WriteFile(p, []byte("v2"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.After(ctx, turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	r, err := store.TurnReview(ctx, turn)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Known {
		t.Fatal("the session's store can't say where its documents came from")
	}
	marked := map[string]bool{}
	for _, o := range r.Before {
		marked[o.Path] = o.Downloaded
	}
	if marked["report.docx"] || !marked["attachment.xlsx"] {
		t.Fatalf("marks: %v", marked)
	}
}
