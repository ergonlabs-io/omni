package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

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

func (d *drawing) Render(_ context.Context, path string, data []byte, pages []int) (*docs.Rendered, error) {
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
