package api

import (
	"context"
	"errors"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// Why a session is tainted. None holds a path or a name: what came in is beside the
// mark on the log, and this only says that it happened. Each reason has one kind: a
// file a person attached, a page omni's browser showed, or a peer's words, which is
// anything a tainted session wrote, the task a parent gave included.
const (
	taintAttachedReason = "a person attached a file"
	taintAttachedSource = "attachment"

	taintInheritedReason = "the session that started this one is tainted"
	taintInheritedSource = "parent"

	taintBrowserReason = "a browser session reads pages"
	taintBrowserSource = "browser"

	taintMessageReason = "a message from a tainted session"
	taintResultReason  = "the result of a tainted child session"
)

// taintFrom marks a session for what is about to come in. It says why and where from,
// once each, so a log shows every way in for as long as it lasts, however many
// messages take the same one. A crash after this leaves a mark for something that
// never arrived, which is the safe way round.
func taintFrom(ctx context.Context, l *live, kind event.TaintKind, via event.TaintVia, reason, source string) error {
	item := event.Item{ID: itemIDFor("taint\x00" + reason + "\x00" + source), Body: event.Taint{Reason: reason, Source: source, By: kind, Via: via}}
	_, err := l.w.once(ctx, item, guardNone)
	return err
}

// artifactRefused turns a store's refusal into the error a client can show.
func artifactRefused(err error) error {
	var r *artifacts.Refused
	if !errors.As(err, &r) {
		return err
	}
	out := fail(rpcServerError, CodeAttachmentRefused, "%s", r.Problem)
	out.Data.ReasonCode = r.ReasonCode
	return out
}

// artifactTarget says what a file is meant for. A session's own kind and model go
// before anything a client says about a model.
func (c *call) artifactTarget(session event.SessionID, model string) (artifacts.Target, error) {
	if session == "" {
		return artifacts.Target{Model: model, Images: c.takesImages("", model), ImageLongEdge: c.imageLongEdge("")}, nil
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, session)
	if err != nil {
		return artifacts.Target{}, err
	}
	entries, err := c.history(meta)
	if err != nil {
		return artifacts.Target{}, err
	}
	model = meta.Model // the session's, not the client's
	if to := loop.SwitchedIn(entries); to != "" {
		model = to // what its next turn runs on
	}
	target := artifacts.Target{Kind: meta.Kind, Model: model, ImageLongEdge: c.imageLongEdge(meta.ProjectID)}
	// A session that hasn't started has no prefix yet, and will be frozen at this
	// build's version.
	target.Images = project.ShowsImages(entries) || (!project.Frozen(entries) && c.takesImages(meta.ProjectID, model))
	return target, nil
}

func (c *call) imageLongEdge(project event.ProjectID) int {
	if c.s.cfg.ImageLongEdge == nil {
		return 0
	}
	return c.s.cfg.ImageLongEdge(project)
}

// takesImages says whether a session that isn't frozen yet could show a model
// images. No model means whatever the daemon's default is by then.
func (c *call) takesImages(project event.ProjectID, model string) bool {
	if model == "" && c.s.cfg.Status != nil {
		model = c.s.cfg.Status().Model.Default
	}
	if c.s.cfg.TakesImages != nil {
		return c.s.cfg.TakesImages(project, model)
	}
	return provider.TakesImages(model)
}

func (c *call) artifactCheck(p ArtifactCheckParams) (ArtifactCheckResult, error) {
	store := c.s.cfg.Artifacts
	out := ArtifactCheckResult{Limits: store.Limits()}
	if p.Name == "" {
		return out, nil
	}
	target, err := c.artifactTarget(p.SessionID, p.Model)
	if err != nil {
		return ArtifactCheckResult{}, err
	}
	v := store.Check(p.Name, p.Size, p.MediaType, target)
	out.Verdict = &v
	return out, nil
}

func (c *call) artifactBegin(p ArtifactBeginParams) (ArtifactBeginResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return ArtifactBeginResult{}, err
	}
	store := c.s.cfg.Artifacts
	target, err := c.artifactTarget(p.SessionID, p.Model)
	if err != nil {
		return ArtifactBeginResult{}, err
	}
	started, err := store.Begin(c.c.identity, key, p.Name, p.Size, p.MediaType, target)
	if err != nil {
		return ArtifactBeginResult{}, artifactRefused(err)
	}
	return ArtifactBeginResult{ID: started.ID, Next: started.Next, MaxChunkBytes: store.Limits().MaxChunkBytes}, nil
}

func (c *call) artifactWrite(p ArtifactWriteParams) (ArtifactWriteResult, error) {
	store := c.s.cfg.Artifacts
	next, err := store.Write(c.c.identity, p.ID, p.Offset, p.Data)
	return ArtifactWriteResult{Next: next}, err
}

func (c *call) artifactFinish(p ArtifactFinishParams) (ArtifactFinishResult, error) {
	store := c.s.cfg.Artifacts
	a, err := store.Finish(c.c.identity, p.ID, p.SHA256)
	if err != nil {
		return ArtifactFinishResult{}, artifactRefused(err)
	}
	return ArtifactFinishResult{Artifact: a}, nil
}

func (c *call) artifactDiscard(p ArtifactRef) (Empty, error) {
	store := c.s.cfg.Artifacts
	return Empty{}, store.Discard(c.c.identity, p.ID)
}

// checkReference is what an artifact part has to be. It says which upload and no
// more: the daemon writes everything the log will say about the file.
func checkReference(part event.Part, seen map[event.ArtifactID]bool) error {
	a := part.Artifact
	if a == nil || a.ID == "" {
		return invalidParams("an artifact part needs artifact.id")
	}
	if part.Text != "" || *a != (event.Artifact{ID: a.ID}) {
		return invalidParams("an artifact part only names an upload")
	}
	if seen[a.ID] {
		return invalidParams("input names artifact %q twice", a.ID)
	}
	seen[a.ID] = true
	return nil
}

// attach gives a session the files input names, and returns the input as the log
// should have it. The session is marked first, so that no log has a file in it and no
// taint: a crash between the two leaves a session marked for a file it never saw,
// which is the safe way round. Both come from the key, so a retry adds neither again.
func (c *call) attach(l *live, id event.SessionID, key string, in Input, g guard) (Input, error) {
	var ids []event.ArtifactID
	for _, part := range in.Content {
		if part.Type == event.PartArtifact {
			ids = append(ids, part.Artifact.ID)
		}
	}
	if len(ids) == 0 {
		return in, nil
	}
	store := c.s.cfg.Artifacts
	if store == nil {
		return Input{}, unavailable(CapAttachments)
	}
	target, err := c.artifactTarget(id, "")
	if err != nil {
		return Input{}, err
	}
	attached, err := store.Claim(c.c.identity, id, ids, target)
	if err != nil {
		return Input{}, artifactRefused(err)
	}
	taint := event.Item{ID: itemIDFor(key + "\x00taint"), Body: event.Taint{Reason: taintAttachedReason, Source: taintAttachedSource, By: event.TaintFile, Via: event.TaintViaAttachment}}
	if _, err := l.w.once(c.ctx, taint, g); err != nil {
		return Input{}, err
	}
	out := Input{Content: make([]event.Part, 0, len(in.Content))}
	for _, part := range in.Content {
		if part.Type == event.PartArtifact {
			next := attached[0]
			attached = attached[1:]
			part = event.Part{Type: event.PartText, Text: next.Note(), Artifact: &next.Artifact, Image: next.Image}
		}
		out.Content = append(out.Content, part)
	}
	return out, nil
}
