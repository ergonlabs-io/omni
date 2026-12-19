package checkpoint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Bounds on a turn's diff, which goes on the log. Past them a file is counted and
// not shown. A person can get the whole thing from the working tree.
const (
	maxDiffFiles   = 2000
	maxPatchBytes  = 256 << 10
	maxDiffBytes   = 1 << 20
	maxLCSCells    = 1 << 20
	binarySniffLen = 8000
)

// TurnDiff is what a turn's tool calls changed, from before the first to after the
// last. What something else changed between them isn't the turn's, and isn't in it.
func (s *Store) TurnDiff(ctx context.Context, turn event.TurnID) ([]event.FileChange, error) {
	r, err := s.TurnReview(ctx, turn)
	return r.Changes, err
}

// TurnReview is a turn's diff with what the walks saw of the Office files at its two
// ends, which the store's copies don't keep. Known says both ends' states list them.
type TurnReview struct {
	Changes       []event.FileChange
	Before, After []DocOrigin
	Known         bool
	// BeforeMarked and AfterMarked are the other files with a download mark at the
	// two ends (Record.Marked), and MarkedKnown says both lists are whole.
	BeforeMarked, AfterMarked []string
	MarkedKnown               bool
}

// TurnReview is TurnDiff with the origins of the documents in it, read in one go so
// they are of the same two states.
func (s *Store) TurnReview(ctx context.Context, turn event.TurnID) (TurnReview, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return TurnReview{}, err
	}
	defer unlock()
	if err := s.load(); err != nil {
		return TurnReview{}, err
	}
	changes, first, last, err := s.turnDiff(ctx, turn)
	if err != nil || first < 0 {
		return TurnReview{Changes: changes, Known: true, MarkedKnown: true}, err
	}
	before, after := s.records[first-1], s.records[last]
	return TurnReview{
		Changes: changes, Before: before.Docs, After: after.Docs, Known: before.DocsKnown && after.DocsKnown,
		BeforeMarked: before.Marked, AfterMarked: after.Marked, MarkedKnown: before.MarkedKnown && after.MarkedKnown,
	}, nil
}

// turnDiff is TurnDiff under the store's lock, with the indexes of the turn's first
// and last call states. first is -1 for a turn that changed nothing.
func (s *Store) turnDiff(ctx context.Context, turn event.TurnID) ([]event.FileChange, int, int, error) {
	first, last, paths := -1, -1, map[string]bool{}
	for i, r := range s.records {
		if r.Kind != KindCall || r.Turn != turn {
			continue
		}
		if first < 0 {
			first = i
		}
		last = i
		if err := s.diffTrees(s.records[i-1].tree, r.tree, "", func(c change) { paths[c.path] = true }); err != nil {
			return nil, -1, -1, err
		}
	}
	if first < 0 {
		return nil, -1, -1, nil
	}
	before, err := s.flatten(s.records[first-1].tree)
	if err != nil {
		return nil, -1, -1, err
	}
	after, err := s.flatten(s.records[last].tree)
	if err != nil {
		return nil, -1, -1, err
	}
	var changes []event.FileChange
	budget := maxDiffBytes
	for _, rel := range sortedKeys(paths) {
		if len(changes) == maxDiffFiles {
			break
		}
		old, new := fileAt(before, rel), fileAt(after, rel)
		if old == new {
			continue
		}
		c, err := s.fileChange(ctx, rel, old, new, &budget)
		if err != nil {
			return nil, -1, -1, err
		}
		changes = append(changes, c)
	}
	return markCopies(pairMovedChanges(changes, before, after), before, after), first, last, nil
}

// pairMovedChanges folds a file the turn took away and an identical one it made
// elsewhere into one move at the new place, the pairing a put back uses (pairPlaced).
// Anything else stays a delete and an add. A picture pairs as a text file does: by
// its content, whatever it holds.
func pairMovedChanges(changes []event.FileChange, before, after map[string]entry) []event.FileChange {
	var gone, back []placed
	for _, c := range changes {
		switch c.Change {
		case event.ChangeDelete:
			if e := fileAt(before, c.Path); !e.isLink() {
				gone = append(gone, placed{c.Path, e})
			}
		case event.ChangeAdd:
			if e := fileAt(after, c.Path); !e.isLink() {
				back = append(back, placed{c.Path, e})
			}
		}
	}
	pairs := pairPlaced(gone, back)
	if len(pairs) == 0 {
		return changes
	}
	taken := map[string]bool{}
	for _, from := range pairs {
		taken[from] = true
	}
	out := changes[:0:0]
	for _, c := range changes {
		switch {
		case taken[c.Path] && c.Change == event.ChangeDelete:
			continue
		case pairs[c.Path] != "" && c.Change == event.ChangeAdd:
			out = append(out, event.FileChange{Path: c.Path, Change: event.ChangeMove, From: pairs[c.Path], OldHash: c.NewHash, NewHash: c.NewHash, Binary: c.Binary})
		default:
			out = append(out, c)
		}
	}
	return out
}

// markCopies says of a file the turn made that it is a copy, when a file the turn
// left alone holds the same bytes: a photo sort that copied the pictures, and left
// them where they were too, is then "copied 7", not "made 7", so the person can see
// they now have two of each. A put back takes a copy away as it does any file the
// turn made.
//
// Documents and PDFs stay adds: the document check reads a changed document's two
// ends by its path (docs.Service), and a copy's path had no "before".
func markCopies(changes []event.FileChange, before, after map[string]entry) []event.FileChange {
	sources := map[oid]string{}
	for _, rel := range slices.Sorted(maps.Keys(before)) {
		e := before[rel]
		if e.exists() && !e.isDir() && !e.isLink() && after[rel] == e {
			if _, ok := sources[e.oid]; !ok {
				sources[e.oid] = rel
			}
		}
	}
	if len(sources) == 0 {
		return changes
	}
	for i, c := range changes {
		if c.Change != event.ChangeAdd || docPath(c.Path) {
			continue
		}
		if e := fileAt(after, c.Path); e.exists() && !e.isLink() {
			from, ok := sources[e.oid]
			if !ok {
				continue
			}
			changes[i].Change, changes[i].From = event.ChangeCopy, from
			changes[i].Patch, changes[i].Added, changes[i].Removed = "", 0, 0
		}
	}
	return changes
}

// fileAt is what a tree holds at a path, if that's a file or a link.
func fileAt(tree map[string]entry, rel string) entry {
	if e := tree[rel]; !e.isDir() {
		return e
	}
	return entry{}
}

func (s *Store) fileChange(ctx context.Context, rel string, old, new entry, budget *int) (event.FileChange, error) {
	c := event.FileChange{Path: rel, Change: event.ChangeModify}
	var before, after []byte
	var err error
	switch {
	case !old.exists():
		c.Change = event.ChangeAdd
	case !new.exists():
		c.Change = event.ChangeDelete
	}
	if old.exists() {
		if before, err = s.get(old.oid, typeBlob); err != nil {
			return c, err
		}
		c.OldHash = contentHash(before)
	}
	if new.exists() {
		if after, err = s.get(new.oid, typeBlob); err != nil {
			return c, err
		}
		c.NewHash = contentHash(after)
	}
	if old.isLink() || new.isLink() {
		return c, nil
	}
	if s.opts.DocumentDiff != nil && officePath(rel) {
		limit := min(maxPatchBytes, *budget)
		patch, added, removed, omitted, diffErr := s.opts.DocumentDiff(ctx, rel, before, after, limit)
		c.Added, c.Removed, c.Omitted = added, removed, omitted
		if diffErr != nil {
			if ctx.Err() != nil {
				return c, ctx.Err()
			}
			// Worker errors never carry the document or engine's own output.
			patch = "Office diff unavailable; content changes were not compared.\n"
		}
		if len(patch) > limit {
			c.Omitted = max(c.Omitted, added+removed)
		}
		if len(patch) <= limit {
			c.Patch = patch
			*budget -= len(patch)
		}
		return c, nil
	}
	if isBinary(before) || isBinary(after) {
		// A picture that was added or taken away stays an add or a delete, so that one
		// that moved pairs as a move (pairMovedChanges). Only a change to one in place
		// is "binary".
		c.Binary = true
		if c.Change == event.ChangeModify {
			c.Change = event.ChangeBinary
		}
		return c, nil
	}
	patch, added, removed := linePatch(before, after)
	c.Added, c.Removed = added, removed
	if len(patch) <= min(maxPatchBytes, *budget) {
		c.Patch = patch
		*budget -= len(patch)
	}
	return c, nil
}

// contentHash is the hash a file goes by in a diff, which is of its bytes and not
// git's name for them.
func contentHash(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func isBinary(data []byte) bool {
	head := data[:min(len(data), binarySniffLen)]
	return bytes.IndexByte(head, 0) >= 0 || !utf8.Valid(data)
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// linePatch renders the difference as zero-context hunks, as edit does.
func linePatch(before, after []byte) (string, int, int) {
	a, b := splitLines(before), splitLines(after)
	var out strings.Builder
	added, removed := 0, 0
	for _, h := range lineHunks(a, b) {
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", h.aStart+1, h.aEnd-h.aStart, h.bStart+1, h.bEnd-h.bStart)
		for _, l := range a[h.aStart:h.aEnd] {
			out.WriteString("-" + strings.TrimSuffix(l, "\n") + "\n")
		}
		for _, l := range b[h.bStart:h.bEnd] {
			out.WriteString("+" + strings.TrimSuffix(l, "\n") + "\n")
		}
		removed += h.aEnd - h.aStart
		added += h.bEnd - h.bStart
	}
	return out.String(), added, removed
}

type hunk struct{ aStart, aEnd, bStart, bEnd int }

// lineHunks finds what differs. The lines both ends share are cut first, which leaves
// little for most edits, and what's left is a longest common subsequence, or one
// big replacement if that would cost too much.
func lineHunks(a, b []string) []hunk {
	lead := 0
	for lead < len(a) && lead < len(b) && a[lead] == b[lead] {
		lead++
	}
	trail := 0
	for trail < len(a)-lead && trail < len(b)-lead && a[len(a)-1-trail] == b[len(b)-1-trail] {
		trail++
	}
	midA, midB := a[lead:len(a)-trail], b[lead:len(b)-trail]
	if len(midA) == 0 && len(midB) == 0 {
		return nil
	}
	whole := []hunk{{lead, lead + len(midA), lead, lead + len(midB)}}
	if len(midA) == 0 || len(midB) == 0 || len(midA)*len(midB) > maxLCSCells {
		return whole
	}
	width := len(midB) + 1
	table := make([]int32, (len(midA)+1)*width)
	for i := len(midA) - 1; i >= 0; i-- {
		for j := len(midB) - 1; j >= 0; j-- {
			if midA[i] == midB[j] {
				table[i*width+j] = table[(i+1)*width+j+1] + 1
			} else {
				table[i*width+j] = max(table[(i+1)*width+j], table[i*width+j+1])
			}
		}
	}
	var hunks []hunk
	i, j := 0, 0
	for i < len(midA) || j < len(midB) {
		if i < len(midA) && j < len(midB) && midA[i] == midB[j] {
			i++
			j++
			continue
		}
		h := hunk{lead + i, lead + i, lead + j, lead + j}
		for (i < len(midA) || j < len(midB)) && !(i < len(midA) && j < len(midB) && midA[i] == midB[j]) {
			if j == len(midB) || (i < len(midA) && table[(i+1)*width+j] >= table[i*width+j+1]) {
				i++
			} else {
				j++
			}
		}
		h.aEnd, h.bEnd = lead+i, lead+j
		hunks = append(hunks, h)
	}
	return slices.Clip(hunks)
}

// docPath is a file omni doc reads as a document, whose origin a state records.
func docPath(path string) bool {
	return officePath(path) || strings.EqualFold(filepath.Ext(path), ".pdf")
}

func officePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".docx", ".docm", ".xlsx", ".xlsm", ".pptx", ".pptm":
		return true
	}
	return false
}
