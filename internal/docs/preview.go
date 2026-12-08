package docs

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// PreviewBytes bounds a preview's patch: enough to judge an edit by, never a
// document's worth in a question.
const PreviewBytes = 32 << 10

// previewCut ends a patch cut to fit.
const previewCut = "… the preview was cut here: the edit changes more than it shows.\n"

// PreviewEdit makes an edit request's edits on a private copy and compares it with
// what is there now, as `omni doc diff` would, so a person can be asked about the
// edit with its change in front of them. Nothing in the session's files changes:
// the copy is in the worker's own output, outside them, until Commit puts it in
// place or Discard removes it. The edit's --hash is checked as a real edit checks
// it. Nothing of the document is shown to the model, so the session isn't marked.
func (s *Service) PreviewEdit(ctx context.Context, req docwire.CLIRequest, env tools.Env) (tools.EditPreview, error) {
	if req.Verb != "edit" {
		return nil, usage("only omni doc edit can be previewed")
	}
	j, err := s.applyEdit(ctx, req, env)
	if err != nil {
		return nil, previewError(ctx, err)
	}
	p, err := s.preview(ctx, j, env)
	if err != nil {
		j.res.RemoveOutput()
		return nil, previewError(ctx, err)
	}
	return p, nil
}

// previewError is a failure as `omni doc edit` would say it: omni's sentence, or
// the context's end.
func previewError(ctx context.Context, err error) error {
	var e *Error
	if errors.As(err, &e) || ctx.Err() != nil {
		return err
	}
	return errorf(Failed, "%s", sentence(err))
}

func (s *Service) preview(ctx context.Context, j *editJob, env tools.Env) (*editPreview, error) {
	// The worker made the edit only from a document with the hash it names.
	p := &editPreview{j: j, want: j.res.Hash}
	before := j.file
	if j.target != j.file {
		h, err := hashFile(j.target)
		switch {
		case err == nil:
			before, p.want = j.target, h
		case errors.Is(err, fs.ErrNotExist):
			p.want, p.doc.New = absent, true
			p.doc.Source = shownPath(env.Workspace, j.file)
		default:
			return nil, errorf(Failed, "%s couldn't be read, so nothing was changed.", filepath.Base(j.target))
		}
	}
	res, err := s.Client.Do(ctx, Request{Op: OpDiff, Input: j.res.Saved, Before: before, MaxDiffBytes: PreviewBytes, Grant: []string{filepath.Dir(j.res.Saved)}})
	if err != nil {
		return nil, err
	}
	res.RemoveOutput()
	if res.Diff == nil || res.Hash != j.res.SavedHash {
		return nil, errorf(Failed, "The edit's change couldn't be worked out, so nothing was changed.")
	}
	// The diff read the document again: it must have been the version the edit
	// was made to, or the change shown isn't the one a yes would make.
	if cur, err := hashFile(before); err != nil || (p.want != absent && !sameHash(p.want, cur)) {
		return nil, staleError(before)
	}
	d := res.Diff
	p.doc.Path = shownPath(env.Workspace, j.target)
	if j.target != j.file && !p.doc.New {
		p.doc.Source = shownPath(env.Workspace, j.file)
	}
	if !p.doc.New {
		p.doc.Before = p.want
	}
	p.doc.After = j.res.SavedHash
	p.doc.Changes, p.doc.Omitted = d.Total, d.Omitted
	patch := env.Secrets.Patch(p.doc.Path, d.Patch)
	if d.Patch == "" && d.Total > 0 {
		patch = previewCut
		p.doc.Cut = true
	}
	if len(patch) > PreviewBytes {
		patch = cutPatch(patch, PreviewBytes-len(previewCut)) + previewCut
		p.doc.Cut = true
	}
	p.doc.Patch = patch
	p.doc.Cut = p.doc.Cut || d.Omitted > 0
	return p, nil
}

// cutPatch cuts a patch to at most n bytes, at the end of a line where there is one,
// and never inside a character.
func cutPatch(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = strings.ToValidUTF8(s[:n], "")
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[:i+1]
	}
	return ""
}

// shownPath is a path as a person is shown it: relative to the working tree when
// it is in it.
func shownPath(workspace, path string) string {
	if workspace != "" {
		if rel, err := filepath.Rel(workspace, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rel
		}
	}
	return path
}

// editPreview is an edit made and compared, waiting on a person.
type editPreview struct {
	j *editJob
	// want is what the target must still be at Commit: the hash it had when the
	// change was worked out, or absent.
	want string
	doc  event.DocumentPreview

	mu   sync.Mutex
	done bool
}

var _ tools.EditPreview = (*editPreview)(nil)

func (p *editPreview) Preview() event.DocumentPreview { return p.doc }

// Commit puts in place exactly the copy that was compared, and only if the target
// is still as it was when it was: a document changed since is refused, never
// compared again or written over. A failure of an edit asked with --json comes with
// what the command would have printed.
func (p *editPreview) Commit() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return "", errorf(Failed, "This edit has already been put in place or dropped.")
	}
	p.done = true
	defer p.j.res.RemoveOutput()
	if err := installFrom(p.j.res.Saved, p.j.target, p.want, p.doc.After, p.j.source(), p.j.check); err != nil {
		// With --json the command would have printed why, as well as said it.
		if p.j.json {
			_, kind := failure(err)
			return docwire.ErrorJSON("edit", kind, sentence(err)), err
		}
		return "", err
	}
	return p.j.reply()
}

// Discard drops the copy.
func (p *editPreview) Discard() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.done {
		p.done = true
		p.j.res.RemoveOutput()
	}
}
