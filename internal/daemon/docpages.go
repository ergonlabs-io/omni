package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
)

var _ api.DocumentPages = (*Native)(nil)

// snapshotRenderer is what draws a snapshot's pages: the daemon's DocumentGuard.
type snapshotRenderer interface {
	Render(ctx context.Context, path string, data []byte, pages []int, drawn *docs.DrawnInput) (*docs.Rendered, error)
}

// drawnFound is what the session's drawn check has already found of a PDF's
// bytes, or nil. The pane is for the person, so it only reuses results: it runs
// no OCR, queues nothing and leaves the session's taint alone. Hashing the bytes
// is not parsing them.
func (n *Native) drawnFound(id event.SessionID, path string, data []byte) *docs.DrawnInput {
	if !strings.EqualFold(filepath.Ext(path), ".pdf") {
		return nil
	}
	v, ok := n.drawnResults.Load(id)
	if !ok {
		return nil
	}
	return v.(func(string) *docs.DrawnInput)(docs.HashOf(data))
}

// DocumentPages implements api.DocumentPages: pages of an Office file or PDF as a turn
// left it, or as it was before the turn, from the session's checkpoint store. It
// reads the store and nothing else: not the working tree, which may have changed
// since. The worker draws them in its sandbox; nothing in the daemon parses the
// document. The pages go back to the caller and are kept nowhere.
func (n *Native) DocumentPages(ctx context.Context, meta event.SessionMeta, turn event.TurnID, path string, before bool, pages []int) (api.DocumentPagesResult, error) {
	r, ok := n.Documents.(snapshotRenderer)
	if !ok {
		return api.DocumentPagesResult{}, api.ErrNoDocumentPreview
	}
	rel := filepath.ToSlash(filepath.Clean(path))
	store, err := n.openCheckpoints(meta, nil)
	if err != nil {
		return api.DocumentPagesResult{}, err
	}
	files, err := store.TurnFiles(ctx, turn, func(p string) bool { return p == rel })
	if err != nil {
		return api.DocumentPagesResult{}, err
	}
	if len(files) == 0 {
		return api.DocumentPagesResult{}, api.ErrNotInTurn
	}
	data := files[0].After
	if before {
		data = files[0].Before
	}
	if data == nil {
		return api.DocumentPagesResult{Absent: true}, nil
	}
	got, err := r.Render(ctx, rel, data, pages, n.drawnFound(meta.ID, rel, data))
	if err != nil {
		var e *docs.Error
		if errors.As(err, &e) {
			return api.DocumentPagesResult{}, &api.DocumentError{Sentence: e.Sentence}
		}
		return api.DocumentPagesResult{}, err
	}
	out := api.DocumentPagesResult{Hash: got.Hash, PageCount: got.PageCount}
	for _, p := range got.Pages {
		pg := api.DocumentPage{Page: p.Page, Width: p.Width, Height: p.Height, Warnings: p.Warnings, PNG: p.PNG}
		for _, m := range p.Marks {
			dm := api.DocumentMark{Kind: m.Kind, Codes: m.Codes, Label: m.Label, Text: m.Text, OffPage: m.OffPage}
			for _, b := range m.Boxes {
				dm.Boxes = append(dm.Boxes, b[:])
			}
			pg.Marks = append(pg.Marks, dm)
		}
		out.Pages = append(out.Pages, pg)
	}
	return out, nil
}
