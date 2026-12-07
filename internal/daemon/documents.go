package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strconv"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/scratch"
)

// DocumentGuard is the daemon's side of the post-edit check: it hands each
// Office file a turn changed to the sandboxed document worker, as the turn left
// it and as it was before, both from the checkpoint store. Nothing here parses
// a document. It reports and never writes the session's files.
type DocumentGuard struct {
	// Docs runs the worker. One client serves every session, so the engine is
	// staged once per daemon.
	Docs *docs.Client
}

var _ loop.DocumentGuard = (*DocumentGuard)(nil)

// Check implements loop.DocumentGuard. The copies it makes are the call's to
// read, outside the session's folders and gone when it returns, and they are
// what the turn left, not what the working tree holds by now.
func (g *DocumentGuard) Check(ctx context.Context, files []checkpoint.TurnFile) []event.DocumentFile {
	out := make([]event.DocumentFile, 0, len(files))
	dir, err := scratch.MkdirTemp(scratch.Guard)
	if err == nil {
		defer os.RemoveAll(dir)
		dir, err = filepath.EvalSymlinks(dir)
	}
	for i, f := range files {
		r := event.DocumentFile{Path: f.Path}
		if err != nil {
			r.Findings = []event.DocumentFinding{notChecked("The document check couldn't make a place for its copies.")}
			out = append(out, r)
			continue
		}
		out = append(out, g.checkOne(ctx, filepath.Join(dir, strconv.Itoa(i)), f))
	}
	return out
}

func (g *DocumentGuard) checkOne(ctx context.Context, dir string, f checkpoint.TurnFile) event.DocumentFile {
	r := event.DocumentFile{Path: f.Path}
	name := filepath.Base(f.Path)
	write := func(sub string, data []byte) (string, error) {
		p := filepath.Join(dir, sub, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return "", err
		}
		return p, os.WriteFile(p, data, 0o600)
	}
	req := docs.Request{Op: docs.OpCheck}
	var err error
	if req.Input, err = write("after", f.After); err == nil && f.Before != nil {
		req.Before, err = write("before", f.Before)
	}
	if err != nil {
		r.Findings = []event.DocumentFinding{notChecked("The document check couldn't copy it to check.")}
		return r
	}
	res, err := g.Docs.Do(ctx, req)
	if err != nil {
		sentence := "The document check couldn't run."
		if e, ok := err.(*docs.Error); ok {
			sentence = e.Sentence
		}
		r.Findings = []event.DocumentFinding{notChecked(sentence)}
		return r
	}
	defer res.RemoveOutput()
	ck := res.Check
	if ck == nil {
		r.Findings = []event.DocumentFinding{notChecked("The document check gave no answer.")}
		return r
	}
	r.Opens, r.New, r.Formulas = ck.Opens, ck.New, ck.Formulas
	for _, x := range ck.Findings {
		r.Findings = append(r.Findings, event.DocumentFinding{
			Kind: string(x.Kind), Feature: x.Feature, Count: x.Count, Items: x.Items, Recalculate: x.Recalculate, Text: x.Text,
		})
	}
	return r
}

func notChecked(text string) event.DocumentFinding {
	return event.DocumentFinding{Kind: string(docs.NotChecked), Text: text}
}

// Diff is the checkpoint store's Office comparison. Snapshots are parsed only
// by the worker, and the returned patch fits the turn's remaining budget.
func (g *DocumentGuard) Diff(ctx context.Context, path string, before, after []byte, limit int) (string, int, int, int, error) {
	d, err := g.Docs.DiffSnapshots(ctx, path, before, after, limit)
	if err != nil {
		return "", 0, 0, 0, err
	}
	return d.Patch, d.Added, d.Removed, d.Omitted, nil
}

// Render draws pages of one snapshot in the worker. The bytes are the checkpoint
// store's; nothing here opens them. Drawn is what the session's drawn check found
// of them, or nil.
func (g *DocumentGuard) Render(ctx context.Context, path string, data []byte, pages []int, drawn *docs.DrawnInput) (*docs.Rendered, error) {
	return g.Docs.RenderSnapshot(ctx, path, data, pages, drawn)
}
