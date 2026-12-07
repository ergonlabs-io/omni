package docs

import (
	"context"
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/scratch"
)

// DiffSnapshots compares checkpoint bytes in a sandbox that can read only its
// private copies. No Office parser runs in the caller. A nil side is absent;
// a non-nil, empty side is an invalid document, not an absent one.
func (c *Client) DiffSnapshots(ctx context.Context, path string, before, after []byte, limit int) (*SemanticDiff, error) {
	dir, err := scratch.MkdirTemp(scratch.DocDiff)
	if err != nil {
		return nil, errorf(Failed, "The document diff couldn't make its copies.")
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	ext := filepath.Ext(path)
	req := Request{Op: OpDiff, Input: filepath.Join(dir, "after"+ext), MaxDiffBytes: limit, DiffDeleted: after == nil}
	if limit == 0 { // Zero here is an exhausted turn budget, not the worker default.
		req.MaxDiffBytes = 1
	}
	if before != nil {
		req.Before = filepath.Join(dir, "before"+ext)
		if err = os.WriteFile(req.Before, before, 0o600); err != nil {
			return nil, errorf(Failed, "The document diff couldn't copy its earlier snapshot.")
		}
	}
	if after != nil {
		if err = os.WriteFile(req.Input, after, 0o600); err != nil {
			return nil, errorf(Failed, "The document diff couldn't copy its later snapshot.")
		}
	}
	opts := c.opts
	opts.Stage = c.stage
	opts.Folders = func() []event.Folder { return []event.Folder{{Path: dir, Access: event.AccessRO}} }
	worker := New(opts)
	defer worker.Close()
	res, err := worker.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	defer res.RemoveOutput()
	if res.Diff == nil {
		return nil, errorf(Failed, "The document diff gave no answer.")
	}
	return res.Diff, nil
}

// maxSnapshotPages bounds one snapshot render: a pane asks for the pages a turn
// changed, a few at a time, and each comes back in one reply.
const maxSnapshotPages = 8

// RenderedPage is one drawn page of a snapshot, as PNG bytes.
type RenderedPage struct {
	Page     int
	Width    int
	Height   int
	Warnings []string
	Marks    []Mark
	PNG      []byte
}

// Rendered is a snapshot's drawn pages, and how many it has in all.
type Rendered struct {
	Hash      string
	PageCount int
	Pages     []RenderedPage
}

// RenderSnapshot draws pages of checkpoint bytes, from 1, or the first ones with
// none named, in a sandbox that can read only its private copy. Like
// DiffSnapshots, nothing here parses the document: the worker does. A preview is
// approximate, and Warnings say what the engine couldn't draw. Drawn is what the
// drawn check already found of these bytes, or nil: the worker marks the text it
// found a page shows differently, and uses it only if the bytes have its hash.
func (c *Client) RenderSnapshot(ctx context.Context, path string, data []byte, pages []int, drawn *DrawnInput) (*Rendered, error) {
	if len(pages) > maxSnapshotPages {
		return nil, errorf(Invalid, "A snapshot render draws at most %d pages at a time.", maxSnapshotPages)
	}
	for _, p := range pages {
		if p < 1 {
			return nil, errorf(Invalid, "Pages are numbered from 1.")
		}
	}
	dir, err := scratch.MkdirTemp(scratch.DocRender)
	if err != nil {
		return nil, errorf(Failed, "The document render couldn't make its copy.")
	}
	defer os.RemoveAll(dir)
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, errorf(Failed, "The document render couldn't make its copy.")
	}
	input := filepath.Join(dir, "snapshot"+filepath.Ext(path))
	if err := os.WriteFile(input, data, 0o600); err != nil {
		return nil, errorf(Failed, "The document render couldn't make its copy.")
	}
	opts := c.opts
	opts.Stage = c.stage
	opts.Folders = func() []event.Folder { return []event.Folder{{Path: dir, Access: event.AccessRO}} }
	worker := New(opts)
	defer worker.Close()
	res, err := worker.Do(ctx, Request{Op: OpRender, Input: input, Pages: pages, MaxPages: maxSnapshotPages, Drawn: drawn})
	if err != nil {
		return nil, err
	}
	defer res.RemoveOutput()
	out := &Rendered{Hash: res.Hash, PageCount: res.PageCount}
	for _, p := range res.Pages {
		png, err := os.ReadFile(filepath.Join(res.Dir, outDir, filepath.Base(p.File)))
		if err != nil {
			return nil, errorf(Failed, "A drawn page couldn't be read back.")
		}
		out.Pages = append(out.Pages, RenderedPage{Page: p.Page, Width: p.Width, Height: p.Height, Warnings: p.Warnings, Marks: p.Marks, PNG: png})
	}
	return out, nil
}
