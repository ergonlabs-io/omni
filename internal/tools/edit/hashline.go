package edit

import (
	"fmt"
	"hash/fnv"
	"regexp"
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
		a, f := parseHashEdit(in.Path, i, e)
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

func parseHashEdit(path string, i int, e hashEdit) (anchoredEdit, *Failure) {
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
	out := anchoredEdit{lines: splitText(e.Text)}
	where := e.Start
	switch {
	case e.After != "":
		where, out.insert, out.below = e.After, true, true
	case e.Before != "":
		where, out.insert = e.Before, true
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
	a, ok := parseAnchor(where)
	if !ok {
		return bad("%q is not an anchor like 12:vqk", where)
	}
	out.start, out.end = a, a
	if e.End != "" {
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
