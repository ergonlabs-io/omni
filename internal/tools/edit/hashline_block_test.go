package edit

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files in testdata")

// block renders lines [from, to] of content as read shows them to a
// hash-anchored model, which is what one pastes into start.
func block(content string, from, to int) string {
	lines := strings.Split(strings.TrimSuffix(RenderAnchors([]byte(content)), "\n"), "\n")
	return strings.Join(lines[from-1:to], "\n")
}

// The calls in testdata/hashline are nvidia/nemotron-3-ultra's own, from the
// 2026-11-09 benchmark study, against the files it had just read. Before blocks
// were read as ranges, each replaced only the block's first line and reported
// applied. h04-block-no-text is its first call as sent, h04-block is that block
// with the text its later rewrite settled on, and h04-header is its second call,
// against the file the first had left. Run with -update to rewrite after.txt and result.json, then check them.
func TestHashlineBlockGolden(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("testdata", "hashline", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no golden cases: %v", err)
	}
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			read := func(name string) []byte {
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil && !(*updateGolden && os.IsNotExist(err)) {
					t.Fatal(err)
				}
				return data
			}
			before, input := read("before.txt"), read("input.json")
			b := newBench(t)
			b.file("f", string(before))
			out := b.run(json.RawMessage(input))
			got, err := json.MarshalIndent(out, "", " ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			after := b.content("f")
			if *updateGolden {
				for name, data := range map[string][]byte{"after.txt": []byte(after), "result.json": got} {
					if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				return
			}
			if want := read("after.txt"); after != string(want) {
				t.Errorf("file:\n got %q\nwant %q", after, want)
			}
			if want := read("result.json"); string(got) != string(want) {
				t.Errorf("result:\n got %s\nwant %s", got, want)
			}
			if out.Status == StatusRejected && after != string(before) {
				t.Error("a refused edit changed the file")
			}
		})
	}
}

func TestHashlineBlocks(t *testing.T) {
	const before = "one\ntwo\nthree\nfour\nfive\n"
	a := anchorsOf(before)
	full := block(before, 1, 5)
	cases := []struct {
		name  string
		edit  hashEdit
		after string // empty for a refusal
		says  string // in a refusal's message
	}{
		{"block is a range", hashEdit{Start: block(before, 2, 4), Text: "X"}, "one\nX\nfive\n", ""},
		{"block with a trailing newline", hashEdit{Start: block(before, 2, 3) + "\n", Text: "X\nY\n"}, "one\nX\nY\nfour\nfive\n", ""},
		{"block of the whole file", hashEdit{Start: full, Text: "only"}, "only\n", ""},
		{"block with CRLF between its lines", hashEdit{Start: strings.ReplaceAll(block(before, 1, 2), "\n", "\r\n"), Text: "X"}, "X\nthree\nfour\nfive\n", ""},
		{"indented block", hashEdit{Start: "  " + strings.ReplaceAll(block(before, 1, 2), "\n", "\n  "), Text: "X"}, "X\nthree\nfour\nfive\n", ""},
		{"end agrees with the block", hashEdit{Start: block(before, 2, 3), End: a[2], Text: "X"}, "one\nX\nfour\nfive\n", ""},
		{"end is the same block", hashEdit{Start: block(before, 2, 3), End: block(before, 2, 3), Text: "X"}, "one\nX\nfour\nfive\n", ""},
		{"one anchor with its text, as before", hashEdit{Start: a[1] + "|two", Text: "X"}, "one\nX\nthree\nfour\nfive\n", ""},
		{"one anchor with its text and a newline", hashEdit{Start: a[1] + "|two\n", Text: "X"}, "one\nX\nthree\nfour\nfive\n", ""},

		{"end disagrees with the block", hashEdit{Start: block(before, 2, 3), End: a[3], Text: "X"}, "", `start "` + a[1] + `", end "` + a[2] + `"`},
		{"end is another block", hashEdit{Start: block(before, 2, 3), End: block(before, 3, 4), Text: "X"}, "", "doesn't agree"},
		{"end is a block", hashEdit{Start: a[0], End: block(before, 2, 3), Text: "X"}, "", `start "` + a[0] + `", end "` + a[2] + `"`},
		{"after is a block", hashEdit{After: block(before, 2, 3), Text: "X"}, "", `after "` + a[2] + `"`},
		{"before is a block", hashEdit{Before: block(before, 2, 3), Text: "X"}, "", `before "` + a[1] + `"`},
		{"not contiguous", hashEdit{Start: block(before, 1, 1) + "\n" + block(before, 3, 3), Text: "X"}, "", "aren't contiguous"},
		{"a line repeated", hashEdit{Start: block(before, 1, 2) + "\n" + block(before, 2, 2), Text: "X"}, "", "aren't contiguous"},
		{"backwards", hashEdit{Start: block(before, 2, 2) + "\n" + block(before, 1, 1), Text: "X"}, "", "aren't contiguous"},
		{"a line without an anchor", hashEdit{Start: block(before, 1, 2) + "\nthree", Text: "X"}, "", `its line 3, "three"`},
		{"a blank line inside", hashEdit{Start: block(before, 1, 1) + "\n\n" + block(before, 2, 2), Text: "X"}, "", "its line 2"},
		{"anchors without their text", hashEdit{Start: a[0] + "\n" + a[1], Text: "X"}, "", `start "` + a[0] + `", end "` + a[1] + `"`},
		{"text, then anchors", hashEdit{Start: "one\n" + block(before, 2, 2), Text: "X"}, "", `its line 1, "one"`},
		{"no text", hashEdit{Start: block(before, 2, 3)}, "", "To delete those lines"},
		{"stale hash inside", hashEdit{Start: strings.Replace(block(before, 1, 3), a[1], "2:zzz", 1), Text: "X"}, "", `2:zzz doesn't match line 2`},
		{"stale hash at the end", hashEdit{Start: block(before, 1, 2) + "\n3:zzz|three", Text: "X"}, "", `start "` + a[0] + `", end "3:zzz"`},
		{"past the end of the file", hashEdit{Start: block(before, 4, 5) + "\n6:abc|six", Text: "X"}, "", "doesn't match line 6"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", before)
			out := b.anchored("f", c.edit)
			if c.after != "" {
				wantApplied(t, out)
				b.wantContent("f", c.after)
				return
			}
			f := wantCode(t, out, CodeInvalidInput)
			if !strings.Contains(f.Message, c.says) {
				t.Errorf("message %q doesn't say %q", f.Message, c.says)
			}
			b.wantContent("f", before)
		})
	}
}

// A block that doesn't match the file comes back with fresh anchors, as a
// stale anchor does, so the model can redo it without a read.
func TestHashlineStaleBlockShowsFreshAnchors(t *testing.T) {
	const before = "one\ntwo\nthree\n"
	a := anchorsOf(before)
	b := newBench(t)
	b.file("f", before)
	f := wantCode(t, b.anchored("f", hashEdit{Start: a[0] + "|one\n2:zzz|two", Text: "X"}), CodeInvalidInput)
	if !strings.Contains(f.Fresh, a[1]+"|two") {
		t.Fatalf("fresh anchors %q lack line 2", f.Fresh)
	}
	b.wantContent("f", before)
	wantApplied(t, b.anchored("f", hashEdit{Start: a[0], End: a[1], Text: "X"}))
	b.wantContent("f", "X\nthree\n")
}

// A CRLF file's lines keep their endings when a block replaces them, and a
// block copied with CRLF or LF reads the same.
func TestHashlineBlockInCRLFFile(t *testing.T) {
	const before = "one\r\ntwo\r\nthree\r\nfour\r\n"
	for name, sep := range map[string]string{"LF": "\n", "CRLF": "\r\n"} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", before)
			start := strings.ReplaceAll(block(before, 2, 3), "\n", sep)
			wantApplied(t, b.anchored("f", hashEdit{Start: start, Text: "X\nY\nZ"}))
			b.wantContent("f", "one\r\nX\r\nY\r\nZ\r\nfour\r\n")
		})
	}
}

// The two shapes from the study, as counts: h05's 10-line value (nine lines and a
// trailing newline) replaces nine lines, and h04's header fix replaces four.
func TestHashlineBlockCounts(t *testing.T) {
	const before = "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\n"
	b := newBench(t)
	b.file("f", before)
	out := b.anchored("f", hashEdit{Start: block(before, 1, 9) + "\n", Text: "A\nB\nC\nD\nE\nF\nG\nH\nI\n"})
	wantApplied(t, out)
	if f := out.Files[0]; f.Added != 9 || f.Removed != 9 {
		t.Fatalf("added %d, removed %d; want 9 and 9", f.Added, f.Removed)
	}
	b.wantContent("f", "A\nB\nC\nD\nE\nF\nG\nH\nI\nj\n")
}
