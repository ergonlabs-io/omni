package api

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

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
		item := noticeItem(itemIDFor(key), loop.NoticeReverted, revertText(out, p, requestOf(entries, p.UndoTurn)))
		n := item.Body.(event.Notice)
		n.PutBack = putBackOf(out, p)
		item.Body = n
		if _, nerr := l.w.once(c.ctx, item, guardNone); nerr != nil {
			return out, errors.Join(err, nerr)
		}
	}
	return out, err
}

// putBackPaths is how many paths a put back's notice names at most.
const putBackPaths = 2000

// putBackOf is what a put back did, for a client to recount a turn by.
func putBackOf(o ckpt.Outcome, p RevertParams) *event.PutBack {
	folder := map[string]bool{}
	for _, f := range o.Folders {
		folder[f] = true
	}
	pb := &event.PutBack{Turn: p.UndoTurn}
	seen := map[string]bool{}
	for _, list := range [][]string{o.Restored, o.Removed} {
		for _, path := range list {
			if folder[path] || seen[path] {
				continue
			}
			if len(pb.Paths) == putBackPaths {
				pb.Partial = true
				return pb
			}
			seen[path] = true
			pb.Paths = append(pb.Paths, path)
		}
	}
	return pb
}

// requestQuoted is how much of a turn's request a revert quotes back to the model.
const requestQuoted = 120

// requestOf is what the person asked for in a turn, cut short: the words the model
// knows that turn by, where its ID means nothing to it. A message is logged with no
// turn, before the turn it starts, so it is the last input before that turn began. A
// message sent during an earlier turn steered that one, so only input since the
// latest turn began counts. Only a person's own message is quoted: if the last input
// came from another session or a schedule, or there was none, this gives nothing.
func requestOf(entries []event.Entry, turn event.TurnID) string {
	if turn == "" {
		return ""
	}
	var last *event.UserMessage
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.Notice:
			if b.Code != loop.NoticeTurnStarted {
				break
			}
			if e.TurnID == turn {
				return quoted(last)
			}
			last = nil
		case event.UserMessage:
			switch {
			case b.Source == event.SourceSystem:
			case b.Source == event.SourceHuman && e.TurnID == "":
				last = &b
			default:
				last = nil
			}
		case event.PeerMessage:
			last = nil
		}
	}
	return ""
}

// quoted is a person's message as one line, cut to requestQuoted.
func quoted(m *event.UserMessage) string {
	if m == nil {
		return ""
	}
	var text []string
	for _, part := range m.Content {
		if part.Type == event.PartText {
			text = append(text, part.Text)
		}
	}
	said := strings.Join(strings.Fields(strings.Join(text, " ")), " ")
	if r := []rune(said); len(r) > requestQuoted {
		said = string(r[:requestQuoted]) + "…"
	}
	return said
}

// revertText says what a revert did, for the session's log and so for the model.
//
// Its first line is for the person, who sees it as the session's own words: what they
// put back, in plain terms. The rest is the model's, and the app folds it away. Only
// a person can put back (the model has no tool for it), so the model is told it was
// their choice, which is what keeps it from doing the same work again unasked.
func revertText(o ckpt.Outcome, p RevertParams, request string) string {
	var b strings.Builder
	b.WriteString(putBackLine(o))
	b.WriteString("\n")
	switch {
	case p.UndoTurn != "" && request != "":
		fmt.Fprintf(&b, "The person put back what you did for their earlier request %q (turn %s); that request is finished. As of checkpoint %s, restoring %d and removing %d files. Other files are as they were.", request, p.UndoTurn, o.To, len(o.Restored), len(o.Removed))
	case p.UndoTurn != "":
		fmt.Fprintf(&b, "The person put back what turn %s changed, as of checkpoint %s, restoring %d and removing %d files. Other files are as they were.", p.UndoTurn, o.To, len(o.Restored), len(o.Removed))
	case len(p.Paths) > 0:
		fmt.Fprintf(&b, "The person put back some files as of checkpoint %s, restoring %d and removing %d files. Other files are as they were.", o.To, len(o.Restored), len(o.Removed))
	default:
		fmt.Fprintf(&b, "The person reverted the working tree to checkpoint %s, restoring %d and removing %d files.", o.To, len(o.Restored), len(o.Removed))
	}
	// Names are quoted: a file can be called anything, and this is read as the
	// system's word.
	named := func(what string, items []string) {
		if len(items) == 0 {
			return
		}
		shown := items[:min(len(items), revertNamed)]
		fmt.Fprintf(&b, " %s: %s", what, strings.Join(shown, ", "))
		if len(shown) < len(items) {
			fmt.Fprintf(&b, " and %d more", len(items)-len(shown))
		}
		b.WriteString(".")
	}
	quote := func(paths []string) []string {
		out := make([]string, len(paths))
		for i, p := range paths {
			out[i] = quoteName(p)
		}
		return out
	}
	moved := make([]string, len(o.Moved))
	for i, m := range o.Moved {
		moved[i] = quoteName(m.From) + " back to " + quoteName(m.To)
	}
	named("Moved back", moved)
	named("Restored", quote(o.Restored))
	named("Removed", quote(o.Removed))
	named("Moved to the person's Trash rather than deleted", quote(o.Trashed))
	named("Taken back out of the person's Trash, where this session had moved them", quote(o.FromTrash))
	named("Restored from the checkpoint, as the Trash no longer held them as they went in; anything still in the Trash is left there", quote(o.TrashLeft))
	named("Left as they were", quote(o.Kept))
	named("Not put back, since checkpoints don't hold them", quote(o.NotKept))
	return b.String()
}

// oneLine is a name as it is, or quoted if it holds a line break or other control
// character: the person's line is the notice's first, and the model is given the rest.
func oneLine(name string) string {
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return strconv.Quote(name)
	}
	return name
}

// putBackLine says in a person's words what they put back: how many files, and the
// first few by name. A file that went back as a move counts once, at the place it
// came back to.
// quoteName quotes a path for the model, cut to nameRunes first: a name can be
// as long as a file system allows, and the note is kept word for word.
func quoteName(p string) string {
	if r := []rune(p); len(r) > nameRunes {
		return strconv.Quote(string(r[:nameRunes])) + "…"
	}
	return strconv.Quote(p)
}

const nameRunes = 200

func putBackLine(o ckpt.Outcome) string {
	// A folder isn't one of the person's files: one made again or taken away is
	// left out of the count, and a move is one file, named where it came back to.
	away := map[string]bool{}
	for _, m := range o.Moved {
		away[m.From] = true
	}
	for _, f := range o.Folders {
		away[f] = true
	}
	var names []string
	seen := map[string]bool{}
	for _, list := range [][]string{o.Restored, o.Removed} {
		for _, p := range list {
			if !away[p] && !seen[p] {
				seen[p] = true
				names = append(names, oneLine(path.Base(p)))
			}
		}
	}
	switch len(names) {
	case 0:
		return "You put back nothing: the files were already as they were."
	case 1:
		return "You put back 1 file: " + names[0] + "." + trashLeftLine(o)
	}
	shown := names[:min(len(names), 3)]
	line := fmt.Sprintf("You put back %d files: %s", len(names), strings.Join(shown, ", "))
	if len(shown) < len(names) {
		line += fmt.Sprintf(" and %d more", len(names)-len(shown))
	}
	return line + "." + trashLeftLine(o)
}

// trashLeftLine says when a file a turn had moved to the Trash came back from the
// checkpoint instead, so that the person knows a copy may still be in their Trash.
func trashLeftLine(o ckpt.Outcome) string {
	switch n := len(o.TrashLeft); n {
	case 0:
		return ""
	case 1:
		return " " + oneLine(path.Base(o.TrashLeft[0])) + " came back from omni's copy, as the Trash no longer held it as it was; anything in the Trash is left there."
	default:
		return fmt.Sprintf(" %d came back from omni's copies, as the Trash no longer held them as they were; anything in the Trash is left there.", n)
	}
}
