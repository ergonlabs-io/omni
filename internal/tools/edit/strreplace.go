package edit

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// strReplaceOp builds the operation for one str_replace call. An empty old
// string creates a file and never overwrites one.
func strReplaceOp(in *rawInput) (op, *Failure) {
	if in.OldStr == "" {
		return op{path: in.Path, kind: opCreate, content: []byte(in.NewStr)}, nil
	}
	if in.noNewStr {
		return op{}, fail(CodeInvalidInput, in.Path, "new_str is missing. To delete old_str, give new_str as an empty string").
			hint("Send new_str, empty or not.")
	}
	if in.OldStr == in.NewStr {
		return op{}, fail(CodeNoChange, in.Path, "old_str and new_str are the same")
	}
	old, repl, all, path := in.OldStr, in.NewStr, in.ReplaceAll, in.Path
	quoted := old
	if all {
		quoted = "" // how many places there are is more than one quote shows
	}
	return op{path: in.Path, kind: opUpdate, quoted: quoted, compute: func(t *textFile) ([]splice, *Failure) {
		return replaceString(t, path, old, repl, all)
	}}, nil
}

// hit is one place old text was found.
type hit struct {
	off, end int
}

func replaceString(t *textFile, path, old, repl string, all bool) ([]splice, *Failure) {
	hits := findOld(t.data, old)
	if len(hits) == 0 {
		return nil, notFound(t, path, old)
	}
	if len(hits) > 1 && !all {
		lines := make([]int, 0, maxMatches)
		for _, h := range hits[:min(len(hits), maxMatches)] {
			lines = append(lines, t.lineAt(h.off)+1)
		}
		f := fail(CodeAmbiguous, path, "old_str matches %d places", len(hits))
		f.Lines = lines
		return nil, f.hint("Add surrounding lines to make it unique, or set replace_all.")
	}
	splices := make([]splice, len(hits))
	for i, h := range hits {
		splices[i] = splice{off: h.off, end: h.end, repl: []byte(withEnding(repl, endingOf(t, h)))}
	}
	return splices, nil
}

// findOld is every place a str_replace's old text is.
func findOld(data []byte, old string) []hit {
	hits := findExact(data, []byte(old))
	if len(hits) == 0 && strings.Contains(old, "\n") {
		hits = findAnyEnding(data, []byte(strings.ReplaceAll(old, "\r\n", "\n")))
	}
	return hits
}

func findExact(data, old []byte) []hit {
	var hits []hit
	for at := 0; ; {
		i := bytes.Index(data[at:], old)
		if i < 0 {
			return hits
		}
		hits = append(hits, hit{at + i, at + i + len(old)})
		at += i + len(old)
	}
}

// findAnyEnding finds LF-terminated text where the file may use CRLF.
func findAnyEnding(data, old []byte) []hit {
	var hits []hit
	for at := 0; at < len(data); {
		i := bytes.IndexByte(data[at:], old[0])
		if i < 0 {
			break
		}
		start := at + i
		if end, ok := matchAnyEnding(data[start:], old); ok {
			hits = append(hits, hit{start, start + end})
			at = start + end
			continue
		}
		at = start + 1
	}
	return hits
}

func matchAnyEnding(data, old []byte) (int, bool) {
	d := 0
	for _, c := range old {
		if c == '\n' && d+1 < len(data) && data[d] == '\r' && data[d+1] == '\n' {
			d += 2
			continue
		}
		if d >= len(data) || data[d] != c {
			return 0, false
		}
		d++
	}
	return d, true
}

// endingOf returns the terminator new text should use at a hit: the first one
// inside it, else the one ending its line.
func endingOf(t *textFile, h hit) string {
	if nl := bytes.IndexByte(t.data[h.off:h.end], '\n'); nl >= 0 {
		if nl > 0 && t.data[h.off+nl-1] == '\r' {
			return "\r\n"
		}
		return "\n"
	}
	return t.endingNear(t.lineAt(h.off) + 1)
}

func withEnding(s, ending string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if ending == "\r\n" {
		s = strings.ReplaceAll(s, "\n", "\r\n")
	}
	return s
}

// notFound explains a miss. It says where the text nearly matched but changes
// nothing there: applying a guess is how an edit lands in the wrong place.
func notFound(t *textFile, path, old string) *Failure {
	f := fail(CodeNoMatch, path, "old_str was not found")
	if strings.Contains(old, tools.RedactedText) {
		return f.hint(hiddenText)
	}
	pat := splitText(old)
	if m := t.seek(pat, 0, len(t.lines)); len(m.lines) > 0 {
		f.Lines = m.lines
		what := "whitespace"
		if m.pass == passNormalized {
			what = "quotes, dashes or spaces that look alike"
		}
		return f.hint("Line %d differs only in %s. It reads: %s", m.lines[0]+1, what, snippet(t.display(m.lines[0])))
	}
	if strings.ContainsRune(old, utf8.RuneError) && !utf8.Valid(t.data) {
		return f.hint("The file isn't valid UTF-8, so its other bytes can't be quoted. Match only the ASCII around them.")
	}
	if i, ok := nearestLine(t, pat); ok {
		f.Lines = []int{i + 1}
		return f.hint("The closest line is %d: %s", i+1, snippet(t.display(i)))
	}
	return f.hint("Read the file again and copy the text exactly.")
}

// nearestLine finds the line sharing the most prefix and suffix with the
// first non-blank line of pat, if any shares over half of it.
func nearestLine(t *textFile, pat []string) (int, bool) {
	var first string
	for _, p := range pat {
		if first = strings.TrimSpace(p); first != "" {
			break
		}
	}
	if first == "" {
		return 0, false
	}
	best, score := 0, 0
	for i, s := range t.view(passTrim) {
		n := min(len(first), len(s))
		pre, suf := 0, 0
		for pre < n && first[pre] == s[pre] {
			pre++
		}
		for suf < n-pre && first[len(first)-1-suf] == s[len(s)-1-suf] {
			suf++
		}
		if pre+suf > score {
			best, score = i, pre+suf
		}
	}
	return best, score*2 > len(first)
}

// snippet renders file text for an error, whatever its bytes.
func snippet(b []byte) string {
	const limit = 200
	s := strings.ToValidUTF8(string(b[:min(len(b), limit)]), "�")
	if len(b) > limit {
		s += "…"
	}
	return fmt.Sprintf("%q", s)
}
