package loop

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	folders "github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The delete check. Before a call deletes files in the person's folders that this
// turn didn't make, the person is asked: the files are named, and nothing runs
// until they say yes. Files the turn made itself, and anything in the session's
// temporary folder, go without asking, so the agent can tidy up after itself.
//
// "Made this turn" is the checkpoint's word (the file wasn't there before the turn)
// and the file's own: made since the turn started. A file the turn only renamed or
// wrote over is the person's still. A name in the person's message is no yes:
// words can be quoted, and a session that read a page could be steered to them.
//
// It is a judgment of the call's text (tools.Deletes), with the sandbox, the
// checkpoint that keeps each file a turn changes, and the Trash behind it. Only
// omni's own loop asks it: a wrapped agent's calls reach AuthorizeCall, which
// doesn't.

// maxDeleteWalk bounds the files the check counts in a folder a call deletes. A
// folder with more is asked about as it is.
const maxDeleteWalk = 2000

// deleteShown is how many file names a question lists.
const deleteShown = 12

// deleteAsk is what the person is asked about, when they are.
type deleteAsk struct {
	files  []string        // the person's files, by the name the session knows them by
	links  map[string]bool // of files, those that are links: the link goes, not its file
	more   bool            // more than the check counted
	unsure []string        // what deletes files the call doesn't name, as written
	trash  bool            // they go to the Trash
}

func (a deleteAsk) empty() bool { return len(a.files) == 0 && len(a.unsure) == 0 && !a.more }

// askBeforeDeleting is the delete check on one call.
func (s *Session) askBeforeDeleting(ctx context.Context, call tools.Call, env tools.Env) error {
	d := tools.Deletes(call.Name, call.Input, env.Workspace, s.home())
	if d.Empty() {
		return nil
	}
	ask := s.deletion(ctx, d, env)
	if ask.empty() {
		return nil
	}
	what := "deleting " + ask.summary()
	if ask.trash {
		what = "moving " + ask.summary() + " to the Trash"
	}
	if env.Gate == nil {
		return fmt.Errorf("%s needs the person's yes, and this session has nobody to ask, so it did not happen. Leave their files as they are", what)
	}
	req := event.ApprovalRequest{
		ApprovalID: event.ApprovalID("apr-" + call.ID + "-delete"),
		ToolCallID: call.ID,
		Subject:    event.Subject{Type: policy.SubjectTool, Tool: call.Name, Command: string(call.Input)},
		Title:      ask.title(),
		ReasonCode: event.ReasonPolicy,
		Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	decision, err := tools.Ask(ctx, event.ItemID(call.ID+"-approval-delete"), req, env)
	if err != nil {
		return err
	}
	if decision.Decision != event.AllowOnce {
		return deleteRefused(decision, what)
	}
	return nil
}

// deleteRefused is what the agent hears of a no to a delete. The no is to this step,
// as the person saw it: what it would do is named, and so are their own words when
// they gave any. Testing caught an agent told only "the person said no to deleting" a
// file, whose step also made the Trash folder, tell them they had declined the
// deletion, and try again the way they had just said not to. A no nobody gave (the
// session stopped, the ask expired) isn't called the person's.
func deleteRefused(decision event.ApprovalDecision, what string) error {
	if decision.IsAutomatic {
		return fmt.Errorf("this step, %s, was not approved, so nothing ran and their files are as they were", what)
	}
	return fmt.Errorf("the person said no to this step, %s, so nothing of it ran and their files are as they were.%s", what, decision.Said())
}

// deletion is what of d is the person's to be asked about.
func (s *Session) deletion(ctx context.Context, d tools.Deletion, env tools.Env) deleteAsk {
	ask := deleteAsk{trash: d.Trash, unsure: slices.Clone(d.Unsure)}
	mine := s.madeThisTurn(ctx, env.Turn)
	theirs := map[string]bool{}
	links := map[string]bool{}
	counted := 0
	add := func(p string) {
		if !theirs[p] && !mine(p) {
			theirs[p] = true
			if st, err := os.Lstat(p); err == nil && st.Mode()&fs.ModeSymlink != 0 {
				links[p] = true
			}
		}
	}
	// take counts the files a deleted path holds, as the person's or not.
	take := func(p string) {
		if !s.inFolders(p) {
			return // the sandbox's to refuse, or the session's temporary folder
		}
		st, err := os.Lstat(p)
		if err != nil {
			return
		}
		if !st.IsDir() {
			counted++
			add(p)
			return
		}
		err = filepath.WalkDir(p, func(q string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() {
				return nil
			}
			if counted++; counted > maxDeleteWalk {
				return fs.SkipAll
			}
			add(q)
			return nil
		})
		if err != nil || counted > maxDeleteWalk {
			ask.more = true
		}
	}
	for _, p := range d.Paths {
		take(p)
	}
	for _, m := range d.Moves {
		// A move within the person's folders keeps the file theirs, and a put back
		// moves it back. A move out of them takes it away.
		if s.inFolders(m.To) {
			continue
		}
		if m.From == "" {
			ask.unsure = append(ask.unsure, "mv "+m.Word)
			continue
		}
		take(m.From)
	}
	for _, p := range d.Replaced {
		if st, err := os.Lstat(p); err == nil && !st.IsDir() && s.inFolders(p) {
			add(p)
		}
	}
	ask.links = map[string]bool{}
	for p := range theirs {
		ask.files = append(ask.files, s.shown(p, env.Workspace))
		if links[p] {
			ask.links[s.shown(p, env.Workspace)] = true
		}
	}
	slices.Sort(ask.files)
	return ask
}

// madeThisTurn says a file was made by this turn: the checkpoint has it as new
// since the turn began, and the file says it was made since this run of it started.
// Without a checkpoint nothing is, and the person is asked.
func (s *Session) madeThisTurn(ctx context.Context, turn event.TurnID) func(string) bool {
	no := func(string) bool { return false }
	store := s.cfg.Checkpoints
	s.mu.Lock()
	var started time.Time
	if s.turn != nil && s.turn.id == turn {
		started = s.turn.started
	}
	s.mu.Unlock()
	if store == nil || started.IsZero() {
		return no
	}
	added, err := store.TurnAdded(ctx, turn)
	if err != nil {
		return no
	}
	root := store.Root()
	if r, err := folders.Canonical(root); err == nil {
		root = r
	}
	made := map[string]bool{}
	for _, rel := range added {
		made[filepath.Join(root, filepath.FromSlash(rel))] = true
	}
	return func(p string) bool {
		return made[realish(p)] && bornSince(p, started)
	}
}

// inFolders says p is in one of the person's folders the session can reach.
func (s *Session) inFolders(p string) bool {
	p = realish(p)
	for _, f := range s.folders() {
		root := realish(f.Path)
		if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// realish is p with links in the folders above it resolved, as far as they exist,
// and spelled as the disk spells them: on a disk that ignores case, another
// spelling of the person's folder is still theirs, and the sandbox, which spells
// paths the same way, lets it be written. The file itself isn't followed: a link is
// deleted, not what it leads to.
func realish(p string) string {
	p = filepath.Clean(p)
	if dir, err := folders.Canonical(filepath.Dir(p)); err == nil {
		return filepath.Join(dir, filepath.Base(p))
	}
	return p
}

// shown is the name a file is shown by: from the working folder when it is in it.
func (s *Session) shown(p, workspace string) string {
	if rel, err := filepath.Rel(realish(workspace), realish(p)); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return p
}

func (s *Session) home() string {
	h, _ := os.UserHomeDir()
	return h
}

// summary names what would go, for the model's error.
func (a deleteAsk) summary() string {
	switch {
	case len(a.files) == 1 && len(a.unsure) == 0 && !a.more:
		return fmt.Sprintf("%q", a.files[0])
	case len(a.files) > 0:
		return fmt.Sprintf("%d of the person's files", len(a.files))
	}
	return "files the call doesn't name"
}

// title is the question. Names are quoted as they are, never cleaned: the person
// reads what would go.
func (a deleteAsk) title() string {
	var b strings.Builder
	verb := "Delete"
	if a.trash {
		verb = "Move to the Trash"
	}
	switch n := len(a.files); {
	case n == 1 && !a.more:
		// A link is named as one: it is the link that goes, not the file it leads to.
		what := "your file"
		if a.links[a.files[0]] {
			what = "the link"
		}
		if a.trash {
			fmt.Fprintf(&b, "Move %s %q to the Trash?", what, a.files[0])
		} else {
			fmt.Fprintf(&b, "Delete %s %q?", what, a.files[0])
		}
	case n > 0:
		more := ""
		if a.more {
			more = " or more"
		}
		fmt.Fprintf(&b, "%s %d%s of your files?", verb, n, more)
		for _, f := range a.files[:min(n, deleteShown)] {
			fmt.Fprintf(&b, "\n%q", f)
		}
		if n > deleteShown {
			fmt.Fprintf(&b, "\nand %d more", n-deleteShown)
		}
	default:
		b.WriteString("Allow omni to run a command that may delete your files?")
	}
	for _, u := range a.unsure {
		fmt.Fprintf(&b, "\nIt runs %q, which may delete files it doesn't name.", u)
	}
	// That a file can be taken back from the Trash is said once it is there (the
	// trash tool's result), not here: the move can still fail, and the person's answer
	// stays on the log as this question.
	if !a.trash {
		them := "them"
		if len(a.files) == 1 && !a.more && len(a.unsure) == 0 {
			them = "it"
		}
		fmt.Fprintf(&b, "\nPutting this turn back can bring %s back.", them)
	}
	return b.String()
}
