package checkpoint

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// Target says where a revert goes. The zero Target undoes the latest turn that
// hasn't been undone, so a second revert goes back one more.
type Target struct {
	// AfterTurn is the state after that turn, where 1 is the session's first and 0
	// is the state before it changed anything.
	AfterTurn *int
	// Turn is the same by ID.
	Turn event.TurnID
	// Checkpoint is a state's ID, which is how a revert itself is undone.
	Checkpoint string
	// UndoTurn puts back only what that turn changed: its paths go back to how they
	// were before it, and the rest stay as they are. A later turn's change to one of
	// those paths goes too, and Outcome.Later names them.
	UndoTurn event.TurnID
}

// RevertOptions is a request to revert.
type RevertOptions struct {
	Target Target
	// Turns are the session's turns in order, from its log.
	Turns []event.TurnID
	// Force overwrites what Revert would otherwise refuse to. What that overwrites
	// goes in the store first, so it can be had back from Undo. Places Revert can't
	// write stay refused.
	Force bool
	// DryRun works everything out and writes nothing.
	DryRun bool
	// Key makes a retry of the same request do nothing.
	Key string
	// Check says whether the session may write a path. It is asked for each path
	// before anything changes, and again as each change is made, of where it really
	// lands: the folder as it was opened, one name at a time and through no link.
	Check func(path string) error
	// Paths, if any, limits the revert to these paths, relative to the working tree
	// with / between names, and to what is under them. Everything else stays as it
	// is. With Target.UndoTurn they are some of that turn's paths.
	Paths []string
}

// Conflict is a path a revert won't touch.
type Conflict struct {
	Path string `json:"path"`
	Why  string `json:"why"`
	// Fixed means Force doesn't change the answer.
	Fixed bool `json:"fixed,omitempty"`
}

// Outcome is what a revert did, or with DryRun would do.
type Outcome struct {
	// Reverted says it went ahead. It doesn't with conflicts, unless forced.
	Reverted bool `json:"reverted"`
	// To is the state it went to.
	To string `json:"to"`
	// Undo is the state to revert to, to have back what was there before.
	Undo string `json:"undo,omitempty"`
	// Restored and Removed are what it changed.
	Restored []string `json:"restored,omitempty"`
	Removed  []string `json:"removed,omitempty"`
	// Folders is what of Restored and Removed is only a folder, at both ends: made
	// again or taken away. A count of files a person reads leaves these out.
	Folders []string `json:"folders,omitempty"`
	// Trashed is what of Removed went to the person's Trash rather than away: every
	// file and link, when the store has a Trash. Folders go only once empty.
	Trashed []string `json:"trashed,omitempty"`
	// Moved is what went back as a move: a file a turn moved, taken from where the
	// turn left it back to where it was, which needs no Trash and leaves no second
	// copy. Both ends are in Restored and Removed too, and neither is in Trashed.
	Moved []Move `json:"moved,omitempty"`
	// FromTrash is what of Restored a turn had moved to the person's Trash and went
	// back as that same file, taken out of the Trash, so no copy is left there.
	// TrashLeft is what a turn had moved to the Trash and came back from the store
	// instead, because the Trash no longer held it as it went in: any copy still
	// there is left alone. Neither is known before a revert runs.
	FromTrash []string `json:"fromTrash,omitempty"`
	TrashLeft []string `json:"trashLeft,omitempty"`
	// Later is what of an UndoTurn's paths a later turn changed too: putting them
	// back undoes that as well.
	Later []string `json:"later,omitempty"`
	// Kept is what differs from the state and was left alone: something other than
	// the session changed it, and the session didn't.
	Kept []string `json:"kept,omitempty"`
	// Conflicts is what would have been overwritten.
	Conflicts []Conflict `json:"conflicts,omitempty"`
	// NotKept is what changed and was never in the store, so it wasn't put back:
	// secrets by name and files too big to keep.
	NotKept []string `json:"notKept,omitempty"`
	// Exact says the working tree now is the state, to the byte. Anything in Kept,
	// or a conflict that was skipped, makes this false, and says so.
	Exact bool `json:"exact"`
	// Repeat says this request was already carried out, and nothing happened now.
	Repeat bool `json:"repeat,omitempty"`
}

// Move is a file going back from where a turn moved it to where it was.
type Move struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Errors a revert can give, which a client can act on.
var (
	ErrNothingToRevert = errors.New("this session hasn't changed anything to revert")
	ErrNoSuchTarget    = errors.New("no such checkpoint")
	ErrBadPath         = errors.New("not a path in the working tree")
)

// selection is the paths a revert covers. The zero selection covers everything.
type selection map[string]bool

func newSelection(paths []string) (selection, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	sel := selection{}
	for _, p := range paths {
		if p == "" || path.IsAbs(p) || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsRune(p, 0) {
			return nil, fmt.Errorf("%w: %q", ErrBadPath, p)
		}
		sel[p] = true
	}
	return sel, nil
}

// has says whether the selection covers a path: it is one of them, or under one.
func (sel selection) has(p string) bool {
	if sel == nil {
		return true
	}
	for q := p; ; q = path.Dir(q) {
		if sel[q] {
			return true
		}
		if q == "." || q == "/" {
			return false
		}
	}
}

func (sel selection) list() []string {
	if sel == nil {
		return nil
	}
	return sortedKeys(sel)
}

// Revert takes the working tree back to a state, and only as far as the session
// took it. Between that state and now, each path is one of three things:
//
//   - The session changed it, and nothing else did: it goes back.
//   - Something else changed it, and the session didn't: it stays, and is named.
//   - Both: that's a conflict. Going back would lose what someone else did, so
//     nothing at all changes, and the conflicts are named, unless Force says to go
//     ahead. Going ahead keeps a copy first, in a state Undo names.
//
// "Something else" is anything that happened outside the session's tool calls: see
// the package comment. A file is also a conflict if it isn't what the last state
// says, which is how a file the store has no say over is kept from being overwritten.
//
// Conflicts are all decided before the first write, and every object needed is read
// and checked first too, so a refused revert or a damaged store changes nothing. If a
// write then fails, what's been done stays done, the state after it is recorded, and
// Undo still works.
func (s *Store) Revert(ctx context.Context, o RevertOptions) (Outcome, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return Outcome{}, err
	}
	defer unlock()
	if err := s.load(); err != nil {
		return Outcome{}, err
	}
	if o.Key != "" {
		i := slices.IndexFunc(s.records, func(r Record) bool { return r.Kind == KindRevert && r.Key == o.Key })
		if i >= 0 {
			return Outcome{Reverted: true, To: s.records[i].Target, Repeat: true}, nil
		}
	}
	if len(s.records) == 0 {
		return Outcome{}, ErrNothingToRevert
	}
	now, err := s.walk(ctx)
	if err != nil {
		return Outcome{}, err
	}
	chain := s.records
	if head, _ := s.head(); head.tree != now.tree {
		// What's here now goes in as what it is, so a forced revert can be undone. A
		// dry run writes no state, and works from the same list.
		if o.DryRun {
			chain = append(slices.Clone(chain), Record{Kind: KindOutside, ID: "cp" + strconv.Itoa(head.n+1), n: head.n + 1, tree: now.tree})
		} else {
			if _, err := s.add(Record{Kind: KindOutside}, now); err != nil {
				return Outcome{}, err
			}
			chain = s.records
		}
	}
	at, err := findTarget(chain, o.Target, o.Turns)
	if err != nil {
		return Outcome{}, err
	}
	sel, err := newSelection(o.Paths)
	if err != nil {
		return Outcome{}, err
	}
	var later []string
	if o.Target.UndoTurn != "" {
		turned, after, err := s.turnPaths(chain, o.Target.UndoTurn)
		if err != nil {
			return Outcome{}, err
		}
		if sel == nil {
			sel = turned
		}
		later = after
		if len(o.Paths) > 0 {
			// One end of a move put back alone would leave the file in the Trash, or
			// twice: the other end comes too, and goes through the same checks.
			if sel, err = s.withPartners(sel, turned, chain[at].tree, chain[len(chain)-1].tree); err != nil {
				return Outcome{}, err
			}
		}
	}
	head, target := chain[len(chain)-1], chain[at]
	if head.n == target.n {
		return Outcome{To: target.ID, Exact: true}, nil
	}
	out := Outcome{To: target.ID, Undo: head.ID, NotKept: filterPaths(notKept(target.Skips, now.skipped), sel)}
	out.Later = filterPaths(later, sel)

	root, err := os.OpenRoot(s.root)
	if err != nil {
		return Outcome{}, fmt.Errorf("checkpoint: %w", err)
	}
	defer root.Close()
	p, err := s.plan(root, chain, at, o, sel)
	if err != nil {
		return Outcome{}, err
	}
	out.Conflicts, out.Kept = p.conflicts, p.kept
	refused := slices.ContainsFunc(p.conflicts, func(c Conflict) bool { return c.Fixed || !o.Force })
	if refused {
		return out, nil
	}
	for _, w := range p.writes {
		if w.want.exists() {
			out.Restored = append(out.Restored, w.path)
		} else {
			out.Removed = append(out.Removed, w.path)
		}
		if (w.want.isDir() || !w.want.exists()) && (w.was.isDir() || !w.was.exists()) {
			out.Folders = append(out.Folders, w.path)
		}
		if s.trashes(w) && !w.want.exists() && !p.sources[w.path] {
			out.Trashed = append(out.Trashed, w.path)
		}
		if from, ok := p.moves[w.path]; ok {
			out.Moved = append(out.Moved, Move{From: from, To: w.path})
		}
	}
	if o.DryRun {
		out.Exact = len(p.kept) == 0
		return out, nil
	}
	p.trashed = trashedSince(chain[at+1:])
	// Everything has to be readable before anything is written.
	for _, w := range p.writes {
		if w.want.exists() && !w.want.isDir() {
			if _, err := s.get(w.want.oid, typeBlob); err != nil {
				return out, err
			}
		}
	}
	tw, err := openTree(root, s.root, o.Check)
	if err != nil {
		return out, err
	}
	applied := s.apply(root, tw, p, o.Force, &out)
	tw.Close()
	after, err := s.walk(ctx)
	if err != nil {
		return out, errors.Join(applied, err)
	}
	if _, err := s.add(Record{Kind: KindRevert, Target: target.ID, Key: o.Key, Paths: sel.list()}, after); err != nil {
		return out, errors.Join(applied, err)
	}
	out.Reverted = true
	out.Exact = sel == nil && after.tree == target.tree
	differs := false
	// A directory that couldn't go, say for the .git left in it, is named too.
	err = s.diffTrees(target.tree, after.tree, "", func(c change) {
		if !sel.has(c.path) {
			return
		}
		differs = true
		if !slices.Contains(out.Kept, c.path) && !slices.ContainsFunc(out.Conflicts, func(k Conflict) bool { return k.Path == c.path }) {
			out.Kept = append(out.Kept, c.path)
		}
	})
	if sel != nil {
		out.Exact = !differs
	}
	return out, errors.Join(applied, err)
}

// notKept lists what isn't as the target saw it, of what no state holds.
func notKept(then, now []Skipped) []string {
	was := map[string]Skipped{}
	for _, s := range then {
		was[s.Path] = s
	}
	var out []string
	for _, s := range now {
		if old, ok := was[s.Path]; !ok || old != s {
			out = append(out, s.Path)
		}
		delete(was, s.Path)
	}
	for p := range was {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// filterPaths keeps what a selection covers.
func filterPaths(paths []string, sel selection) []string {
	if sel == nil {
		return paths
	}
	var out []string
	for _, p := range paths {
		if sel.has(p) {
			out = append(out, p)
		}
	}
	return out
}

// turnPaths lists what a turn's tool calls changed, and of that what calls after the
// turn's last changed again.
func (s *Store) turnPaths(chain []Record, turn event.TurnID) (selection, []string, error) {
	sel, again := selection{}, map[string]bool{}
	last := -1
	for i, r := range chain {
		if i == 0 || r.Kind != KindCall || r.Turn != turn {
			continue
		}
		last = i
		if err := s.diffTrees(chain[i-1].tree, r.tree, "", func(c change) { sel[c.path] = true }); err != nil {
			return nil, nil, err
		}
	}
	if last < 0 {
		return nil, nil, fmt.Errorf("%w: turn %s changed no files", ErrNothingToRevert, turn)
	}
	for i := last + 1; i < len(chain); i++ {
		if chain[i].Kind != KindCall {
			continue
		}
		if err := s.diffTrees(chain[i-1].tree, chain[i].tree, "", func(c change) {
			if sel[c.path] {
				again[c.path] = true
			}
		}); err != nil {
			return nil, nil, err
		}
	}
	return sel, sortedKeys(again), nil
}

// findTarget says which state of chain a target means.
func findTarget(chain []Record, t Target, turns []event.TurnID) (int, error) {
	if t.UndoTurn != "" {
		// The state before the turn's first call: its paths go back to that.
		i := slices.IndexFunc(chain, func(r Record) bool { return r.Kind == KindCall && r.Turn == t.UndoTurn })
		if i < 0 {
			if !slices.Contains(turns, t.UndoTurn) {
				return 0, fmt.Errorf("%w: turn %s", ErrNoSuchTarget, t.UndoTurn)
			}
			return 0, fmt.Errorf("%w: turn %s changed no files that are kept", ErrNothingToRevert, t.UndoTurn)
		}
		if i == 0 {
			return 0, fmt.Errorf("%w: this session's checkpoints start after that turn", ErrNoSuchTarget)
		}
		return i - 1, nil
	}
	if t.Checkpoint != "" {
		i := slices.IndexFunc(chain, func(r Record) bool { return r.ID == t.Checkpoint })
		if i < 0 {
			return 0, fmt.Errorf("%w: %s", ErrNoSuchTarget, t.Checkpoint)
		}
		return i, nil
	}
	if t.Turn != "" {
		i := slices.Index(turns, t.Turn)
		if i < 0 {
			return 0, fmt.Errorf("%w: turn %s", ErrNoSuchTarget, t.Turn)
		}
		return afterTurn(chain, i+1, turns)
	}
	if t.AfterTurn != nil {
		if *t.AfterTurn < 0 || *t.AfterTurn > len(turns) {
			return 0, fmt.Errorf("%w: this session has %d turns", ErrNoSuchTarget, len(turns))
		}
		return afterTurn(chain, *t.AfterTurn, turns)
	}
	return lastTurn(chain)
}

// afterTurn is the state just before the first thing a later turn changed. That's
// the state after turn n, along with what happened outside the session between them,
// which a revert leaves alone anyway.
func afterTurn(chain []Record, n int, turns []event.TurnID) (int, error) {
	// The oldest state is as far as anything goes: a fork's copied turns, or ones
	// retention has let go, can't be gone back to, and mustn't quietly land there.
	if first := slices.Index(turns, chain[0].Turn); first > n {
		return 0, fmt.Errorf("%w: this session's checkpoints start after turn %d", ErrNoSuchTarget, first)
	}
	later := map[event.TurnID]bool{}
	for _, t := range turns[n:] {
		later[t] = true
	}
	for i, r := range chain {
		if r.Kind == KindCall && later[r.Turn] {
			return i - 1, nil
		}
	}
	// No later turn changed anything, so that turn's end is the end of the list,
	// unless a revert has since taken the tree away from there.
	end := len(chain) - 1
	reverted := false
	for i := end; i >= 0; i-- {
		switch chain[i].Kind {
		case KindRevert:
			reverted = true
		case KindCall, KindBase:
			if reverted {
				return i, nil
			}
			return end, nil
		}
	}
	return end, nil
}

// lastTurn is the state before the latest turn still in effect. A revert takes the
// session to its target, so the search carries on from there.
func lastTurn(chain []Record) (int, error) {
	i := len(chain) - 1
	for i > 0 && chain[i].Kind != KindCall {
		// A revert of some paths left the turn in effect, as an outside change does.
		if chain[i].Kind != KindRevert || len(chain[i].Paths) > 0 {
			i--
			continue
		}
		next := slices.IndexFunc(chain[:i], func(r Record) bool { return r.ID == chain[i].Target })
		if next < 0 {
			return 0, ErrNothingToRevert
		}
		i = next
	}
	if chain[i].Kind != KindCall {
		return 0, ErrNothingToRevert
	}
	turn, start := chain[i].Turn, i
	for j := i - 1; j > 0; j-- {
		if chain[j].Kind == KindCall && chain[j].Turn == turn {
			start = j
		} else if chain[j].Kind != KindOutside {
			break
		}
	}
	return start - 1, nil
}

// write is one path to change.
type write struct {
	path string
	want entry // nothing means remove
	was  entry // what was there when this was decided
	left entry // what the session last left there
}

type revertPlan struct {
	writes []write
	// moves pairs a write that brings a file back (the key) with one that takes the
	// same file away from where a turn moved it (the value): see pairMoves. sources
	// are the values.
	moves   map[string]string
	sources map[string]bool
	held    []write // already right, as long as a write doesn't take them away
	// trashed is where in the Trash the turns being put back sent each path's
	// file, the latest first: see Store.fromTrash.
	trashed   map[string][]trash.Item
	kept      []string
	conflicts []Conflict
	target    map[string]entry
}

// plan decides what happens to each path, and writes nothing. Only what sel covers
// is looked at.
func (s *Store) plan(root *os.Root, chain []Record, at int, o RevertOptions, sel selection) (*revertPlan, error) {
	session, others := map[string]bool{}, map[string]bool{}
	for i := at + 1; i < len(chain); i++ {
		into := session
		if chain[i].Kind == KindOutside {
			into = others
		}
		if err := s.diffTrees(chain[i-1].tree, chain[i].tree, "", func(c change) {
			if sel.has(c.path) {
				into[c.path] = true
			}
		}); err != nil {
			return nil, err
		}
	}
	target, err := s.flatten(chain[at].tree)
	if err != nil {
		return nil, err
	}
	last, err := s.flatten(chain[len(chain)-1].tree)
	if err != nil {
		return nil, err
	}
	// What the session itself last left, before anything outside it since: a move
	// is paired by that, so a file put at a moved file's old place since doesn't
	// hide the move.
	left := last
	for i := len(chain) - 1; i > at; i-- {
		if chain[i].Kind == KindOutside {
			continue
		}
		if i != len(chain)-1 {
			if left, err = s.flatten(chain[i].tree); err != nil {
				return nil, err
			}
		}
		break
	}
	p := &revertPlan{target: target}
	for _, rel := range sortedKeys(others) {
		if session[rel] {
			continue
		}
		if cur, err := s.current(root, rel); err == nil && !same(cur, target[rel]) {
			p.kept = append(p.kept, rel)
		}
	}
	for _, rel := range sortedKeys(session) {
		want := target[rel]
		cur, err := s.current(root, rel)
		if err != nil {
			return nil, err
		}
		if same(cur, want) {
			if want.exists() {
				p.held = append(p.held, write{path: rel, want: want, was: cur})
			}
			continue
		}
		switch {
		case others[rel]:
			p.conflicts = append(p.conflicts, Conflict{Path: rel, Why: "it was also changed outside this session's tool calls"})
		case !same(cur, last[rel]):
			p.conflicts = append(p.conflicts, Conflict{Path: rel, Why: "it isn't what this session last left there"})
		}
		if o.Check != nil {
			if err := o.Check(path.Join(s.root, rel)); err != nil {
				p.conflicts = append(p.conflicts, Conflict{Path: rel, Why: err.Error(), Fixed: true})
				continue
			}
		}
		p.writes = append(p.writes, write{path: rel, want: want, was: cur, left: left[rel]})
	}
	p.checkShape(root)
	p.moves, p.sources = pairMoves(p.writes), map[string]bool{}
	for _, from := range p.moves {
		p.sources[from] = true
	}
	return p, nil
}

// placed is a file at a path, for pairing moves.
type placed struct {
	path string
	e    entry
}

// pairMoves finds the files a revert would take away from one place, as the session
// left them, and bring back, the same to the byte and mode, at another: what a turn
// moved. Each such pair goes back as a move (moveBack). Otherwise the file would go
// to the Trash and come back from the store, and if the Trash failed it would be
// there twice. Among identical files a same name pairs first, then the order of the
// paths. A pair that differs only by case is left alone: on a disk that folds case
// that is one file, which apply's look at what was held deals with.
func pairMoves(writes []write) map[string]string {
	var gone, back []placed
	for _, w := range writes {
		switch {
		case w.left.exists() && !w.left.isDir() && w.was.exists() && !w.was.isDir() && !w.want.exists():
			gone = append(gone, placed{w.path, w.left})
		case w.want.exists() && !w.want.isDir() && !w.was.isDir() && !w.left.exists():
			back = append(back, placed{w.path, w.want})
		}
	}
	return pairPlaced(gone, back)
}

// pairPlaced pairs files taken away with files brought back, as pairMoves says,
// keyed by where each comes back.
func pairPlaced(gone, back []placed) map[string]string {
	if len(gone) == 0 || len(back) == 0 {
		return nil
	}
	free := map[entry][]string{}
	for _, g := range gone {
		free[g.e] = append(free[g.e], g.path)
	}
	pairs := map[string]string{}
	take := func(b placed, ok func(string) bool) {
		from := free[b.e]
		for i, f := range from {
			if ok(f) && !strings.EqualFold(f, b.path) {
				pairs[b.path] = f
				free[b.e] = slices.Delete(from, i, i+1)
				return
			}
		}
	}
	for _, b := range back {
		take(b, func(f string) bool { return path.Base(f) == path.Base(b.path) })
	}
	for _, b := range back {
		if _, done := pairs[b.path]; !done {
			take(b, func(string) bool { return true })
		}
	}
	return pairs
}

// withPartners adds to sel the other end of every move, of the turn's paths, that
// has one end in sel. from is the state a revert goes to, and to the latest.
func (s *Store) withPartners(sel, turned selection, from, to oid) (selection, error) {
	then, err := s.flatten(from)
	if err != nil {
		return nil, err
	}
	now, err := s.flatten(to)
	if err != nil {
		return nil, err
	}
	var gone, back []placed
	for _, rel := range sortedKeys(turned) {
		was, is := then[rel], now[rel]
		switch {
		case is.exists() && !is.isDir() && !was.exists():
			gone = append(gone, placed{rel, is})
		case was.exists() && !was.isDir() && !is.exists():
			back = append(back, placed{rel, was})
		}
	}
	out := maps.Clone(sel)
	for b, g := range pairPlaced(gone, back) {
		if sel.has(b) || sel.has(g) {
			out[b], out[g] = true, true
		}
	}
	return out, nil
}

// checkShape finds writes that would have to go through or remove something the
// plan doesn't cover: a link or a file where a folder has to be, or a folder holding
// things a revert doesn't touch. No force gets past these.
func (p *revertPlan) checkShape(root *os.Root) {
	planned := map[string]bool{}
	for _, w := range p.writes {
		planned[w.path] = true
	}
	for _, w := range p.writes {
		for dir := path.Dir(w.path); w.want.exists() && dir != "."; dir = path.Dir(dir) {
			info, err := root.Lstat(dir)
			if err == nil && !info.IsDir() && !planned[dir] {
				p.conflicts = append(p.conflicts, Conflict{Path: w.path, Why: dir + " isn't a folder any more", Fixed: true})
				break
			}
		}
		if w.want.exists() && !w.want.isDir() && w.was.isDir() {
			if name, full := fullOfOthers(root, w.path, planned); full {
				p.conflicts = append(p.conflicts, Conflict{Path: w.path, Why: name + " is in the way, and isn't this session's", Fixed: true})
			}
		}
	}
}

// fullOfOthers looks for something in a directory that won't be gone by the time the
// directory has to be.
func fullOfOthers(root *os.Root, dir string, planned map[string]bool) (string, bool) {
	f, err := root.Open(dir)
	if err != nil {
		return dir, true
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return dir, true
	}
	for _, name := range names {
		child := path.Join(dir, name)
		if planned[child] {
			continue
		}
		if info, err := root.Lstat(child); err == nil && info.IsDir() {
			if found, full := fullOfOthers(root, child, planned); full {
				return found, true
			}
			continue
		}
		return child, true
	}
	return "", false
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// flatten lists everything in a tree, directories as well.
func (s *Store) flatten(tree oid) (map[string]entry, error) {
	out := map[string]entry{}
	var visit func(o oid, prefix string) error
	visit = func(o oid, prefix string) error {
		entries, err := s.readTree(o)
		if err != nil {
			return err
		}
		for _, n := range entries {
			out[prefix+n.name] = n.entry
			if n.isDir() {
				if err := visit(n.oid, prefix+n.name+"/"); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return out, visit(tree, "")
}

// same says two entries hold the same thing. Any two directories do: what's in them
// are paths of their own.
func same(a, b entry) bool {
	if a.isDir() && b.isDir() {
		return true
	}
	return a == b
}

// current says what a path holds on disk now, however a walk treats it. It goes one
// name at a time, because a link on the way means the path isn't there: the link
// is, and that isn't the same thing.
func (s *Store) current(root *os.Root, rel string) (entry, error) {
	walked := ""
	for name := range strings.SplitSeq(rel, "/") {
		walked = path.Join(walked, name)
		info, err := root.Lstat(walked)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return entry{}, nil
		}
		if err != nil {
			return entry{}, fmt.Errorf("checkpoint: %w", err)
		}
		switch {
		case walked == rel:
			return describe(root, rel, info)
		case !info.IsDir():
			return entry{}, nil
		}
	}
	return entry{}, nil
}

// describe gives an entry for what's at a path, as a walk would.
func describe(root *os.Root, rel string, info os.FileInfo) (entry, error) {
	mode := info.Mode()
	switch {
	case mode.IsDir():
		return entry{mode: modeDir, oid: emptyTree}, nil
	case mode&os.ModeSymlink != 0:
		target, err := root.Readlink(rel)
		if err != nil {
			return entry{}, fmt.Errorf("checkpoint: %w", err)
		}
		return entry{mode: modeLink, oid: hashObject(typeBlob, []byte(target))}, nil
	case mode.IsRegular() && info.Size() <= maxFileBytes:
		data, opened, err := readNoFollow(root, rel, maxFileBytes)
		if err != nil {
			return entry{}, fmt.Errorf("checkpoint: %w", err)
		}
		return entry{mode: modeFile | uint32(opened.Mode().Perm()), oid: hashObject(typeBlob, data)}, nil
	}
	// A pipe, or something too big: it matches nothing a store holds.
	return entry{mode: modeFile}, nil
}

// apply carries out a plan: everything that goes first, deepest first, and then
// what comes back, shallowest first. What goes wrong doesn't stop the rest, since a
// tree half way back is worse than one with a named hole. A path that changed since
// the plan is a conflict the plan couldn't see, and is left alone. Every change goes
// through tw, so a folder made a link since the plan is never written through, and
// the check is asked again of where each change really lands.
func (s *Store) apply(root *os.Root, tw *treeWriter, p *revertPlan, force bool, out *Outcome) error {
	var failed []error
	drop := func(w write, why string) {
		out.Conflicts = append(out.Conflicts, Conflict{Path: w.path, Why: why})
		out.Restored = slices.DeleteFunc(out.Restored, func(r string) bool { return r == w.path })
		out.Removed = slices.DeleteFunc(out.Removed, func(r string) bool { return r == w.path })
		out.Trashed = slices.DeleteFunc(out.Trashed, func(r string) bool { return r == w.path })
		out.Folders = slices.DeleteFunc(out.Folders, func(r string) bool { return r == w.path })
		out.Moved = slices.DeleteFunc(out.Moved, func(m Move) bool { return m.From == w.path || m.To == w.path })
	}
	// settled says there's nothing to do at a path, or nothing that may be done. An
	// empty directory can have gone already, with the last thing in it.
	settled := func(w write) bool {
		cur, err := s.current(root, w.path)
		if err == nil && same(cur, w.want) {
			return true
		}
		if force || (err == nil && same(cur, w.was)) {
			return false
		}
		drop(w, "it changed while the revert ran")
		return true
	}
	// put restores a path. One a link or the check stopped, when it came to it, is
	// a conflict like any other, and isn't counted as put back.
	put := func(w write) {
		err := s.restore(tw, w, p.trashed[w.path], out)
		switch {
		case err == nil:
		case errors.Is(err, errNotAFolder), errors.Is(err, errRefused):
			drop(w, err.Error())
		default:
			failed = append(failed, fmt.Errorf("%s: %w", w.path, err))
		}
	}
	// clear empties a path for what comes back there.
	clear := func(w write) {
		if settled(w) {
			return
		}
		if err := s.take(tw, w); err != nil {
			switch {
			case errors.Is(err, os.ErrNotExist):
			case errors.Is(err, errNotAFolder), errors.Is(err, errRefused):
				drop(w, err.Error())
				return
			case s.trashes(w):
				drop(w, err.Error())
				return
			case w.was.isDir() && !w.want.exists():
				return // something the store doesn't hold is in it, and it stays
			default:
				failed = append(failed, fmt.Errorf("%s: %w", w.path, err))
				return
			}
		}
		if !w.want.exists() {
			s.tidy(tw, path.Dir(w.path), p.target)
		}
	}
	// A folder that holds a file about to move back out of it can only be cleared
	// once that file has gone: a turn that deleted the file a, made the folder a/ and
	// moved b.txt into it.
	holdsASource := func(dir string) bool {
		for src := range p.sources {
			if strings.HasPrefix(src, dir+"/") {
				return true
			}
		}
		return false
	}
	var afterMoves []write
	backward := slices.Clone(p.writes)
	slices.Reverse(backward)
	for _, w := range backward {
		// A move's source goes when it moves, below.
		if p.sources[w.path] {
			continue
		}
		// Whatever comes back as a file or a folder has to find the place empty.
		if !w.was.exists() || (w.want.exists() && (same(w.was, w.want) || (!w.want.isDir() && !w.was.isDir()))) {
			continue
		}
		if w.was.isDir() && holdsASource(w.path) {
			afterMoves = append(afterMoves, w)
			continue
		}
		clear(w)
	}
	byPath := map[string]write{}
	for _, w := range p.writes {
		byPath[w.path] = w
	}
	for _, w := range p.writes {
		if from, ok := p.moves[w.path]; ok && w.want.exists() {
			s.moveBack(root, tw, p, byPath[from], w, drop, put, out)
		}
	}
	for _, w := range afterMoves {
		clear(w)
	}
	for _, w := range p.writes {
		if _, moved := p.moves[w.path]; moved || !w.want.exists() {
			continue
		}
		put(w)
	}
	// On a disk that folds case, or Unicode, a rename of A to a looks like A being
	// fine and a having to go, and they're one file. So what was right is looked at
	// again now, and put back if a removal took it with it.
	for _, w := range p.held {
		if cur, err := s.current(root, w.path); err == nil && !cur.exists() {
			put(w)
		}
	}
	return errors.Join(failed...)
}

// moveBack carries out one move of a plan: the file the turn moved goes from where
// it is now (from) back to where it was (to). Nothing is brought back while what
// would have gone is still there, so a failure leaves the file where the turn left
// it, once, and both paths are named.
//
// A file at from that isn't the one the turn moved any more (edited since, which
// only a forced revert gets this far with) goes to the Trash, and to comes back from
// the store, as for any other file. So does one that can't be moved: a disk that
// can't rename without replacing, or a move the check stopped. Something at to now
// (again, only when forced) goes to the Trash first; the store has it, for Undo, and
// the outcome says so whatever happens next.
func (s *Store) moveBack(root *os.Root, tw *treeWriter, p *revertPlan, from, to write, drop func(write, string), put func(write), out *Outcome) {
	var occupant *write
	failed := func(why string) {
		drop(from, why)
		drop(to, why)
		if occupant != nil && s.trashes(*occupant) {
			out.Trashed = append(out.Trashed, to.path)
		}
	}
	// instead takes the file at from to the Trash, when there is one, and puts to
	// back from the store.
	instead := func() {
		cur, err := s.current(root, from.path)
		switch {
		case err != nil:
			failed(err.Error())
			return
		case cur.isDir():
			failed("it changed while the revert ran")
			return
		case cur.exists():
			taken := write{path: from.path, was: cur}
			if err := s.take(tw, taken); err != nil {
				failed(err.Error())
				return
			}
			if s.trashes(taken) {
				out.Trashed = append(out.Trashed, from.path)
			}
		}
		out.Moved = slices.DeleteFunc(out.Moved, func(m Move) bool { return m.To == to.path })
		if occupant != nil && s.trashes(*occupant) {
			out.Trashed = append(out.Trashed, to.path)
		}
		s.tidy(tw, path.Dir(from.path), p.target)
		put(to)
	}
	cur, err := s.current(root, from.path)
	if err != nil {
		failed(err.Error())
		return
	}
	if !cur.exists() || cur.isDir() {
		failed("it changed while the revert ran")
		return
	}
	if cur != to.want {
		instead()
		return
	}
	there, err := s.current(root, to.path)
	if err != nil {
		failed(err.Error())
		return
	}
	if there.exists() {
		if there.isDir() || there != to.was {
			failed("it changed while the revert ran")
			return
		}
		taken := write{path: to.path, was: there}
		if err := s.take(tw, taken); err != nil {
			failed(err.Error())
			return
		}
		occupant = &taken
	}
	if err := s.rename(tw, from.path, to.path); err != nil {
		if errors.Is(err, os.ErrExist) {
			failed("something is at " + to.path + " now")
			return
		}
		instead()
		return
	}
	if occupant != nil && s.trashes(*occupant) {
		out.Trashed = append(out.Trashed, to.path)
	}
	s.tidy(tw, path.Dir(from.path), p.target)
}

// rename moves what is at from to to, through folders held one name at a time and
// the check asked of both, and never over something at to: that is os.ErrExist. A
// disk that can't promise that gets no move.
func (s *Store) rename(tw *treeWriter, from, to string) error {
	src, sname, err := tw.parent(from, false)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := src.allowed(tw, sname); err != nil {
		return fmt.Errorf("%s %w: %w", from, errRefused, err)
	}
	dst, dname, err := tw.parent(to, true)
	if err != nil {
		return err
	}
	defer dst.Close()
	if err := dst.allowed(tw, dname); err != nil {
		return fmt.Errorf("%s %w: %w", to, errRefused, err)
	}
	if err := noReplace(src.fd, sname, dst.fd, dname); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return os.ErrExist
		}
		return &fs.PathError{Op: "rename", Path: from, Err: err}
	}
	return nil
}

// noReplace is renameNoReplace, but for tests of a disk that can't do it.
var noReplace = renameNoReplace

// errRefused is a change the check said no to when it came to be made.
var errRefused = errors.New("can't be changed")

// take takes away what is at a path: to the Trash, for a file or a link, when the
// store has one, and otherwise for good.
func (s *Store) take(tw *treeWriter, w write) error {
	dir, name, err := tw.parent(w.path, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.allowed(tw, name); err != nil {
		return fmt.Errorf("%s %w: %w", w.path, errRefused, err)
	}
	if !s.trashes(w) {
		return dir.remove(name)
	}
	f, err := dir.file()
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = s.opts.Trash.Move(f, name, filepath.Join(s.root, filepath.FromSlash(w.path)))
	return err
}

// trashes says a write takes away a file or a link, which goes to the Trash.
func (s *Store) trashes(w write) bool {
	return s.opts.Trash != nil && w.was.exists() && !w.was.isDir()
}

// tidy removes the directories a path left empty, up to one the target has. A
// folder with anything in it doesn't go, so nothing else can go with them.
func (s *Store) tidy(tw *treeWriter, dir string, target map[string]entry) {
	for dir != "." && !target[dir].exists() {
		parent, name, err := tw.parent(dir, false)
		if err != nil {
			return
		}
		err = parent.allowed(tw, name)
		if err == nil {
			err = unix.Unlinkat(parent.fd, name, unix.AT_REMOVEDIR)
		}
		parent.Close()
		if err != nil {
			return
		}
		dir = path.Dir(dir)
	}
}

// restore puts one path back. A file arrives whole, under a name of its own first,
// so that nothing sees half of it and a failure leaves what was there. The folders
// it needs are made, and a link in place of one stops it.
// trashedSince is where in the Trash the calls of these states sent files, by path,
// the latest first.
func trashedSince(chain []Record) map[string][]trash.Item {
	out := map[string][]trash.Item{}
	for i := len(chain) - 1; i >= 0; i-- {
		for _, t := range chain[i].Trashed {
			if it, err := t.Item.Item(); err == nil {
				out[t.Path] = append(out[t.Path], it)
			}
		}
	}
	return out
}

// fromTrash brings a file a turn moved to the Trash back to tmp in dir by taking
// it back out of the Trash, if the Trash still holds that very file with the bytes
// and permissions the store has for it. It says whether it did. Nothing is deleted
// from the Trash either way.
func (s *Store) fromTrash(dir *treeDir, tmp string, w write, data []byte, items []trash.Item) bool {
	if s.opts.Trash == nil || len(items) == 0 {
		return false
	}
	d, err := dir.file()
	if err != nil {
		return false
	}
	defer d.Close()
	same := func(f *os.File) bool {
		info, err := f.Stat()
		if err != nil || uint32(info.Mode().Perm()) != w.want.mode&modePerm {
			return false
		}
		got, err := io.ReadAll(io.LimitReader(f, int64(len(data))+1))
		return err == nil && bytes.Equal(got, data)
	}
	for _, it := range items {
		err := s.opts.Trash.TakeBack(it, d, tmp, same)
		if err == nil {
			return true
		}
		if errors.Is(err, trash.ErrChanged) || !errors.Is(err, trash.ErrCopyLeft) {
			// Whatever is at tmp now, if anything, isn't a copy this made: it stays,
			// and the store's file can't be written there.
			var st unix.Stat_t
			if unix.Fstatat(dir.fd, tmp, &st, unix.AT_SYMLINK_NOFOLLOW) == nil {
				return false
			}
			continue
		}
		// A copy across disks that couldn't take the Trash's file away after it
		// leaves a second copy here: that one goes, and the store's is written.
		unix.Unlinkat(dir.fd, tmp, 0)
	}
	return false
}

func (s *Store) restore(tw *treeWriter, w write, trashed []trash.Item, out *Outcome) error {
	var data []byte
	if !w.want.isDir() {
		var err error
		if data, err = s.get(w.want.oid, typeBlob); err != nil {
			return err
		}
	}
	dir, name, err := tw.parent(w.path, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.allowed(tw, name); err != nil {
		return fmt.Errorf("%s %w: %w", w.path, errRefused, err)
	}
	if w.want.isDir() {
		return dir.mkdir(name)
	}
	var unique [8]byte
	if _, err := rand.Read(unique[:]); err != nil {
		return err
	}
	tmp := ".omni-revert-" + hex.EncodeToString(unique[:])
	fromTrash := false
	if w.want.isLink() {
		if err := dir.symlink(string(data), tmp); err != nil {
			return err
		}
	} else if fromTrash = s.fromTrash(dir, tmp, w, data, trashed); !fromTrash {
		f, err := dir.create(tmp, 0o600)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		if err == nil {
			err = f.Chmod(os.FileMode(w.want.mode & modePerm))
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			unix.Unlinkat(dir.fd, tmp, 0)
			return err
		}
	}
	if err := dir.rename(tmp, name); err != nil {
		if fromTrash {
			// It left the Trash and can't be put in place: it stays where it is, and
			// the error says where, rather than anything deleting it.
			return fmt.Errorf("%w; the file taken out of the Trash is at %s", err, path.Join(path.Dir(w.path), tmp))
		}
		unix.Unlinkat(dir.fd, tmp, 0)
		return err
	}
	switch {
	case fromTrash:
		out.FromTrash = append(out.FromTrash, w.path)
	case len(trashed) > 0 && !w.want.isLink():
		out.TrashLeft = append(out.TrashLeft, w.path)
	}
	return nil
}
