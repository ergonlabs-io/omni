package edit

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// An anchor is LINE:HASH, such as 12:vqk. The hash is three letters of the
// line's content, ignoring whitespace. It's short enough to copy reliably, and
// it needs no more: it locates a line, while the file hash proves freshness.

const (
	// freshContext is how many lines either side of an anchor recovery shows.
	freshContext = 2
	// maxFreshLines caps the anchors returned with one result.
	maxFreshLines = 40
	// startOfFile is the anchor for inserting above line 1.
	startOfFile = "0"
)

var anchorForm = regexp.MustCompile(`^([1-9][0-9]*):([a-z]{3})$`)

// lineHash is the three-letter hash of a line.
func lineHash(b []byte) string {
	h := fnv.New32a()
	for _, c := range b {
		if c != ' ' && c != '\t' && c != '\r' {
			h.Write([]byte{c})
		}
	}
	v := h.Sum32()
	v ^= v >> 16
	return string([]byte{'a' + byte(v%26), 'a' + byte(v/26%26), 'a' + byte(v/676%26)})
}

func (t *textFile) anchor(i int) string {
	return strconv.Itoa(i+1) + ":" + lineHash(t.text(i))
}

// Label is how the read tool starts a line for a hash-anchored model, the same
// as RenderAnchors does.
func Label(n int, line []byte) string {
	return strconv.Itoa(n) + ":" + lineHash(line) + "|"
}

// RenderAnchors returns a file as the hash-anchored format shows it, one
// LINE:HASH|text per line. The read tool uses it for those model families.
func RenderAnchors(data []byte) string {
	t := newTextFile(data)
	var b strings.Builder
	for i := range t.lines {
		fmt.Fprintf(&b, "%s|%s\n", t.anchor(i), strings.ToValidUTF8(string(t.text(i)), "�"))
	}
	return b.String()
}

// anchorRef is a parsed anchor. line is 1-based, and 0 is the start of the file.
type anchorRef struct {
	raw  string
	line int
	hash string
}

// parseAnchor accepts what a model is likely to copy: the anchor alone or
// with the |text that followed it.
func parseAnchor(s string) (anchorRef, bool) {
	raw, _, _ := strings.Cut(strings.TrimSpace(s), "|")
	raw = strings.TrimSpace(raw)
	m := anchorForm.FindStringSubmatch(raw)
	if m == nil {
		return anchorRef{}, false
	}
	line, err := strconv.Atoi(m[1])
	if err != nil {
		return anchorRef{}, false
	}
	return anchorRef{raw: raw, line: line, hash: m[2]}, true
}

// anchorBlock reads a value of more than one line, which is a model pasting the
// LINE:HASH|text lines it means instead of naming them by anchor. It returns the
// lines' anchors when every line is one copied with its |text and they run on
// from each other, and otherwise why not. single reports a value of one line,
// which is parseAnchor's to read.
func anchorBlock(s string) (block []anchorRef, why string, single bool) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "\n") {
		return nil, "", true
	}
	lines := strings.Split(s, "\n")
	for k, l := range lines {
		l = strings.TrimSuffix(l, "\r")
		raw, _, piped := strings.Cut(l, "|")
		a, ok := parseAnchor(raw)
		if !ok || !piped {
			return nil, fmt.Sprintf("its line %d, %q, isn't a LINE:HASH|text line", k+1, clip(l)), false
		}
		if k > 0 && a.line != block[k-1].line+1 {
			return nil, fmt.Sprintf("its lines aren't contiguous: %s follows %s", a.raw, block[k-1].raw), false
		}
		block = append(block, a)
	}
	return block, "", false
}

var labelForm = regexp.MustCompile(`^[1-9][0-9]*:[a-z]{3}\|`)

// labelledText refuses text in which every line starts with a LINE:HASH| label,
// as read shows lines: a model copying the display into its replacement. Stripping
// the labels would change what the model wrote on a guess; refusing costs one retry,
// and a file that really holds such lines can still be written by bash.
func labelledText(path string, i int, lines []string) *Failure {
	if len(lines) == 0 {
		return nil
	}
	for _, l := range lines {
		if !labelForm.MatchString(l) {
			return nil
		}
	}
	_, bare, _ := strings.Cut(lines[0], "|")
	return fail(CodeInvalidInput, path, "edit %d: every line of text starts with a LINE:HASH| label, which read adds to show a line and which would be written into the file; nothing was applied. "+
		"Give text without the labels, such as %q", i, bare)
}

// clip shortens a line quoted back in a refusal.
func clip(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return s
}

// blockEnds names a value's first and last anchors, for a refusal to quote
// back as the form to use. It reads each end on its own, so it has something
// to show for a value anchorBlock refused.
func blockEnds(s string) (first, last string) {
	first, last = "12:vqk", "15:mzt"
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if a, ok := parseAnchor(lines[0]); ok {
		first = a.raw
	}
	if a, ok := parseAnchor(lines[len(lines)-1]); ok {
		last = a.raw
	}
	return first, last
}

func (a anchorRef) fits(t *textFile) bool {
	return a.line >= 1 && a.line <= len(t.lines) && lineHash(t.text(a.line-1)) == a.hash
}

// hashEdit is one change in a hash-anchored call. Exactly one of Start, After
// and Before says where.
type hashEdit struct {
	Start  string `json:"start,omitempty"`
	End    string `json:"end,omitempty"`
	After  string `json:"after,omitempty"`
	Before string `json:"before,omitempty"`
	Text   string `json:"text"`
}

// anchoredEdit is a hashEdit with its anchors parsed. Lines [i, j) are
// replaced once start and end have been validated.
type anchoredEdit struct {
	start, end anchorRef
	insert     bool // before start's line, or after it if below is set
	below      bool
	lines      []string
	// block holds every anchor of a start given as LINE:HASH|text lines, all of
	// which must match the file for start and end to be read from its ends.
	block []anchorRef
	index int
}

func hashOp(in *rawInput) (op, *Failure) {
	if in.Create != nil {
		if len(in.Edits) > 0 {
			return op{}, fail(CodeInvalidInput, in.Path, "give either create or edits, not both")
		}
		return op{path: in.Path, kind: opCreate, content: []byte(*in.Create)}, nil
	}
	if len(in.Edits) == 0 {
		return op{}, fail(CodeInvalidInput, in.Path, "edits is empty")
	}
	edits := make([]anchoredEdit, len(in.Edits))
	var refs []anchorRef
	for i, e := range in.Edits {
		a, f := parseHashEdit(in.Path, i, e, slices.Contains(in.noTextAt, i))
		if f != nil {
			return op{}, f
		}
		edits[i] = a
		refs = append(refs, a.start)
		if a.end.line != a.start.line {
			refs = append(refs, a.end)
		}
	}
	path := in.Path
	return op{path: path, kind: opUpdate, anchors: refs, compute: func(t *textFile) ([]splice, *Failure) {
		return applyAnchored(t, path, edits, refs)
	}}, nil
}

func parseHashEdit(path string, i int, e hashEdit, noText bool) (anchoredEdit, *Failure) {
	bad := func(format string, args ...any) (anchoredEdit, *Failure) {
		return anchoredEdit{}, fail(CodeInvalidInput, path, "edit %d: "+format, append([]any{i}, args...)...)
	}
	set := 0
	for _, s := range []string{e.Start, e.After, e.Before} {
		if s != "" {
			set++
		}
	}
	if set != 1 {
		return bad("give exactly one of start, after and before")
	}
	out := anchoredEdit{lines: splitText(e.Text), index: i}
	where, field := e.Start, "start"
	switch {
	case e.After != "":
		where, field, out.insert, out.below = e.After, "after", true, true
	case e.Before != "":
		where, field, out.insert = e.Before, "before", true
	}
	if f := labelledText(path, i, out.lines); f != nil {
		return anchoredEdit{}, f
	}
	if out.insert && len(out.lines) == 0 {
		return bad("an insertion needs text")
	}
	if out.insert && e.End != "" {
		return bad("end only goes with start")
	}
	if out.below && strings.TrimSpace(where) == startOfFile {
		out.start = anchorRef{raw: startOfFile}
		out.end = out.start
		return out, nil
	}
	block, why, single := anchorBlock(where)
	if !single {
		first, last := blockEnds(where)
		n := strings.Count(strings.TrimSpace(where), "\n") + 1
		switch {
		case out.insert:
			// Inserting after or before a block could mean either end of it.
			at := first
			if out.below {
				at = last
			}
			return bad("%s has %d lines, but it takes one anchor, such as %s %q", field, n, field, at)
		case why != "":
			return bad("start has %d lines and %s. start and end each take one anchor, such as start %q, end %q", n, why, first, last)
		}
		out.start, out.end, out.block = block[0], block[len(block)-1], block
		if len(out.lines) == 0 {
			// Deleting what was pasted is a reading, but the one model seen doing
			// this had left the text out by mistake, and the cost is the lines.
			return bad("start has %d lines and there is no text. To delete those lines, give start %q, end %q and empty text; "+
				"to replace them, give the new lines in text", len(block), out.start.raw, out.end.raw)
		}
		if e.End != "" {
			end, _, endSingle := anchorBlock(e.End)
			b, ok := parseAnchor(e.End)
			agree := endSingle && ok && b == out.end || !endSingle && slices.Equal(end, block)
			if !agree {
				return bad("start holds lines %d to %d, which end %q doesn't agree with. start and end each take one anchor, such as start %q, end %q",
					out.start.line, out.end.line, clip(e.End), out.start.raw, out.end.raw)
			}
		}
		return out, nil
	}
	a, ok := parseAnchor(where)
	if !ok {
		return bad("%q is not an anchor like 12:vqk", where)
	}
	if noText && !out.insert {
		// Without this a slip deletes lines, and the schema says text is required.
		return bad("text is missing. To delete lines, give text as an empty string; to replace them, give the new lines in text")
	}
	out.start, out.end = a, a
	if e.End != "" {
		if _, _, endSingle := anchorBlock(e.End); !endSingle {
			// The last line of a pasted end is a guess at what was meant, not a reading of it.
			_, last := blockEnds(e.End)
			return bad("end has %d lines, but it takes one anchor, the last line to replace, such as start %q, end %q",
				strings.Count(strings.TrimSpace(e.End), "\n")+1, a.raw, last)
		}
		b, ok := parseAnchor(e.End)
		if !ok {
			return bad("%q is not an anchor like 12:vqk", e.End)
		}
		if b.line < a.line {
			return bad("end %s is before start %s", b.raw, a.raw)
		}
		out.end = b
	}
	return out, nil
}

func applyAnchored(t *textFile, path string, edits []anchoredEdit, refs []anchorRef) ([]splice, *Failure) {
	// A pasted block is read as a range only if all of it is the file as it is:
	// otherwise what it meant is a guess, so it is refused as input, not as stale.
	for _, e := range edits {
		for _, a := range e.block {
			if !a.fits(t) {
				f := fail(CodeInvalidInput, path, "edit %d: start holds lines %d to %d, but %s doesn't match line %d; nothing was applied. "+
					"start and end each take one anchor, such as start %q, end %q", e.index, e.start.line, e.end.line, a.raw, a.line, e.start.raw, e.end.raw)
				return nil, recoverAnchors(f, t, []anchorRef{e.start, e.end})
			}
		}
	}
	for _, a := range refs {
		if a.line != 0 && !a.fits(t) {
			f := fail(CodeAnchorStale, path, "anchor %s doesn't match line %d; nothing was applied", a.raw, a.line)
			return nil, recoverAnchors(f, t, refs)
		}
	}
	out := make([]splice, 0, len(edits))
	for _, e := range edits {
		switch {
		case !e.insert:
			out = append(out, t.replaceLines(e.start.line-1, e.end.line, e.lines))
		case e.below:
			out = append(out, t.replaceLines(e.start.line, e.start.line, e.lines))
		default:
			out = append(out, t.replaceLines(e.start.line-1, e.start.line-1, e.lines))
		}
	}
	return out, nil
}

// recoverAnchors fills in what the model needs to redo the edit without
// reading the file again: where any moved line went, and current anchors
// around each place it pointed at.
func recoverAnchors(f *Failure, t *textFile, refs []anchorRef) *Failure {
	lines := map[int]bool{}
	show := func(center int) {
		for i := center - freshContext; i <= center+freshContext; i++ {
			if i >= 0 && i < len(t.lines) {
				lines[i] = true
			}
		}
	}
	for _, a := range refs {
		if a.line == 0 {
			show(0)
			continue
		}
		show(a.line - 1)
		if a.fits(t) {
			continue
		}
		if i, ok := movedTo(t, a); ok {
			if f.Moved == nil {
				f.Moved = map[string]string{}
			}
			f.Moved[a.raw] = t.anchor(i)
			show(i)
		}
	}
	f.Fresh = renderLines(t, lines)
	return f.hint("Nothing was applied. Redo the edit with these anchors; there's no need to read the file again.")
}

// movedTo finds where an anchor's line is now: the nearest line with its
// hash. A tie is no answer, since either could be the one meant.
func movedTo(t *textFile, a anchorRef) (int, bool) {
	best, gap, tied := -1, 0, false
	for i := range t.lines {
		if lineHash(t.text(i)) != a.hash {
			continue
		}
		d := max(i+1-a.line, a.line-i-1)
		switch {
		case best < 0 || d < gap:
			best, gap, tied = i, d, false
		case d == gap:
			tied = true
		}
	}
	return best, best >= 0 && !tied
}

// renderLines renders the chosen lines, in order, up to the cap.
func renderLines(t *textFile, chosen map[int]bool) string {
	var b strings.Builder
	shown, last := 0, -1
	for i := range t.lines {
		if !chosen[i] {
			continue
		}
		if shown == maxFreshLines {
			b.WriteString("…\n")
			break
		}
		if last >= 0 && i != last+1 {
			b.WriteString("…\n")
		}
		fmt.Fprintf(&b, "%s|%s\n", t.anchor(i), strings.ToValidUTF8(string(t.display(i)), "�"))
		shown++
		last = i
	}
	return b.String()
}

// changedAnchors renders the lines an applied edit produced, with a line
// either side, so the next edit needn't start with a read.
func changedAnchors(data []byte, sorted []splice, hide func(string) string) string {
	t := newTextFile(data)
	t.hide = hide
	chosen := map[int]bool{}
	delta := 0
	for _, s := range sorted {
		start := s.off + delta
		end := start + len(s.repl)
		first, last := t.lineAt(start), t.lineAt(max(start, end-1))
		for i := first - 1; i <= last+1; i++ {
			if i >= 0 && i < len(t.lines) {
				chosen[i] = true
			}
		}
		delta += len(s.repl) - (s.end - s.off)
	}
	return renderLines(t, chosen)
}
