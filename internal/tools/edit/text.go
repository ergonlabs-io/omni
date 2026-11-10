package edit

import (
	"bytes"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// line is one line of a file, as offsets into its bytes. Text runs from start
// to end and the terminator from end to next, so the two together cover the
// file and nothing about a line's ending is lost.
type line struct {
	start, end, next int
}

// textFile is a file's bytes with its lines indexed. Everything an edit
// changes is expressed as splices over these bytes, so whatever an edit
// doesn't touch survives exactly: mixed endings, a missing final newline,
// bytes that aren't UTF-8.
type textFile struct {
	data  []byte
	lines []line
	views [passes][]string
	// hide, if set, is what a line goes through to be shown to anyone, a line at a time
	// and in order. shown holds what came of that, once something needs a line.
	hide  func(string) string
	shown []string
}

// display is a line as it can be shown. Showing is rare, so nothing is worked out
// until it happens, and then from the top, as a private key spans lines.
func (t *textFile) display(i int) []byte {
	if t.hide == nil {
		return t.text(i)
	}
	if t.shown == nil {
		t.shown = make([]string, len(t.lines))
		for j := range t.lines {
			t.shown[j] = t.hide(string(t.text(j)))
		}
	}
	return []byte(t.shown[i])
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

func newTextFile(data []byte) *textFile {
	t := &textFile{data: data}
	at := 0
	if bytes.HasPrefix(data, utf8BOM) {
		at = len(utf8BOM)
	}
	for at < len(data) {
		nl := bytes.IndexByte(data[at:], '\n')
		if nl < 0 {
			t.lines = append(t.lines, line{at, len(data), len(data)})
			break
		}
		end := at + nl
		next := end + 1
		if end > at && data[end-1] == '\r' {
			end--
		}
		t.lines = append(t.lines, line{at, end, next})
		at = next
	}
	return t
}

// text returns line i without its terminator.
func (t *textFile) text(i int) []byte {
	return t.data[t.lines[i].start:t.lines[i].end]
}

// ending returns line i's terminator, empty on an unterminated last line.
func (t *textFile) ending(i int) []byte {
	return t.data[t.lines[i].end:t.lines[i].next]
}

// endingNear picks the terminator for text inserted at line i: the line
// before it, else the line after it, else "\n". Using a neighbour rather than
// one per-file ending keeps an insertion consistent in a mixed file.
func (t *textFile) endingNear(i int) string {
	for _, j := range []int{i - 1, i} {
		if j >= 0 && j < len(t.lines) {
			if e := t.ending(j); len(e) > 0 {
				return string(e)
			}
		}
	}
	for j := len(t.lines) - 1; j >= 0; j-- {
		if e := t.ending(j); len(e) > 0 {
			return string(e)
		}
	}
	return "\n"
}

// lineAt returns the index of the line containing offset, or len(lines) past
// the last one.
func (t *textFile) lineAt(offset int) int {
	return sort.Search(len(t.lines), func(i int) bool { return t.lines[i].next > offset })
}

// replaceLines builds the splice that swaps lines [i, j) for repl. An
// unterminated last line stays unterminated, whichever way the edit reaches
// the end of the file.
func (t *textFile) replaceLines(i, j int, repl []string) splice {
	ending := t.endingNear(i)
	if i < j && len(t.ending(i)) > 0 {
		ending = string(t.ending(i)) // a replaced line keeps the ending it had
	}
	if len(t.lines) == 0 {
		return splice{off: len(t.data), end: len(t.data), repl: []byte(joinLines(repl, ending, true))}
	}

	open := len(t.ending(len(t.lines)-1)) == 0 // no final newline
	if !open || j < len(t.lines) {
		start, end := t.lineStart(i), t.lineStart(j)
		return splice{off: start, end: end, repl: []byte(joinLines(repl, ending, true))}
	}

	if i == j { // appending to an unterminated last line
		return splice{off: len(t.data), end: len(t.data), repl: []byte(ending + joinLines(repl, ending, false))}
	}
	if len(repl) == 0 && i > 0 { // the previous line becomes the unterminated one
		return splice{off: t.lines[i-1].end, end: len(t.data)}
	}
	return splice{off: t.lines[i].start, end: len(t.data), repl: []byte(joinLines(repl, ending, false))}
}

// joinTail lets an edit to the line before an unterminated last line go with a
// deletion of that last line. The deletion also takes the line before's ending,
// since that line becomes the unterminated one, so the two splices touch the same
// bytes though not the same lines. They become one splice that does both.
func (t *textFile) joinTail(s []splice) []splice {
	n := len(t.lines)
	if n < 2 || len(t.ending(n-1)) > 0 {
		return s
	}
	prev, ending := t.lines[n-2], t.ending(n-2)
	if len(ending) == 0 {
		return s
	}
	del := slices.IndexFunc(s, func(x splice) bool {
		return x.off == prev.end && x.end == len(t.data) && len(x.repl) == 0
	})
	if del < 0 {
		return s
	}
	for k, x := range s {
		if k != del && x.off < prev.end && x.end == prev.next && bytes.HasSuffix(x.repl, ending) {
			merged := splice{off: x.off, end: len(t.data), repl: x.repl[:len(x.repl)-len(ending)]}
			out := slices.Clone(s)
			out[k] = merged
			return slices.Delete(out, del, del+1)
		}
	}
	return s
}

// lineStart returns where line i begins, or the end of the file past the last
// line.
func (t *textFile) lineStart(i int) int {
	if i < len(t.lines) {
		return t.lines[i].start
	}
	return len(t.data)
}

func joinLines(lines []string, ending string, terminated bool) string {
	if len(lines) == 0 {
		return ""
	}
	s := strings.Join(lines, ending)
	if terminated {
		s += ending
	}
	return s
}

// splitText turns text from the model into lines. One trailing newline ends
// the last line rather than starting another.
func splitText(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")
	parts := strings.Split(s, "\n")
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

// Matching passes, strictest first. A later pass runs only if every earlier
// one found nothing.
const (
	passExact = iota
	passTrimEnd
	passTrim
	passNormalized
	passes
)

// view returns every line as the given pass sees it, computed once.
func (t *textFile) view(pass int) []string {
	if t.views[pass] == nil && len(t.lines) > 0 {
		v := make([]string, len(t.lines))
		for i := range t.lines {
			v[i] = foldLine(string(t.text(i)), pass)
		}
		t.views[pass] = v
	}
	return t.views[pass]
}

func foldLine(s string, pass int) string {
	switch pass {
	case passTrimEnd:
		return strings.TrimRightFunc(s, unicode.IsSpace)
	case passTrim:
		return strings.TrimSpace(s)
	case passNormalized:
		return normalize(strings.TrimSpace(s))
	}
	return s
}

// normalize maps the punctuation models and word processors swap for ASCII.
// Text that isn't valid UTF-8 is left alone: decoding it would turn different
// bytes into the same replacement character and let them match.
func normalize(s string) string {
	if !utf8.ValidString(s) {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch r {
		case '‐', '‑', '‒', '–', '—', '―', '−':
			return '-'
		case '‘', '’', '‚', '‛':
			return '\''
		case '“', '”', '„', '‟':
			return '"'
		case ' ', ' ', ' ', ' ', ' ', ' ', ' ',
			' ', ' ', ' ', ' ', ' ', '　':
			return ' '
		}
		return r
	}, s)
}

// match is where a run of lines was found.
type match struct {
	lines []int // starting line of each location, in file order
	pass  int
}

// maxMatches bounds how many locations a search collects. Two already make a
// match ambiguous; the rest only make the error more useful.
const maxMatches = 6

// seek finds pat as a run of lines starting in [from, to), trying each pass
// in turn and stopping at the first that matches anywhere.
func (t *textFile) seek(pat []string, from, to int) match {
	if len(pat) == 0 {
		return match{}
	}
	to = min(to, len(t.lines)-len(pat)+1)
	for pass := range passes {
		view := t.view(pass)
		folded := make([]string, len(pat))
		for i, p := range pat {
			folded[i] = foldLine(p, pass)
		}
		var found []int
	scan:
		for i := max(from, 0); i < to; i++ {
			for k := range folded {
				if view[i+k] != folded[k] {
					continue scan
				}
			}
			found = append(found, i)
			if len(found) == maxMatches {
				break
			}
		}
		if len(found) > 0 {
			return match{lines: found, pass: pass}
		}
	}
	return match{}
}

// looksBinary reports content the line model can't safely edit: inserting
// UTF-8 into UTF-16 or into a binary format corrupts it, even at a clean
// offset.
func looksBinary(data []byte) bool {
	if bytes.HasPrefix(data, []byte{0xFF, 0xFE}) || bytes.HasPrefix(data, []byte{0xFE, 0xFF}) {
		return true
	}
	return bytes.IndexByte(data[:min(len(data), 64*1024)], 0) >= 0
}

// isASCII reports whether s is plain ASCII, which is the same bytes in every
// encoding omni can edit.
func isASCII(s []byte) bool {
	for _, c := range s {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// splice replaces data[off:end] with repl.
type splice struct {
	off, end int
	repl     []byte
}

// sortSplices orders splices by position, keeping insertions at one offset in
// the order given and ahead of a replacement starting there. It reports
// whether they overlap.
func sortSplices(s []splice) bool {
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].off != s[j].off {
			return s[i].off < s[j].off
		}
		return s[i].end < s[j].end
	})
	for i := 1; i < len(s); i++ {
		if s[i].off < s[i-1].end {
			return true
		}
	}
	return false
}

// applySplices returns data with sorted, non-overlapping splices applied.
func applySplices(data []byte, s []splice) []byte {
	size := len(data)
	for _, sp := range s {
		size += len(sp.repl) - (sp.end - sp.off)
	}
	out := make([]byte, 0, size)
	at := 0
	for _, sp := range s {
		out = append(out, data[at:sp.off]...)
		out = append(out, sp.repl...)
		at = sp.end
	}
	return append(out, data[at:]...)
}
