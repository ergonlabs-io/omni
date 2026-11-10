package docs_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
)

// A snapshot is drawn from bytes, in a sandbox that reads only its own copy, and the
// pages come back as PNG.
func TestASnapshotIsDrawnFromItsBytes(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	c := realClient(t, r)
	ctx := context.Background()
	got, err := c.RenderSnapshot(ctx, "reports/a.docx", base("docx").zip(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.PageCount != 1 || len(got.Pages) != 1 || got.Pages[0].Page != 1 || !bytes.HasPrefix(got.Pages[0].PNG, []byte("\x89PNG")) || got.Pages[0].Width == 0 {
		t.Fatalf("docx: %d of %d pages", len(got.Pages), got.PageCount)
	}
	deck, err := c.RenderSnapshot(ctx, "deck.pptx", base("pptx").zip(t), []int{1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(deck.Pages) != 1 || !bytes.HasPrefix(deck.Pages[0].PNG, []byte("\x89PNG")) {
		t.Fatalf("pptx: %+v", deck.PageCount)
	}
	if _, err := c.RenderSnapshot(ctx, "book.xlsx", base("xlsx").zip(t), nil, nil); err == nil {
		t.Fatal("a workbook was drawn")
	}
	// What isn't a document is refused by the worker's own checks, and nothing draws it.
	if _, err := c.RenderSnapshot(ctx, "x.docx", []byte("not a zip"), nil, nil); !docs.IsKind(err, docs.Refused) && !docs.IsKind(err, docs.Unreadable) {
		t.Fatalf("not a document: %v", err)
	}
}

func TestASnapshotRenderIsBounded(t *testing.T) {
	c := docs.New(docs.Options{})
	defer c.Close()
	if _, err := c.RenderSnapshot(context.Background(), "a.docx", nil, []int{1, 2, 3, 4, 5, 6, 7, 8, 9}, nil); !docs.IsKind(err, docs.Invalid) {
		t.Fatalf("nine pages: %v", err)
	}
	if _, err := c.RenderSnapshot(context.Background(), "a.docx", nil, []int{0}, nil); !docs.IsKind(err, docs.Invalid) {
		t.Fatalf("page 0: %v", err)
	}
}
