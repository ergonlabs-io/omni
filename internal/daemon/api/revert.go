package api

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	ckpt "github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// revertNamed is how many paths a revert names to the model. The rest it can look up.
const revertNamed = 40

// maxRevertPaths bounds the paths one revert can name.
const maxRevertPaths = 10000

// reverter finds a native session, for what only native sessions have.
func (c *call) reverter(id event.SessionID) (Reverter, event.SessionMeta, error) {
	r, ok := c.s.cfg.Native.(Reverter)
	if !ok {
		return nil, event.SessionMeta{}, notServed("this daemon keeps no checkpoints")
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, id)
	if err != nil {
		return nil, event.SessionMeta{}, err
	}
	if meta.Kind != nativeKind {
		return nil, event.SessionMeta{}, invalidParams("session %s is a wrapped session, and only native sessions keep checkpoints", id)
	}
	return r, meta, nil
}

// turnsOf lists a session's turns, in the order they started.
func turnsOf(entries []event.Entry) []event.TurnID {
	var turns []event.TurnID
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == loop.NoticeTurnStarted {
			turns = append(turns, e.TurnID)
		}
	}
	return turns
}

// sessionCheckpoints is a read, so unlike a revert it leaves the session's lease alone.
func (c *call) sessionCheckpoints(p SessionRef) (CheckpointsResult, error) {
	r, meta, err := c.reverter(p.SessionID)
	if err != nil {
		return CheckpointsResult{}, err
	}
	entries, err := c.history(meta)
	if err != nil {
		return CheckpointsResult{}, err
	}
	records, err := r.Checkpoints(c.ctx, meta)
	if err != nil {
		return CheckpointsResult{}, err
	}
	turns := turnsOf(entries)
	out := CheckpointsResult{Checkpoints: make([]CheckpointInfo, 0, len(records)), Turns: len(turns)}
	for _, rec := range records {
		out.Checkpoints = append(out.Checkpoints, CheckpointInfo{ID: rec.ID, Kind: rec.Kind, TurnID: rec.Turn,
			Turn: slices.Index(turns, rec.Turn) + 1, ToolCallID: rec.ToolCallID, AtMs: rec.AtMs})
	}
	return out, nil
}

// sessionRevert takes a session's working tree back. A running turn or command is
// still changing what would be put back, so this waits for neither: it says so,
// and a client stops them first if that's what's wanted. Conflicts are an answer and
// not an error, so a client can show them, and the session is told what changed
// through a notice, which the next turn passes on to the model.
func (c *call) sessionRevert(p RevertParams) (ckpt.Outcome, error) {
	var key string
	if !p.DryRun {
		var err error
		if key, err = c.key(p.ClientMsgID); err != nil {
			return ckpt.Outcome{}, err
		}
	}
	r, meta, err := c.reverter(p.SessionID)
	if err != nil {
		return ckpt.Outcome{}, err
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return ckpt.Outcome{}, err
	}
	defer c.s.hub.done(l)
	view := l.w.view()
	if view.running || view.turnOpen {
		return ckpt.Outcome{}, fail(rpcServerError, CodeSessionBusy, "session %s is in a turn: interrupt it, or wait for it to finish", p.SessionID)
	}
	running := slices.IndexFunc(view.tasks, func(t event.Task) bool { return t.State == event.TaskRunning })
	if running >= 0 {
		return ckpt.Outcome{}, fail(rpcServerError, CodeSessionBusy, "session %s still has a command running (%s): stop it first", p.SessionID, view.tasks[running].TaskID)
	}
	_, w := c.s.nativeWriter(c.ctx, l)
	if w == nil {
		return ckpt.Outcome{}, invalidParams("session %s is being run elsewhere", p.SessionID)
	}
	entries, err := c.history(meta)
	if err != nil {
		return ckpt.Outcome{}, err
	}
	if len(p.Paths) > maxRevertPaths {
		return ckpt.Outcome{}, invalidParams("a revert names at most %d paths", maxRevertPaths)
	}
	out, err := r.Revert(c.ctx, c.s.nativeSession(c.ctx, meta, w), ckpt.RevertOptions{
		Target: ckpt.Target{AfterTurn: p.AfterTurn, Turn: p.TurnID, Checkpoint: p.Checkpoint, UndoTurn: p.UndoTurn},
		Turns:  turnsOf(entries), Force: p.Force, DryRun: p.DryRun, Key: key, Paths: p.Paths,
	})
	if errors.Is(err, ckpt.ErrNothingToRevert) || errors.Is(err, ckpt.ErrNoSuchTarget) || errors.Is(err, ckpt.ErrBadPath) {
		return ckpt.Outcome{}, invalidParams("%v", err)
	}
	// A revert that fails part way has still changed files, which the model must hear.
	if out.Reverted && !p.DryRun && !out.Repeat {
		if _, nerr := l.w.once(c.ctx, noticeItem(itemIDFor(key), loop.NoticeReverted, revertText(out, p)), guardNone); nerr != nil {
			return out, errors.Join(err, nerr)
		}
	}
	return out, err
}

// revertText says what a revert did, for the session's log and so for the model.
//
// Its first line is for the person, who sees it as the session's own words: what they
// put back, in plain terms. The rest is the model's, and the app folds it away.
func revertText(o ckpt.Outcome, p RevertParams) string {
	var b strings.Builder
	b.WriteString(putBackLine(o))
	b.WriteString("\n")
	switch {
	case p.UndoTurn != "":
		fmt.Fprintf(&b, "Someone put back what turn %s changed, as of checkpoint %s, restoring %d and removing %d files. Other files are as they were.", p.UndoTurn, o.To, len(o.Restored), len(o.Removed))
	case len(p.Paths) > 0:
		fmt.Fprintf(&b, "Someone put back some files as of checkpoint %s, restoring %d and removing %d files. Other files are as they were.", o.To, len(o.Restored), len(o.Removed))
	default:
		fmt.Fprintf(&b, "Someone reverted the working tree to checkpoint %s, restoring %d and removing %d files.", o.To, len(o.Restored), len(o.Removed))
	}
	named := func(what string, paths []string) {
		if len(paths) == 0 {
			return
		}
		shown := paths[:min(len(paths), revertNamed)]
		fmt.Fprintf(&b, " %s: %s", what, strings.Join(shown, ", "))
		if len(shown) < len(paths) {
			fmt.Fprintf(&b, " and %d more", len(paths)-len(shown))
		}
		b.WriteString(".")
	}
	if len(o.Moved) > 0 {
		moved := make([]string, len(o.Moved))
		for i, m := range o.Moved {
			moved[i] = m.From + " back to " + m.To
		}
		named("Moved back", moved)
	}
	named("Restored", o.Restored)
	named("Removed", o.Removed)
	named("Moved to the person's Trash rather than deleted", o.Trashed)
	named("Left as they were", o.Kept)
	named("Not put back, since checkpoints don't hold them", o.NotKept)
	return b.String()
}

// putBackLine says in a person's words what they put back: how many files, and the
// first few by name. A file that went back as a move counts once, at the place it
// came back to.
func putBackLine(o ckpt.Outcome) string {
	away := map[string]bool{}
	for _, m := range o.Moved {
		away[m.From] = true
	}
	var names []string
	seen := map[string]bool{}
	for _, list := range [][]string{o.Restored, o.Removed} {
		for _, p := range list {
			if !away[p] && !seen[p] {
				seen[p] = true
				names = append(names, path.Base(p))
			}
		}
	}
	switch len(names) {
	case 0:
		return "You put back nothing: the files were already as they were."
	case 1:
		return "You put back 1 file: " + names[0] + "."
	}
	shown := names[:min(len(names), 3)]
	line := fmt.Sprintf("You put back %d files: %s", len(names), strings.Join(shown, ", "))
	if len(shown) < len(names) {
		line += fmt.Sprintf(" and %d more", len(names)-len(shown))
	}
	return line + "."
}
