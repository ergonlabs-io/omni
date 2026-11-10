package edit

import (
	"encoding/json"
	"fmt"
	"strings"
	"syscall"
	"testing"
)

func mkfifo(path string) error { return syscall.Mkfifo(path, 0o644) }

func updatePatch(path string, body ...string) string {
	return "*** Begin Patch\n*** Update File: " + path + "\n" + strings.Join(body, "\n") + "\n*** End Patch"
}

// --- str_replace -----------------------------------------------------------

func TestStrReplace(t *testing.T) {
	cases := []struct {
		name, before, old, repl, after string
		all                            bool
	}{
		{name: "simple", before: "a b c\n", old: "b", repl: "B", after: "a B c\n"},
		{name: "multiline", before: "a\nb\nc\n", old: "a\nb\n", repl: "x\n", after: "x\nc\n"},
		{name: "deletion", before: "a\nb\n", old: "b\n", repl: "", after: "a\n"},
		{name: "replace all", before: "x y x\n", old: "x", repl: "z", after: "z y z\n", all: true},
		{name: "lf old on crlf file", before: "a\r\nb\r\nc\r\n", old: "a\nb", repl: "x\ny\nz", after: "x\r\ny\r\nz\r\nc\r\n"},
		{name: "crlf old on lf file", before: "a\nb\nc\n", old: "a\r\nb", repl: "x\r\ny", after: "x\ny\nc\n"},
		{name: "single line new lines take the line's ending", before: "a\r\nb\r\n", old: "b", repl: "x\ny", after: "a\r\nx\r\ny\r\n"},
		{name: "no final newline kept", before: "a\nb", old: "b", repl: "c", after: "a\nc"},
		{name: "mixed endings outside the edit", before: "a\r\nb\nc\r\n", old: "b", repl: "B", after: "a\r\nB\nc\r\n"},
		{name: "adjacent matches", before: "aaaa", old: "aa", repl: "b", after: "bb", all: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", c.before)
			wantApplied(t, b.run(map[string]any{"path": "f", "old_str": c.old, "new_str": c.repl, "replace_all": c.all}))
			b.wantContent("f", c.after)
		})
	}
}

func TestStrReplaceRefusesAmbiguity(t *testing.T) {
	b := newBench(t)
	b.file("f", "x\ny\nx\n")
	f := wantCode(t, b.replace("f", "x", "z"), CodeAmbiguous)
	if fmt.Sprint(f.Lines) != "[1 3]" {
		t.Fatalf("lines %v", f.Lines)
	}
	b.wantContent("f", "x\ny\nx\n")
}

func TestStrReplaceMissExplainsItself(t *testing.T) {
	cases := []struct {
		name, content, old, want string
	}{
		{"indentation", "    return x\n", "\treturn x\n", "whitespace"},
		{"smart quotes", "say \u201chi\u201d\n", "say \"hi\"\n", "look alike"},
		{"typo", "func compute(total int) int {\n", "func compute(totl int) int {", "closest line is 1"},
		{"unrelated", "abc\n", "zzzzzz", "copy the text"},
		{"replacement char", "caf\xe9 au lait\n", "caf\uFFFD au lait", "valid UTF-8"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", c.content)
			f := wantCode(t, b.replace("f", c.old, "new"), CodeNoMatch)
			if !strings.Contains(f.Hint, c.want) {
				t.Fatalf("hint %q, want %q", f.Hint, c.want)
			}
			b.wantContent("f", c.content) // a hint never becomes an edit
		})
	}
}

func TestStrReplaceCreates(t *testing.T) {
	b := newBench(t)
	wantApplied(t, b.replace("sub/new", "", "exact bytes"))
	b.wantContent("sub/new", "exact bytes")
	wantAlready(t, b.replace("sub/new", "", "exact bytes"))
}

// Grok's empty old_string overwrites the file.
func TestStrReplaceEmptyOldNeverOverwrites(t *testing.T) {
	b := newBench(t)
	b.file("f", "precious\n")
	wantCode(t, b.replace("f", "", "gone"), CodeFileExists)
	b.wantContent("f", "precious\n")
}

// --- non-UTF-8 -------------------------------------------------------------

func TestHashlineEditsBesideNonUTF8Bytes(t *testing.T) {
	const before = "caf\xe9\xff line\nkeep\xfe\xfdme\nlast\x80\n"
	b := newBench(t)
	b.file("f", before)
	wantApplied(t, b.anchored("f", hashEdit{Start: anchorsOf(before)[1], Text: "changed"}))
	b.wantContent("f", "caf\xe9\xff line\nchanged\nlast\x80\n")
}

func TestLatin1FileKeepsItsBytesAroundAnEdit(t *testing.T) {
	const before = "caf\xe9\nbeta\nna\xefve\n"
	b := newBench(t)
	b.file("f", before)
	wantApplied(t, b.replace("f", "beta", "gamma"))
	b.wantContent("f", "caf\xe9\ngamma\nna\xefve\n")
	wantApplied(t, b.patch(updatePatch("f", " gamma", "+delta")))
	b.wantContent("f", "caf\xe9\ngamma\ndelta\nna\xefve\n")
}

// Different invalid bytes must not look alike to the fuzzy pass.
func TestNormalizingDoesNotConfuseInvalidBytes(t *testing.T) {
	if normalize("a\xe9") == normalize("a\xea") {
		t.Fatal("two different bytes normalized to one")
	}
	b := newBench(t)
	b.file("f", "\xe9\n")
	wantCode(t, b.patch(updatePatch("f", "-\uFFFD", "+x")), CodeNoMatch)
	b.wantContent("f", "\xe9\n")
}

func TestNonASCIITextIsNotAddedToNonUTF8File(t *testing.T) {
	b := newBench(t)
	b.file("f", "caf\xe9\nb\n")
	wantCode(t, b.replace("f", "b", "\u00e9"), CodeEncoding)
	b.wantContent("f", "caf\xe9\nb\n")
}

func TestBinaryAndUTF16AreRefused(t *testing.T) {
	for name, content := range map[string]string{
		"nul":      "abc\x00def\nb\n",
		"utf16 le": "\xff\xfea\x00\n\x00",
		"utf16 be": "\xfe\xff\x00a\x00\n",
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", content)
			wantCode(t, b.patch(updatePatch("f", "@@", "+x")), CodeBinary)
			b.wantContent("f", content)
		})
	}
}

func TestMovingABinaryFileIsFine(t *testing.T) {
	b := newBench(t)
	b.file("src", "\x00\x01\xff")
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: src\n*** Move to: dest\n*** End Patch"))
	b.wantContent("dest", "\x00\x01\xff")
}

func TestUTF8BOMStaysFirst(t *testing.T) {
	b := newBench(t)
	b.file("f", "\xef\xbb\xbfa\nb\n")
	wantApplied(t, b.patch(updatePatch("f", "-a", "+A")))
	b.wantContent("f", "\xef\xbb\xbfA\nb\n")
	wantApplied(t, b.anchored("f", hashEdit{After: "0", Text: "top"}))
	b.wantContent("f", "\xef\xbb\xbftop\nA\nb\n")
}

// --- apply_patch: placement ------------------------------------------------

// Codex puts a pure addition at the end of the file whatever the patch says.
func TestPureAdditionLandsWhereThePatchSays(t *testing.T) {
	const before = "package p\n\nfunc a() {\n}\n\nfunc b() {\n}\n"
	cases := []struct {
		name string
		body []string
		want string
	}{
		{"after anchor", []string{"@@ func a() {", "+\t// inside a"},
			"package p\n\nfunc a() {\n\t// inside a\n}\n\nfunc b() {\n}\n"},
		{"after chained anchors", []string{"@@ package p", "@@ func b() {", "+\t// inside b"},
			"package p\n\nfunc a() {\n}\n\nfunc b() {\n\t// inside b\n}\n"},
		{"after context", []string{" func a() {", "+\t// x"},
			"package p\n\nfunc a() {\n\t// x\n}\n\nfunc b() {\n}\n"},
		{"before context", []string{"+// doc", " func b() {"},
			"package p\n\nfunc a() {\n}\n\n// doc\nfunc b() {\n}\n"},
		{"end of file marker", []string{"@@", "+// tail", "*** End of File"},
			before + "// tail\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", before)
			wantApplied(t, b.patch(updatePatch("f", c.body...)))
			b.wantContent("f", c.want)
		})
	}
}

func TestPureAdditionWithNoPlaceIsRefused(t *testing.T) {
	for name, body := range map[string][]string{
		"bare @@":   {"@@", "+x"},
		"no @@ all": {"+x"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", "a\nb\n")
			wantCode(t, b.patch(updatePatch("f", body...)), CodeNoPlacement)
			b.wantContent("f", "a\nb\n")
		})
	}
}

func TestPureAdditionToEmptyFile(t *testing.T) {
	b := newBench(t)
	b.file("f", "")
	wantApplied(t, b.patch(updatePatch("f", "@@", "+a", "+b")))
	b.wantContent("f", "a\nb\n")
}

func TestRepeatedBlockIsAmbiguousNotFirstMatch(t *testing.T) {
	const before = "func a() {\n\treturn nil\n}\n\nfunc b() {\n\treturn nil\n}\n"
	b := newBench(t)
	b.file("f", before)
	f := wantCode(t, b.patch(updatePatch("f", "-\treturn nil", "+\treturn err")), CodeAmbiguous)
	if fmt.Sprint(f.Lines) != "[2 6]" {
		t.Fatalf("lines %v", f.Lines)
	}
	b.wantContent("f", before)

	wantApplied(t, b.patch(updatePatch("f", "@@ func b() {", "-\treturn nil", "+\treturn err")))
	b.wantContent("f", "func a() {\n\treturn nil\n}\n\nfunc b() {\n\treturn err\n}\n")
}

func TestAmbiguousAnchorIsRefused(t *testing.T) {
	const before = "class A:\n  def f():\n    x\nclass B:\n  def f():\n    x\n"
	b := newBench(t)
	b.file("f", before)
	wantCode(t, b.patch(updatePatch("f", "@@   def f():", "-    x", "+    y")), CodeAmbiguous)
	wantApplied(t, b.patch(updatePatch("f", "@@ class B:", "@@   def f():", "-    x", "+    y")))
	b.wantContent("f", "class A:\n  def f():\n    x\nclass B:\n  def f():\n    y\n")
}

func TestContextRepeatingTheAnchorLine(t *testing.T) {
	b := newBench(t)
	b.file("f", "x\nfunc a() {\n\told\n}\n")
	wantApplied(t, b.patch(updatePatch("f", "@@ func a() {", " func a() {", "-\told", "+\tnew")))
	b.wantContent("f", "x\nfunc a() {\n\tnew\n}\n")
}

func TestHunksMayComeOutOfOrder(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\nb\nc\nd\n")
	wantApplied(t, b.patch(updatePatch("f", "@@", "-d", "+D", "@@", "-a", "+A")))
	b.wantContent("f", "A\nb\nc\nD\n")
}

func TestOverlappingHunksAreRefused(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\nb\nc\n")
	wantCode(t, b.patch(updatePatch("f", "@@", "-a", "-b", "+x", "@@", "-b", "+y")), CodeOverlap)
	b.wantContent("f", "a\nb\nc\n")
}

func TestEndOfFileMarkerPicksTheLastMatch(t *testing.T) {
	b := newBench(t)
	b.file("f", "x\ny\nx\n")
	wantApplied(t, b.patch(updatePatch("f", "-x", "+z", "*** End of File")))
	b.wantContent("f", "x\ny\nz\n")
}

func TestTrailingBlankContextStandsForEndOfFile(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\nb\n")
	wantApplied(t, b.patch(updatePatch("f", " a", "-b", "+B", " ")))
	b.wantContent("f", "a\nB\n")
}

func TestBlankLineInBodyIsEmptyContext(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n\nb\n")
	wantApplied(t, b.patch(updatePatch("f", " a", "", "-b", "+B")))
	b.wantContent("f", "a\n\nB\n")
}

// --- apply_patch: fuzzy matching -------------------------------------------

func TestLooseMatchesKeepTheOriginalBytes(t *testing.T) {
	cases := []struct {
		name, before, ctx, after string
	}{
		{"trailing whitespace", "keep   \nold\n", "keep", "keep   \nnew\n"},
		{"indentation", "\t\tkeep\nold\n", "keep", "\t\tkeep\nnew\n"},
		{"smart quotes", "print(\u201chi\u201d)\nold\n", `print("hi")`, "print(\u201chi\u201d)\nnew\n"},
		{"em dash", "a \u2014 b\nold\n", "a - b", "a \u2014 b\nnew\n"},
		{"nbsp", "a\u00a0b\nold\n", "a b", "a\u00a0b\nnew\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", c.before)
			wantApplied(t, b.patch(updatePatch("f", " "+c.ctx, "-old", "+new")))
			b.wantContent("f", c.after)
		})
	}
}

func TestStricterPassWinsOverLooserMatch(t *testing.T) {
	b := newBench(t)
	b.file("f", "  x\nx\n")
	wantApplied(t, b.patch(updatePatch("f", "-x", "+y")))
	b.wantContent("f", "  x\ny\n")
}

func TestLooseMatchesAreAmbiguousToo(t *testing.T) {
	b := newBench(t)
	b.file("f", "  x\n    x\n")
	wantCode(t, b.patch(updatePatch("f", "-x", "+y")), CodeAmbiguous)
}

// --- apply_patch: line endings ---------------------------------------------

func TestLineEndings(t *testing.T) {
	cases := []struct {
		name, before string
		body         []string
		after        string
	}{
		{"crlf kept, insertion matches", "a\r\nb\r\n", []string{" a", "+x", " b"}, "a\r\nx\r\nb\r\n"},
		{"crlf replace", "a\r\nb\r\n", []string{"-a", "+A"}, "A\r\nb\r\n"},
		{"mixed endings stay per line", "a\r\nb\nc\r\n", []string{" a", "-b", "+B", " c"}, "a\r\nB\nc\r\n"},
		{"unrelated mixed lines untouched", "a\r\nb\nc\nd\r\n", []string{" c", "+x"}, "a\r\nb\nc\nx\nd\r\n"},
		{"no final newline: replace last", "a\nb", []string{" a", "-b", "+B"}, "a\nB"},
		{"no final newline: append", "a\nb", []string{" b", "+c"}, "a\nb\nc"},
		{"no final newline: append at marker", "a\nb", []string{"@@", "+c", "*** End of File"}, "a\nb\nc"},
		{"no final newline: delete last", "a\nb", []string{" a", "-b"}, "a"},
		{"no final newline: edit earlier", "a\nb", []string{"-a", "+A"}, "A\nb"},
		{"no final newline: crlf", "a\r\nb", []string{" b", "+c"}, "a\r\nb\r\nc"},
		{"final newline kept", "a\nb\n", []string{" b", "+c"}, "a\nb\nc\n"},
		{"delete only line", "a\n", []string{"-a"}, ""},
		{"delete only line, unterminated", "a", []string{"-a"}, ""},
		{"lone CR isn't a line ending", "a\rb\nc\n", []string{"-c", "+C"}, "a\rb\nC\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", c.before)
			wantApplied(t, b.patch(updatePatch("f", c.body...)))
			b.wantContent("f", c.after)
		})
	}
}

func TestCRLFPatchTextIsAccepted(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\nb\n")
	wantApplied(t, b.patch("*** Begin Patch\r\n*** Update File: f\r\n a\r\n-b\r\n+B\r\n*** End Patch\r\n"))
	b.wantContent("f", "a\nB\n")
}

// --- apply_patch: parsing --------------------------------------------------

func TestNumericHunkHeaderIsASpecificError(t *testing.T) {
	for _, h := range []string{"@@ -1,3 +1,4 @@", "@@ -1 +1 @@", "@@ -10,2 +10,3 @@ func main() {"} {
		b := newBench(t)
		b.file("f", "a\n")
		f := wantCode(t, b.patch(updatePatch("f", h, "-a", "+b")), CodeDiffHeader)
		if f.Line != 3 || !strings.Contains(f.Hint, "line numbers") {
			t.Fatalf("%+v", f)
		}
	}
}

func TestUnifiedDiffFileHeadersAreASpecificError(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	wantCode(t, b.patch(updatePatch("f", "--- a/f", "+++ b/f", "-a", "+b")), CodeDiffHeader)
}

func TestTruncatedPatchIsRetryableAndAppliesNothing(t *testing.T) {
	for name, text := range map[string]string{
		"no end":     "*** Begin Patch\n*** Update File: f\n-a\n+b",
		"only begin": "*** Begin Patch",
		"mid header": "*** Begin Patch\n*** Update File: f\n-a\n+b\n*** Add File: g\n+x",
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", "a\n")
			f := wantCode(t, b.patch(text), CodeTruncatedPatch)
			if !f.Retryable {
				t.Fatal("not marked retryable")
			}
			b.wantContent("f", "a\n")
			b.absent("g")
		})
	}
}

func TestParserBoundariesAreLenient(t *testing.T) {
	const inner = "*** Begin Patch\n*** Update File: f\n-a\n+b\n*** End Patch"
	for name, text := range map[string]string{
		"whitespace":    "\n\n  " + inner + "  \n\n",
		"heredoc":       "<<EOF\n" + inner + "\nEOF",
		"quoted":        "<<'EOF'\n" + inner + "\nEOF\n",
		"double quoted": "<<\"PATCH\"\n" + inner + "\nPATCH",
		"command":       "apply_patch <<'EOF'\n" + inner + "\nEOF",
		"fence":         "```\n" + inner + "\n```",
		"lang fence":    "```diff\n" + inner + "\n```",
		"indented end":  strings.TrimSuffix(inner, "*** End Patch") + "  *** End Patch",
		"blank gaps":    "*** Begin Patch\n\n*** Update File: f\n-a\n+b\n\n*** End Patch",
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", "a\n")
			wantApplied(t, b.patch(text))
			b.wantContent("f", "b\n")
		})
	}
}

func TestParserBodiesAreStrict(t *testing.T) {
	cases := []struct {
		name, text string
		code       Code
		line       int
	}{
		{"no begin", "*** Update File: f\n-a\n*** End Patch", CodeInvalidPatch, 1},
		{"unknown header", "*** Begin Patch\n*** Rename File: f\n*** End Patch", CodeInvalidPatch, 2},
		{"loose text", "*** Begin Patch\nhello\n*** End Patch", CodeInvalidPatch, 2},
		{"empty", "*** Begin Patch\n*** End Patch", CodeInvalidPatch, 0},
		{"unprefixed line", "*** Begin Patch\n*** Update File: f\nfoo\n*** End Patch", CodeInvalidPatch, 3},
		{"tab prefix", "*** Begin Patch\n*** Update File: f\n\tfoo\n*** End Patch", CodeInvalidPatch, 3},
		{"update with nothing", "*** Begin Patch\n*** Update File: f\n*** End Patch", CodeInvalidPatch, 0},
		{"add without plus", "*** Begin Patch\n*** Add File: f\nfoo\n*** End Patch", CodeInvalidPatch, 3},
		{"no path", "*** Begin Patch\n*** Update File:\n-a\n*** End Patch", CodeInvalidPatch, 2},
		{"unknown marker in hunk", "*** Begin Patch\n*** Update File: f\n-a\n*** Nope\n*** End Patch", CodeInvalidPatch, 4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, f := parsePatch(c.text)
			if f == nil || f.Code != c.code {
				t.Fatalf("got %+v, want %s", f, c.code)
			}
			if c.line != 0 && f.Line != c.line {
				t.Fatalf("line %d, want %d", f.Line, c.line)
			}
		})
	}
}

// A patch editing a file that documents this very format.
func TestMarkersInsideBodiesAreContent(t *testing.T) {
	b := newBench(t)
	b.file("doc", "*** End Patch\nold\n")
	wantApplied(t, b.patch(updatePatch("doc", " *** End Patch", "-old", "+*** Begin Patch")))
	b.wantContent("doc", "*** End Patch\n*** Begin Patch\n")
}

func TestAddFileBodies(t *testing.T) {
	b := newBench(t)
	wantApplied(t, b.patch("*** Begin Patch\n*** Add File: a\n+one\n+\n+*** End Patch\n\n*** Add File: b\n*** End Patch"))
	b.wantContent("a", "one\n\n*** End Patch\n")
	b.wantContent("b", "")
}

func TestUpdateOfMissingFile(t *testing.T) {
	b := newBench(t)
	wantCode(t, b.patch(updatePatch("nope", "-a", "+b")), CodeNotFound)
	wantCode(t, b.patch("*** Begin Patch\n*** Delete File: nope\n*** End Patch"), CodeNotFound)
}

func TestMoveToSamePathIsAnUpdate(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: f\n*** Move to: ./f\n-a\n+b\n*** End Patch"))
	b.wantContent("f", "b\n")
}

func TestWorkdirScopesPaths(t *testing.T) {
	b := newBench(t)
	b.file("sub/f", "a\n")
	wantApplied(t, b.run(rawInput{Patch: updatePatch("f", "-a", "+b"), Workdir: "sub"}))
	b.wantContent("sub/f", "b\n")
}

func TestPatchGrammarMentionsEveryMarker(t *testing.T) {
	for _, m := range []string{beginPatch, endPatch, addFile, deleteFile, updateFile, moveTo, endOfFile} {
		if !strings.Contains(PatchGrammar, m) {
			t.Errorf("grammar lacks %q", m)
		}
	}
}

// --- hash anchors ----------------------------------------------------------

func anchorsOf(content string) []string {
	t := newTextFile([]byte(content))
	out := make([]string, len(t.lines))
	for i := range t.lines {
		out[i] = t.anchor(i)
	}
	return out
}

func TestHashlineEdits(t *testing.T) {
	const before = "one\ntwo\nthree\nfour\n"
	a := anchorsOf(before)
	cases := []struct {
		name  string
		edits []hashEdit
		after string
	}{
		{"replace line", []hashEdit{{Start: a[1], Text: "TWO"}}, "one\nTWO\nthree\nfour\n"},
		{"replace range", []hashEdit{{Start: a[1], End: a[2], Text: "x\ny\nz"}}, "one\nx\ny\nz\nfour\n"},
		{"delete", []hashEdit{{Start: a[1], End: a[2]}}, "one\nfour\n"},
		{"insert after", []hashEdit{{After: a[0], Text: "x"}}, "one\nx\ntwo\nthree\nfour\n"},
		{"insert before", []hashEdit{{Before: a[0], Text: "x"}}, "x\none\ntwo\nthree\nfour\n"},
		{"top of file", []hashEdit{{After: "0", Text: "x"}}, "x\none\ntwo\nthree\nfour\n"},
		{"end of file", []hashEdit{{After: a[3], Text: "x"}}, "one\ntwo\nthree\nfour\nx\n"},
		{"trailing newline in text", []hashEdit{{Start: a[1], Text: "TWO\n"}}, "one\nTWO\nthree\nfour\n"},
		{"anchor copied with text", []hashEdit{{Start: a[1] + "|two", Text: "TWO"}}, "one\nTWO\nthree\nfour\n"},
		{"batch against the snapshot, any order", []hashEdit{
			{Start: a[3], Text: "FOUR"}, {After: a[0], Text: "x\ny"}, {Start: a[1], Text: "TWO"},
		}, "one\nx\ny\nTWO\nthree\nFOUR\n"},
		{"insert before a replaced line", []hashEdit{{Start: a[2], Text: "T"}, {After: a[1], Text: "x"}}, "one\ntwo\nx\nT\nfour\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", before)
			wantApplied(t, b.anchored("f", c.edits...))
			b.wantContent("f", c.after)
		})
	}
}

func TestHashlineKeepsLineEndings(t *testing.T) {
	const before = "a\r\nb\nc"
	a := anchorsOf(before)
	b := newBench(t)
	b.file("f", before)
	wantApplied(t, b.anchored("f", hashEdit{After: a[2], Text: "d"}, hashEdit{Start: a[0], Text: "A"}))
	b.wantContent("f", "A\r\nb\nc\nd")
}

func TestHashlineOverlapIsRefused(t *testing.T) {
	const before = "a\nb\nc\n"
	x := anchorsOf(before)
	b := newBench(t)
	b.file("f", before)
	wantCode(t, b.anchored("f", hashEdit{Start: x[0], End: x[1], Text: "p"}, hashEdit{Start: x[1], Text: "q"}), CodeOverlap)
	b.wantContent("f", before)
}

func TestHashlineInputIsValidated(t *testing.T) {
	a := anchorsOf("a\nb\n")
	for name, e := range map[string]hashEdit{
		"no place":        {Text: "x"},
		"two places":      {Start: a[0], After: a[1], Text: "x"},
		"bad anchor":      {Start: "one", Text: "x"},
		"numeric only":    {Start: "1", Text: "x"},
		"zero line":       {Start: "0:abc", Text: "x"},
		"uppercase hash":  {Start: "1:ABC", Text: "x"},
		"end before":      {Start: a[1], End: a[0], Text: "x"},
		"end on insert":   {After: a[0], End: a[1], Text: "x"},
		"empty insertion": {After: a[0]},
		"start at zero":   {Start: "0", Text: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", "a\nb\n")
			wantCode(t, b.anchored("f", e), CodeInvalidInput)
		})
	}
	b := newBench(t)
	empty := ""
	wantCode(t, b.run(rawInput{Path: "f", Create: &empty, Edits: []hashEdit{{After: "0", Text: "x"}}}), CodeInvalidInput)
}

func TestHashlineCreate(t *testing.T) {
	b := newBench(t)
	content := "hello\n"
	wantApplied(t, b.run(rawInput{Path: "sub/f", Create: &content}))
	b.wantContent("sub/f", content)
	other := "other\n"
	wantCode(t, b.run(rawInput{Path: "sub/f", Create: &other}), CodeFileExists)
}

// The file changed, so the file hash refuses the edit. The refusal carries
// what the model needs, and the corrected call goes through with no read.
func TestFreshAnchorRecoveryAfterTheFileMoved(t *testing.T) {
	const before = "func a() {\n\tone()\n}\n"
	const later = "// new header\n// second line\nfunc a() {\n\tone()\n}\n"
	a := anchorsOf(before)

	b := newBench(t)
	b.file("f", before)
	b.write("f", later)

	f := wantCode(t, b.anchored("f", hashEdit{Start: a[1], Text: "\ttwo()"}), CodeStale)
	b.wantContent("f", later)
	fresh := anchorsOf(later)
	if got := f.Moved[a[1]]; got != fresh[3] {
		t.Fatalf("moved %v, want %s -> %s", f.Moved, a[1], fresh[3])
	}
	if !strings.Contains(f.Fresh, fresh[3]+"|\tone()\n") {
		t.Fatalf("fresh anchors:\n%s", f.Fresh)
	}
	if !strings.Contains(f.Hint, "no need to read") {
		t.Fatalf("hint %q", f.Hint)
	}

	wantApplied(t, b.anchored("f", hashEdit{Start: f.Moved[a[1]], Text: "\ttwo()"}))
	b.wantContent("f", "// new header\n// second line\nfunc a() {\n\ttwo()\n}\n")
}

// Recovery never lets the old call through: the stale anchors are refused
// again, line by line, even though the ledger has moved on.
func TestStaleAnchorsStayRefusedAfterRecovery(t *testing.T) {
	const before = "a\nb\n"
	a := anchorsOf(before)
	b := newBench(t)
	b.file("f", before)
	b.write("f", "x\na\nb\n")
	wantCode(t, b.anchored("f", hashEdit{Start: a[1], Text: "B"}), CodeStale)
	f := wantCode(t, b.anchored("f", hashEdit{Start: a[1], Text: "B"}), CodeAnchorStale)
	if f.Fresh == "" {
		t.Fatal("no fresh anchors")
	}
	b.wantContent("f", "x\na\nb\n")
}

func TestWrongAnchorOnAFreshFileGetsRecovery(t *testing.T) {
	const before = "a\nb\nc\n"
	b := newBench(t)
	b.file("f", before)
	good := anchorsOf(before)[2]
	bad := "1:" + lineHash([]byte("c")) // the right line's hash at the wrong number
	f := wantCode(t, b.anchored("f", hashEdit{Start: good, Text: "C"}, hashEdit{Start: bad, Text: "x"}), CodeAnchorStale)
	if f.Moved[bad] != good {
		t.Fatalf("moved %v", f.Moved)
	}
	b.wantContent("f", before) // all or nothing
}

func TestAnchorPastTheEndIsStale(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	wantCode(t, b.anchored("f", hashEdit{Start: "9:abc", Text: "x"}), CodeAnchorStale)
}

func TestRecoveryWorksForAnUnreadFile(t *testing.T) {
	const content = "a\nb\n"
	b := newBench(t)
	b.write("f", content)
	a := anchorsOf(content)
	f := wantCode(t, b.anchored("f", hashEdit{Start: a[1], Text: "B"}), CodeNotRead)
	if f.Fresh == "" {
		t.Fatal("no fresh anchors")
	}
	wantApplied(t, b.anchored("f", hashEdit{Start: a[1], Text: "B"}))
}

// Repeated lines share a hash. When two are equally near, recovery says
// nothing rather than pick one.
func TestMovedAnchorDoesNotGuessBetweenTwins(t *testing.T) {
	const later = "}\nx\n}\n"
	ref := anchorRef{raw: "2:" + lineHash([]byte("}")), line: 2, hash: lineHash([]byte("}"))}
	if i, ok := movedTo(newTextFile([]byte(later)), ref); ok {
		t.Fatalf("picked line %d", i)
	}
}

func TestRecoveryOutputIsCapped(t *testing.T) {
	var src strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&src, "line %d\n", i)
	}
	tf := newTextFile([]byte(src.String()))
	var refs []anchorRef
	for i := 1; i < 2000; i += 20 {
		refs = append(refs, anchorRef{raw: fmt.Sprint(i), line: i, hash: "zzz"})
	}
	f := recoverAnchors(&Failure{}, tf, refs)
	if n := strings.Count(f.Fresh, "|"); n > maxFreshLines {
		t.Fatalf("%d anchors", n)
	}
}

func TestAppliedResultCarriesCurrentAnchors(t *testing.T) {
	const before = "a\nb\nc\n"
	x := anchorsOf(before)
	b := newBench(t)
	b.file("f", before)
	o := b.anchored("f", hashEdit{After: x[0], Text: "n"})
	wantApplied(t, o)
	y := anchorsOf(b.content("f"))
	for _, want := range []string{y[1] + "|n\n", y[2] + "|b\n"} {
		if !strings.Contains(o.Anchors, want) {
			t.Fatalf("anchors %q lack %q", o.Anchors, want)
		}
	}
	wantApplied(t, b.anchored("f", hashEdit{Start: y[2], Text: "B"}))
	b.wantContent("f", "a\nn\nB\nc\n")
}

func TestLineHashIgnoresIndentationOnly(t *testing.T) {
	if lineHash([]byte("\t x y\r")) != lineHash([]byte("xy")) {
		t.Fatal("whitespace changed the hash")
	}
	if lineHash([]byte("xy")) == lineHash([]byte("yx")) {
		t.Fatal("hash ignores order")
	}
	seen := map[string]bool{}
	for i := range 500 {
		seen[lineHash(fmt.Appendf(nil, "line %d", i))] = true
	}
	if len(seen) < 450 {
		t.Fatalf("only %d distinct hashes in 500 lines", len(seen))
	}
	for h := range seen {
		if !anchorForm.MatchString("1:" + h) {
			t.Fatalf("hash %q isn't a valid anchor", h)
		}
	}
}

func TestRenderAnchorsRoundTrips(t *testing.T) {
	const content = "a\r\n\nb\xff\nc"
	lines := strings.Split(strings.TrimSuffix(RenderAnchors([]byte(content)), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("%d lines: %q", len(lines), lines)
	}
	b := newBench(t)
	b.file("f", content)
	wantApplied(t, b.anchored("f", hashEdit{Start: lines[1], Text: "blank"}))
	b.wantContent("f", "a\r\nblank\nb\xff\nc")
}

// --- shell interception ----------------------------------------------------

func TestInterceptShell(t *testing.T) {
	const p = "*** Begin Patch\n*** Update File: f\n-a\n+b\n*** End Patch"
	cases := []struct {
		name, cmd, workdir string
		ok                 bool
	}{
		{"quoted heredoc", "apply_patch <<'EOF'\n" + p + "\nEOF", "", true},
		{"bare heredoc", "apply_patch <<EOF\n" + p + "\nEOF\n", "", true},
		{"double quoted", "apply_patch << \"PATCH\"\n" + p + "\nPATCH", "", true},
		{"other name", "applypatch <<'EOF'\n" + p + "\nEOF", "", true},
		{"cd first", "cd sub && apply_patch <<'EOF'\n" + p + "\nEOF", "sub", true},
		{"cd quoted", "cd 'my dir' && apply_patch <<'EOF'\n" + p + "\nEOF", "my dir", true},
		{"bare patch", p, "", true},
		{"script after", "apply_patch <<'EOF'\n" + p + "\nEOF\nrm -rf x", "", false},
		{"script before", "rm x; apply_patch <<'EOF'\n" + p + "\nEOF", "", false},
		{"cd chained", "cd a && cd b && apply_patch <<'EOF'\n" + p + "\nEOF", "", false},
		{"cd expansion", "cd $(evil) && apply_patch <<'EOF'\n" + p + "\nEOF", "", false},
		{"cd backticks", "cd `evil` && apply_patch <<'EOF'\n" + p + "\nEOF", "", false},
		{"piped", "cat <<'EOF' | apply_patch\n" + p + "\nEOF", "", false},
		{"not a patch", "apply_patch <<'EOF'\nhello\nEOF", "", false},
		{"unterminated", "apply_patch <<'EOF'\n" + p, "", false},
		{"early end", "apply_patch <<'EOF'\n" + p + "\nEOF\nmore\nEOF", "", false},
		{"ordinary", "go test ./...", "", false},
		{"redirect", "apply_patch < patch.txt", "", false},
		{"mentions it", "echo apply_patch", "", false},
		{"indented delimiter form", "apply_patch <<-EOF\n" + p + "\nEOF", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, ok := InterceptShell(c.cmd)
			if ok != c.ok {
				t.Fatalf("ok = %v, want %v", ok, c.ok)
			}
			if !ok {
				return
			}
			var in rawInput
			if err := json.Unmarshal(raw, &in); err != nil {
				t.Fatal(err)
			}
			if in.Workdir != c.workdir || !strings.HasPrefix(strings.TrimSpace(in.Patch), beginPatch) {
				t.Fatalf("%+v", in)
			}
			if _, f := parseInput(raw); f != nil {
				t.Fatalf("output doesn't parse: %v", f)
			}
		})
	}
}

func TestInterceptedPatchRunsLikeAnyOther(t *testing.T) {
	b := newBench(t)
	b.file("sub/f", "a\n")
	raw, ok := InterceptShell("cd sub && apply_patch <<'EOF'\n" + updatePatch("f", "-a", "+b") + "\nEOF")
	if !ok {
		t.Fatal("not intercepted")
	}
	wantApplied(t, b.run(raw))
	b.wantContent("sub/f", "b\n")
}
