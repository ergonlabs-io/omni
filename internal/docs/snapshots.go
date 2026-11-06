package docs

import (
	"context"
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/event"
)

// DiffSnapshots compares checkpoint bytes in a sandbox that can read only its
// private copies. No Office parser runs in the caller. A nil side is absent;
// a non-nil, empty side is an invalid document, not an absent one.
func (c *Client) DiffSnapshots(ctx context.Context, path string, before, after []byte, limit int) (*SemanticDiff, error) {
	dir, err := os.MkdirTemp("", "omni-doc-diff-")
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
	opts.Folders = func() []event.Folder { return []event.Folder{{Path: dir, Access: event.AccessRO}} }
	worker := New(opts)
	defer worker.Close()
	if format, _ := FormatOf(path); format == Word {
		staged, stageErr := c.stageEngine()
		if stageErr != nil && !IsKind(stageErr, Unavailable) {
			return nil, stageErr
		}
		worker.staged = staged
	}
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
