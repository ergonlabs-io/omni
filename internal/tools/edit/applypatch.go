package edit

import (
	"regexp"
	"strings"

	"github.com/ergonlabs-io/omni/internal/tools"
)

const (
	beginPatch = "*** Begin Patch"
	endPatch   = "*** End Patch"
	addFile    = "*** Add File:"
	deleteFile = "*** Delete File:"
	updateFile = "*** Update File:"
	moveTo     = "*** Move to:"
	endOfFile  = "*** End of File"
)

const validHeaders = "'*** Add File: <path>', '*** Delete File: <path>', '*** Update File: <path>'"

// numericHunk is a unified diff header, which this format doesn't use and
// which would otherwise be searched for as literal context.
var numericHunk = regexp.MustCompile(`^@@ -\d+(,\d+)? \+\d+(,\d+)? @@`)

// heredocOpen is the shell wrapper models sometimes leave around a patch.
var heredocOpen = regexp.MustCompile(`^(?:apply_patch\s+)?<<-?\s*['"]?(\w+)['"]?$`)

// hunkLine is one body line of a hunk. kind is ' ', '-' or '+'.
type hunkLine struct {
	kind byte
	text string
}

// hunk is one change within a file. Its anchors are @@ lines, each narrowing
// where the next is looked for.
type hunk struct {
	anchors []string
	lines   []hunkLine
	eof     bool
	line    int // in the patch
}

// patchOp is one file's part of a patch.
type patchOp struct {
	kind   opKind
	path   string
	moveTo string
	added  []string
	hunks  []*hunk
}

// cleanPatch removes what surrounds a patch: whitespace, a code fence, a
// heredoc wrapper.
func cleanPatch(text string) string {
	s := strings.TrimSpace(text)
	if rest, ok := strings.CutPrefix(s, "```"); ok {
		if _, body, found := strings.Cut(rest, "\n"); found {
			s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), "```"))
		}
	}
	first, rest, found := strings.Cut(s, "\n")
	if !found {
		return s
	}
	if m := heredocOpen.FindStringSubmatch(strings.TrimSpace(first)); m != nil {
		rest = strings.TrimSpace(rest)
		if body, ok := strings.CutSuffix(rest, m[1]); ok {
			return strings.TrimSpace(body)
		}
		return rest
	}
	return s
}

// parsePatch parses patch text. Boundaries are lenient, because models vary
// there and nothing is at stake. Bodies are strict: a line that can't be
// understood is an error rather than a guess at what it meant.
func parsePatch(text string) ([]patchOp, *Failure) {
	lines := strings.Split(cleanPatch(text), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	if strings.TrimSpace(lines[0]) != beginPatch {
		f := fail(CodeInvalidPatch, "", "patch must start with %q", beginPatch)
		f.Line = 1
		return nil, f
	}
	if strings.TrimSpace(lines[len(lines)-1]) != endPatch || len(lines) == 1 {
		f := fail(CodeTruncatedPatch, "", "patch has no %q line, so it was cut off; nothing was applied", endPatch)
		f.Retryable = true
		return nil, f.hint("Send the whole patch again.")
	}
	body := lines[1 : len(lines)-1]

	p := patchParser{lines: body}
	var ops []patchOp
	for p.at < len(body) {
		if strings.TrimSpace(body[p.at]) == "" {
			p.at++
			continue
		}
		o, f := p.op()
		if f != nil {
			return nil, f
		}
		ops = append(ops, o)
	}
	if len(ops) == 0 {
		return nil, fail(CodeInvalidPatch, "", "patch contains no files")
	}
	return ops, nil
}

type patchParser struct {
	lines []string
	at    int
}

// lineNo is the current line's number in the patch, Begin Patch being 1.
func (p *patchParser) lineNo() int { return p.at + 2 }

func (p *patchParser) errorf(code Code, format string, args ...any) *Failure {
	f := fail(code, "", format, args...)
	f.Line = p.lineNo()
	return f
}

func (p *patchParser) op() (patchOp, *Failure) {
	head := strings.TrimSpace(p.lines[p.at])
	if path, ok := cutHeader(head, addFile); ok {
		return p.add(path)
	}
	if path, ok := cutHeader(head, deleteFile); ok {
		if path == "" {
			return patchOp{}, p.errorf(CodeInvalidPatch, "%s has no path", deleteFile)
		}
		p.at++
		return patchOp{kind: opDelete, path: path}, nil
	}
	if path, ok := cutHeader(head, updateFile); ok {
		return p.update(path)
	}
	return patchOp{}, p.errorf(CodeInvalidPatch, "%q is not a valid file header; valid headers are %s", head, validHeaders)
}

func cutHeader(line, header string) (string, bool) {
	rest, ok := strings.CutPrefix(line, header)
	return strings.TrimSpace(rest), ok
}

func (p *patchParser) add(path string) (patchOp, *Failure) {
	if path == "" {
		return patchOp{}, p.errorf(CodeInvalidPatch, "%s has no path", addFile)
	}
	p.at++
	o := patchOp{kind: opCreate, path: path}
	for p.at < len(p.lines) {
		l := p.lines[p.at]
		if strings.HasPrefix(l, "***") {
			break
		}
		text, ok := strings.CutPrefix(l, "+")
		if !ok {
			if strings.TrimSpace(l) == "" && p.onlyBlankOrHeaderFollows() {
				p.at++
				continue
			}
			return patchOp{}, p.errorf(CodeInvalidPatch, "every line of an added file must start with '+'; got %q", l)
		}
		o.added = append(o.added, text)
		p.at++
	}
	return o, nil
}

// onlyBlankOrHeaderFollows reports whether a blank line separates two file
// sections, rather than sitting inside a body.
func (p *patchParser) onlyBlankOrHeaderFollows() bool {
	for _, l := range p.lines[p.at:] {
		if strings.TrimSpace(l) != "" {
			return strings.HasPrefix(l, "***")
		}
	}
	return true
}

func (p *patchParser) update(path string) (patchOp, *Failure) {
	if path == "" {
		return patchOp{}, p.errorf(CodeInvalidPatch, "%s has no path", updateFile)
	}
	p.at++
	o := patchOp{kind: opUpdate, path: path}
	if p.at < len(p.lines) {
		if dest, ok := cutHeader(strings.TrimSpace(p.lines[p.at]), moveTo); ok {
			if dest == "" {
				return patchOp{}, p.errorf(CodeInvalidPatch, "%s has no path", moveTo)
			}
			o.moveTo = dest
			p.at++
		}
	}
	if p.at+1 < len(p.lines) && strings.HasPrefix(p.lines[p.at], "--- ") && strings.HasPrefix(p.lines[p.at+1], "+++ ") {
		return patchOp{}, p.diffHeader()
	}

	var cur *hunk
	open := func() *hunk {
		if cur == nil {
			cur = &hunk{line: p.lineNo()}
			o.hunks = append(o.hunks, cur)
		}
		return cur
	}
	for p.at < len(p.lines) {
		l := p.lines[p.at]
		switch {
		case strings.HasPrefix(l, "***"):
			if strings.TrimSpace(l) == endOfFile {
				if cur == nil {
					open()
				}
				cur.eof = true
				cur = nil
				p.at++
				continue
			}
			if !isFileHeader(l) {
				return patchOp{}, p.errorf(CodeInvalidPatch, "%q is not valid inside an update; valid headers are %s", l, validHeaders)
			}
			if len(o.hunks) == 0 && o.moveTo == "" {
				return patchOp{}, p.errorf(CodeInvalidPatch, "update of %s has no changes", path)
			}
			return o, nil
		case numericHunk.MatchString(l):
			return patchOp{}, p.diffHeader()
		case l == "@@" || strings.HasPrefix(l, "@@ "):
			if cur == nil || len(cur.lines) > 0 {
				cur = nil
				open()
			}
			if a := strings.TrimSpace(strings.TrimPrefix(l, "@@")); a != "" {
				cur.anchors = append(cur.anchors, strings.TrimSuffix(a, " @@"))
			}
		case l == "":
			if p.onlyBlankOrHeaderFollows() && cur != nil && len(cur.lines) > 0 {
				// A gap before the next file, not part of this hunk.
				p.at++
				continue
			}
			open().lines = append(open().lines, hunkLine{' ', ""})
		case l[0] == ' ' || l[0] == '-' || l[0] == '+':
			open().lines = append(open().lines, hunkLine{l[0], l[1:]})
		default:
			return patchOp{}, p.errorf(CodeInvalidPatch, "%q is not a hunk line; start it with ' ', '-' or '+', or use @@ or a file header", l)
		}
		p.at++
	}
	if len(o.hunks) == 0 && o.moveTo == "" {
		return patchOp{}, p.errorf(CodeInvalidPatch, "update of %s has no changes", path)
	}
	return o, nil
}

func isFileHeader(l string) bool {
	return strings.HasPrefix(l, addFile) || strings.HasPrefix(l, deleteFile) || strings.HasPrefix(l, updateFile)
}

func (p *patchParser) diffHeader() *Failure {
	f := p.errorf(CodeDiffHeader, "unified diff headers aren't used here")
	return f.hint("Remove the line numbers. Use a bare @@, or @@ followed by a line of the file, then context lines starting with a space.")
}

// patchOpFor turns a parsed op into the engine's form.
func patchOpFor(o patchOp) op {
	switch o.kind {
	case opCreate:
		return op{path: o.path, kind: opCreate, content: []byte(joinLines(o.added, "\n", true))}
	case opDelete:
		return op{path: o.path, kind: opDelete}
	}
	res := op{path: o.path, moveTo: o.moveTo, kind: opUpdate}
	if len(o.hunks) > 0 {
		path, hunks := o.path, o.hunks
		res.compute = func(t *textFile) ([]splice, *Failure) { return applyHunks(t, path, hunks) }
	}
	return res
}

// applyHunks places every hunk against the file as read. Hunks may come in
// any order: each is looked for from the last one forward, then from the top.
func applyHunks(t *textFile, path string, hunks []*hunk) ([]splice, *Failure) {
	var out []splice
	cursor := 0
	for _, h := range hunks {
		at, end, f := placeHunk(t, path, h, cursor)
		if f != nil {
			return nil, f
		}
		cursor = end
		out = append(out, hunkSplices(t, h, at)...)
	}
	return out, nil
}

// oldLines returns the lines a hunk expects to find.
func (h *hunk) oldLines() []string {
	var old []string
	for _, l := range h.lines {
		if l.kind != '+' {
			old = append(old, l.text)
		}
	}
	return old
}

// placeHunk returns the line the hunk starts at and the line just past it.
func placeHunk(t *textFile, path string, h *hunk, cursor int) (int, int, *Failure) {
	from := cursor
	anchored := false
	anchorAt := 0
	for i, a := range h.anchors {
		m := t.seek([]string{a}, from, len(t.lines))
		if len(m.lines) == 0 && i == 0 {
			m = t.seek([]string{a}, 0, from)
		}
		if len(m.lines) == 0 {
			return 0, 0, noContext(path, h, a)
		}
		// Only the first anchor must be unique: the next is the nearest one
		// after it, which is what chaining a class and a method means.
		if i == 0 && len(m.lines) > 1 {
			f := fail(CodeAmbiguous, path, "@@ %s matches %d lines", a, len(m.lines))
			f.Lines, f.Line = oneBased(m.lines), h.line
			return 0, 0, f.hint("Add an outer @@ line, or use a line that appears once.")
		}
		anchorAt = m.lines[0]
		from = anchorAt + 1
		anchored = true
	}

	old := h.oldLines()
	if len(old) == 0 {
		switch {
		case h.eof:
			return len(t.lines), len(t.lines), nil
		case anchored:
			return from, from, nil
		case len(t.lines) == 0:
			return 0, 0, nil
		}
		f := fail(CodeNoPlacement, path, "this hunk only adds lines and doesn't say where")
		f.Line = h.line
		return 0, 0, f.hint("Add @@ with the line to insert after, include context lines, or end with %q to append.", endOfFile)
	}

	if h.eof {
		if at := len(t.lines) - len(old); at >= from {
			if m := t.seek(old, at, at+1); len(m.lines) == 1 {
				return at, len(t.lines), nil
			}
		}
	}

	m := t.seek(old, from, len(t.lines))
	if len(m.lines) == 0 && anchored {
		// A model often repeats the @@ line as the first context line.
		m = t.seek(old, anchorAt, anchorAt+1)
	}
	if len(m.lines) == 0 && !anchored && from > 0 {
		m = t.seek(old, 0, from)
	}
	if len(m.lines) == 0 && len(old) > 1 {
		// A trailing blank context line can stand for the end of the file.
		if lines, ok := dropTrailingBlank(h.lines); ok {
			h.lines = lines
			return placeHunk(t, path, h, cursor)
		}
	}
	if len(m.lines) == 0 {
		f := fail(CodeNoMatch, path, "could not find these lines:\n%s", capLines(old))
		f.Line = h.line
		if strings.Contains(capLines(old), tools.RedactedText) {
			return 0, 0, f.hint(hiddenText)
		}
		return 0, 0, f.hint("Read the file again and copy the context exactly.")
	}
	// After an anchor the nearest match is the one meant. Without one there
	// is nothing to choose between several, and picking the first is how an
	// edit lands on the wrong repeated block.
	if len(m.lines) > 1 && !anchored {
		f := fail(CodeAmbiguous, path, "these lines match %d places", len(m.lines))
		f.Lines, f.Line = oneBased(m.lines), h.line
		return 0, 0, f.hint("Add context, or an @@ line naming the enclosing function or class.")
	}
	return m.lines[0], m.lines[0] + len(old), nil
}

func dropTrailingBlank(lines []hunkLine) ([]hunkLine, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i].kind == '+' {
			continue
		}
		if lines[i].kind != ' ' || lines[i].text != "" {
			return nil, false
		}
		return append(append([]hunkLine{}, lines[:i]...), lines[i+1:]...), true
	}
	return nil, false
}

func noContext(path string, h *hunk, anchor string) *Failure {
	f := fail(CodeNoMatch, path, "could not find the @@ line: %s", anchor)
	f.Line = h.line
	return f.hint("Use a line copied from the file.")
}

func oneBased(lines []int) []int {
	out := make([]int, len(lines))
	for i, l := range lines {
		out[i] = l + 1
	}
	return out
}

func capLines(lines []string) string {
	const limit = 12
	if len(lines) > limit {
		return strings.Join(lines[:limit], "\n") + "\n…"
	}
	return strings.Join(lines, "\n")
}

// hunkSplices turns a placed hunk into splices that cover only its changed
// lines. Context lines stay out of them, so a line that matched loosely keeps
// its original bytes.
func hunkSplices(t *textFile, h *hunk, at int) []splice {
	var out []splice
	pos := at
	for i := 0; i < len(h.lines); {
		if h.lines[i].kind == ' ' {
			pos++
			i++
			continue
		}
		start := pos
		var repl []string
		for i < len(h.lines) && h.lines[i].kind != ' ' {
			if h.lines[i].kind == '-' {
				pos++
			} else {
				repl = append(repl, h.lines[i].text)
			}
			i++
		}
		out = append(out, t.replaceLines(start, pos, repl))
	}
	return out
}
