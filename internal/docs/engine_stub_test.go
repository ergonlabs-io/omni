package docs

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run engine.mjs under Node against a stand-in for
// @betteroffice/agents that cuts text and pages the way the real package does
// (DOC-35): DOCX list text at 120 characters and read at 4,000, PPTX shape text
// at 160 and ten shapes a slide, XLSX cells at 400, XLSX outline pages of a few
// sheets, and a PPTX find_replace that reports applied when nothing matched. They
// need Node, not the built engine, and skip without it.

const stubAgents = `
import { readFileSync } from 'node:fs';
const fx = JSON.parse(readFileSync(process.env.STUB_FIXTURE, 'utf8'));
const fail = (code) => { const e = new Error('stub ' + code); e.code = code; throw e; };
const calls = { list: 0, read: 0, readSlide: 0 };
const split = (t, i) => /[\uD800-\uDBFF]/.test(t.charAt(i - 1)) && /[\uDC00-\uDFFF]/.test(t.charAt(i));
// win is a window of a text as the package cuts one: a window that would split a
// surrogate pair backs off one unit, and fx.window caps it, as 100 runs of
// fx.runLen characters do on a Word paragraph.
const win = (text, o = {}, def = 4000, max = 16000, cap = fx.window) => {
  let start = o.start ?? 0;
  if (split(text, start)) start--;
  let len = Math.min(o.length ?? def, max);
  if (cap) len = Math.min(len, cap);
  let end = Math.min(text.length, start + len);
  if (split(text, end)) end--;
  return { text: text.slice(start, end), start, end, length: text.length, nextStart: end < text.length ? end : null };
};
let proposed = [];
let writes = [];
const docx = () => {
  const ps = fx.paragraphs;
  const item = (p, i) => ({ ref: 'r' + (i + 1), revision: 1, story: 'body', paragraph: i + 1, style: p.style ?? '', text: p.text.slice(0, 120), length: p.text.length });
  return {
    overview: () => ({ version: 7, stories: [{ story: 'body' }], nextOffset: null }),
    list: (o = {}) => { const off = o.offset ?? 0, lim = o.limit ?? 30; return { items: ps.slice(off, off + lim).map((p, k) => item(p, off + k)), nextOffset: off + lim < ps.length ? off + lim : null, total: ps.length }; },
    read: (ref, o) => { const i = Number(ref.slice(1)) - 1; return { ref, revision: 1, story: 'body', style: '', ...win(ps[i].text, o, 4000, 16000, fx.runLen ? 100 * fx.runLen : fx.window) }; },
    propose: (i) => { proposed.push(i.edits[0]); return { id: 'p1' }; },
    accept: () => ({ changes: 1 }),
    export: () => Buffer.from(JSON.stringify({ proposed })),
    close: () => {},
  };
};
const cellText = (v) => (v == null ? null : v);
const xlsx = () => {
  const sheets = fx.sheets;
  const cell = (s, c) => {
    const text = c.text ?? '';
    const long = text.length > 400 || (c.formula ?? '').length > 400;
    return { ref: s.name + '!' + c.a1, a1: c.a1, value: c.text !== undefined ? { kind: 'text', value: text.slice(0, 400) } : { kind: 'empty' }, formula: c.formula === undefined ? null : c.formula.slice(0, 400), displayText: text.slice(0, 400), truncated: long };
  };
  return {
    outline: (o = {}) => { const off = o.offset ?? 0; const items = sheets.slice(off, off + 2).map((s) => ({ name: s.name, usedRange: s.usedRange ?? 'A1:A1', kind: 'worksheet' })); return { version: 'v1', items, nextOffset: off + items.length < sheets.length ? off + items.length : null }; },
    readCells: (o) => { const s = sheets.find((x) => x.name === o.sheet); const off = o.offset ?? 0; return { cells: s.cells.slice(off, off + 100).map((c) => cell(s, c)), nextOffset: off + 100 < s.cells.length ? off + 100 : null }; },
    read: (ref, o) => { const [n, a1] = ref.split('!'); const s = sheets.find((x) => x.name === n); const c = s.cells.find((x) => x.a1 === a1); const f = o.field ?? 'displayText'; return { field: f, ...win(f === 'formula' ? c.formula : (c.text ?? ''), o, 4000) }; },
    writeRanges: (i) => { writes.push(...i.edits); return { applied: true }; },
    export: () => Buffer.from(JSON.stringify({ writes })),
    close: () => {},
  };
};
const pptx = () => {
  // A shape's text is its stories joined by a line break; a story is paragraphs.
  const stories = (x) => x.stories ?? [x.text];
  const textOf = (x) => stories(x).join('\n');
  const slides = fx.slides.map((s) => ({ ...s, shapes: s.shapes.map((x) => ({ ...x, text: textOf(x) })) }));
  const flat = (s) => s.shapes;
  const sum = (x) => ({ id: x.id, name: x.name, parentId: x.parent ?? null, text: { text: x.text.slice(0, 160), length: x.text.length, truncated: x.text.length > 160 } });
  const outline = (o = {}) => {
    const off = o.offset ?? 0, lim = o.limit ?? 10, so = o.shapeOffset ?? 0, sl = o.shapeLimit ?? 10;
    const items = slides.slice(off, off + lim).map((s, k) => { const sel = flat(s).slice(so, so + sl).map(sum); return { index: off + k + 1, id: s.id, layoutId: 'L', title: s.title.slice(0, 160), titleTruncated: s.title.length > 160, shapes: sel, shapeCount: flat(s).length, nextShapeOffset: so + sel.length < flat(s).length ? so + sel.length : null }; });
    return { version: 'dv1', size: { points: { width: 720, height: 540 } }, slides: items, total: slides.length, nextOffset: off + items.length < slides.length ? off + items.length : null };
  };
  // The paragraphs of the deck, as the package lists them: every shape's every
  // story's every paragraph, with the first 120 characters.
  const paras = [];
  slides.forEach((s) => flat(s).forEach((x) => stories(x).forEach((st, si) => st.split('\n').forEach((t) => paras.push({ ref: 'p' + (paras.length + 1), slideId: s.id, shapeId: x.id, story: x.id + ':st' + si, text: t })))));
  return {
    outline,
    list: (o = {}) => { calls.list++; const off = o.offset ?? 0, lim = o.limit ?? 30; return { items: paras.slice(off, off + lim).map((p) => ({ ref: p.ref, slideId: p.slideId, shapeId: p.shapeId, story: p.story, text: p.text.slice(0, 120), length: p.text.length })), total: paras.length, nextOffset: off + lim < paras.length ? off + lim : null }; },
    read: (ref, o) => { calls.read++; const p = paras.find((x) => x.ref === ref); return { ref, ...win(p.text, o) }; },
    readSlide: () => { calls.readSlide++; fail('STUB_NO_READSLIDE'); },
    edit: (i) => {
      if (i.version !== 'dv1') fail('STALE_TARGET');
      if (fx.rawFail) fail(fx.rawFail);
      const e = i.edits[0];
      writes.push(e);
      if (e.op === 'find_replace') {
        const n = slides.flatMap((s) => (e.slide && s.id !== e.slide ? [] : flat(s))).filter((x) => !e.shape || x.id === e.shape).reduce((a, x) => a + (x.real ?? x.text).split(e.query).length - 1, 0);
        return { applied: true, version: 'dv1', results: [{ index: 0, op: e.op, changed: n > 0, replacements: n }] };
      }
      return { applied: true, version: 'dv1', results: [{ index: 0, op: e.op }] };
    },
    export: () => Buffer.from(JSON.stringify({ writes, calls })),
    close: () => {},
  };
};
export const openDocx = async () => docx();
export const openXlsx = async () => xlsx();
export const openPptx = async () => pptx();
`

// runStub runs engine.mjs on a request against the stand-in, with the fixture
// the stand-in serves, and returns the engine's reply and what it saved.
func runStub(t *testing.T, fixture, req map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs node")
	}
	dir := t.TempDir()
	src, err := os.ReadFile("engine.mjs")
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(dir, "node_modules", "@betteroffice", "agents")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		filepath.Join(dir, "engine.mjs"):   string(src),
		filepath.Join(dir, "package.json"): `{"type":"module"}`,
		filepath.Join(pkg, "package.json"): `{"name":"@betteroffice/agents","type":"module","exports":"./index.js"}`,
		filepath.Join(pkg, "index.js"):     stubAgents,
		filepath.Join(dir, "fixture.json"): mustJSON(t, fixture),
		filepath.Join(dir, "input.bin"):    "x",
	} {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	req["input"], req["out"] = filepath.Join(dir, "input.bin"), out
	cmd := exec.Command(node, filepath.Join(dir, "engine.mjs"))
	cmd.Dir = dir
	cmd.Env = []string{"STUB_FIXTURE=" + filepath.Join(dir, "fixture.json"), "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = bytes.NewReader([]byte(mustJSON(t, req)))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("engine: %v: %s", err, stderr.String())
	}
	var reply map[string]any
	line := strings.TrimSpace(stdout.String())
	if err := json.Unmarshal([]byte(line[strings.LastIndexByte(line, '\n')+1:]), &reply); err != nil {
		t.Fatalf("reply %q: %v", line, err)
	}
	saved := map[string]any{}
	for _, ext := range []string{"docx", "xlsx", "pptx"} {
		if b, err := os.ReadFile(filepath.Join(out, "document."+ext)); err == nil {
			json.Unmarshal(b, &saved)
		}
	}
	return reply, saved
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func words(prefix string, n int) string {
	return prefix + strings.Repeat("abcdefghij", n/10)
}

// A paragraph past what one read returns is compared and edited whole: the read
// is paged, not cut, so no ANCHOR_MISMATCH and the edit lands where it was asked.
func TestEngineReadsALongWordParagraphWhole(t *testing.T) {
	long := words("", 9000) + " NEEDLE tail"
	fx := map[string]any{"paragraphs": []map[string]any{{"text": "first"}, {"text": long}}}
	reply, saved := runStub(t, fx, map[string]any{
		"op": "edit", "format": "docx",
		"edits": []map[string]any{{"op": "replace_text", "at": "p2", "para": 2, "story": "body", "find": "NEEDLE", "replace": "PIN", "placeText": long}},
	})
	if reply["ok"] != true {
		t.Fatalf("reply %v", reply)
	}
	p := saved["proposed"].([]any)[0].(map[string]any)
	if int(p["start"].(float64)) != strings.Index(long, "NEEDLE") || p["oldText"] != "NEEDLE" {
		t.Fatalf("edit %v, want start %d", p, strings.Index(long, "NEEDLE"))
	}
}

// A find that is only in the part a read leaves out is found; one that is cut
// in two by the old limit is still once.
func TestEngineDoesNotMatchAWordPrefix(t *testing.T) {
	long := words("", 4000) + "XYZ"
	fx := map[string]any{"paragraphs": []map[string]any{{"text": long}}}
	// placeText that is only the first 4000 letters is a different text.
	reply, _ := runStub(t, fx, map[string]any{
		"op": "edit", "format": "docx",
		"edits": []map[string]any{{"op": "replace_text", "at": "p1", "para": 1, "story": "body", "find": "XYZ", "replace": "Q", "placeText": long[:4000]}},
	})
	if reply["ok"] != false || reply["code"] != "ANCHOR_MISMATCH" {
		t.Fatalf("reply %v", reply)
	}
}

func TestEngineReadOpGivesWholeWordParagraphs(t *testing.T) {
	long := words("", 5000)
	fx := map[string]any{"paragraphs": []map[string]any{{"text": long}, {"text": "short"}}}
	reply, _ := runStub(t, fx, map[string]any{"op": "read", "format": "docx"})
	ps := reply["paragraphs"].([]any)
	if got := ps[0].(map[string]any)["text"]; got != long {
		t.Fatalf("paragraph 1 is %d characters, want %d", len(got.(string)), len(long))
	}
	if ps[1].(map[string]any)["text"] != "short" {
		t.Fatalf("%v", ps[1])
	}
}

func TestEngineFollowsTheWorkbookOutline(t *testing.T) {
	var sheets []map[string]any
	for _, n := range []string{"A", "B", "C", "D", "E"} {
		sheets = append(sheets, map[string]any{"name": n, "usedRange": "A1:A1", "cells": []map[string]any{{"a1": "A1", "text": n}}})
	}
	reply, _ := runStub(t, map[string]any{"sheets": sheets}, map[string]any{"op": "read", "format": "xlsx"})
	if got := len(reply["sheets"].([]any)); got != 5 {
		t.Fatalf("read gave %d sheets of 5", got)
	}
	// The recalculation touches a sheet's formula, last sheet included.
	for i := range sheets {
		sheets[i]["cells"] = []map[string]any{{"a1": "A1", "formula": "SUM(B1:B2)"}}
	}
	_, saved := runStub(t, map[string]any{"sheets": sheets}, map[string]any{"op": "edit", "format": "xlsx", "edits": []map[string]any{{"op": "recalculate"}}})
	seen := map[string]bool{}
	for _, w := range saved["writes"].([]any) {
		seen[w.(map[string]any)["sheet"].(string)] = true
	}
	if len(seen) != 5 {
		t.Fatalf("recalculated sheets %v", seen)
	}
}

// A cell cut at 400 characters is read whole, and a formula is written back whole.
func TestEngineReadsALongCellWhole(t *testing.T) {
	text := words("", 1500)
	formula := "IF(A1=\"" + words("", 600) + "\",1,0)"
	sheets := []map[string]any{{"name": "S", "usedRange": "A1:B1", "cells": []map[string]any{{"a1": "A1", "text": text}, {"a1": "B1", "formula": formula}}}}
	reply, _ := runStub(t, map[string]any{"sheets": sheets}, map[string]any{"op": "read", "format": "xlsx", "sheet": "S", "range": "A1:B1"})
	if reply["ok"] != true {
		t.Fatalf("reply %v", reply)
	}
	cs := reply["cells"].([]any)
	if got := cs[0].(map[string]any)["text"]; got != text {
		t.Fatalf("text is %d characters, want %d", len(got.(string)), len(text))
	}
	if got := cs[1].(map[string]any)["formula"]; got != formula {
		t.Fatalf("formula is %d characters, want %d", len(got.(string)), len(formula))
	}
	_, saved := runStub(t, map[string]any{"sheets": sheets}, map[string]any{"op": "edit", "format": "xlsx", "edits": []map[string]any{{"op": "recalculate"}}})
	w := saved["writes"].([]any)
	if last := w[len(w)-1].(map[string]any)["formulas"].([]any)[0].([]any)[0]; last != "="+formula {
		t.Fatalf("formula written back is %d characters, want %d", len(last.(string)), len(formula)+1)
	}
}

func deckFixture(shapes int, longText string) map[string]any {
	var sh []map[string]any
	for i := 1; i <= shapes; i++ {
		sh = append(sh, map[string]any{"id": "sp" + string(rune('a'+i)), "name": "Box " + string(rune('A'+i)), "text": "text " + string(rune('A'+i))})
	}
	if longText != "" {
		sh[shapes-1]["text"] = longText
	}
	return map[string]any{"slides": []map[string]any{{"id": "slide:0:1", "title": "T", "shapes": sh}}}
}

// A shape past the tenth is found, and a text of more than 160 characters is
// compared and edited whole.
func TestEngineFindsEveryShapeAndWholeShapeText(t *testing.T) {
	long := words("", 700) + " MARK end"
	fx := deckFixture(14, long)
	name := "Box " + string(rune('A'+14))
	reply, saved := runStub(t, fx, map[string]any{
		"op": "edit", "format": "pptx",
		"edits": []map[string]any{{"op": "replace_text", "at": "s1.sp5", "slide": 1, "shape": name, "find": "MARK", "replace": "DONE", "placeText": long}},
	})
	if reply["ok"] != true {
		t.Fatalf("reply %v", reply)
	}
	e := saved["writes"].([]any)[0].(map[string]any)
	if e["shape"] != "sp"+string(rune('a'+14)) || e["query"] != "MARK" {
		t.Fatalf("edit %v", e)
	}
	// Only the first 160 characters is not the shape's text.
	reply, _ = runStub(t, fx, map[string]any{
		"op": "edit", "format": "pptx",
		"edits": []map[string]any{{"op": "replace_text", "at": "s1.sp5", "slide": 1, "shape": name, "find": "MARK", "replace": "DONE", "placeText": long[:160]}},
	})
	if reply["code"] != "ANCHOR_MISMATCH" {
		t.Fatalf("reply %v", reply)
	}
}

func TestEngineReadOpGivesWholeDeckText(t *testing.T) {
	long := words("", 700)
	reply, _ := runStub(t, deckFixture(12, long), map[string]any{"op": "read", "format": "pptx"})
	text := reply["slides"].([]any)[0].(map[string]any)["text"].([]any)
	if len(text) != 12 || text[11] != long {
		t.Fatalf("%d texts; last is %d characters, want 12 and %d", len(text), len(text[len(text)-1].(string)), len(long))
	}
}

// A replace that finds nothing isn't a change, and one that finds three is three.
func TestEnginePptxReplaceCountsHits(t *testing.T) {
	fx := map[string]any{"slides": []map[string]any{{"id": "slide:0:1", "title": "T", "shapes": []map[string]any{{"id": "a", "name": "A", "text": "cat cat"}, {"id": "b", "name": "B", "text": "a cat"}}}}}
	reply, _ := runStub(t, fx, map[string]any{"op": "edit", "format": "pptx", "edits": []map[string]any{{"op": "replace_text", "find": "cat", "replace": "dog"}}})
	if got := reply["applied"].([]any)[0].(map[string]any)["changes"]; got != float64(3) {
		t.Fatalf("changes %v, want 3: %v", got, reply)
	}
	reply, saved := runStub(t, fx, map[string]any{"op": "edit", "format": "pptx", "edits": []map[string]any{{"op": "replace_text", "find": "zebra", "replace": "dog"}}})
	if reply["ok"] != false || reply["code"] != "NOT_FOUND" || saved["writes"] != nil && len(saved["writes"].([]any)) != 0 {
		t.Fatalf("a replace that found nothing: %v", reply)
	}
}

// The engine's lowercase, hyphenated failures are the codes omni names.
func TestEngineNormalisesRawFailureCodes(t *testing.T) {
	fx := deckFixture(1, "")
	fx["rawFail"] = "stale-version"
	reply, _ := runStub(t, fx, map[string]any{"op": "edit", "format": "pptx", "edits": []map[string]any{{"op": "replace_text", "find": "text", "replace": "x"}}})
	if reply["code"] != "STALE_VERSION" {
		t.Fatalf("reply %v", reply)
	}
	fx["rawFail"] = "locked-target"
	reply, _ = runStub(t, fx, map[string]any{"op": "edit", "format": "pptx", "edits": []map[string]any{{"op": "replace_text", "find": "text", "replace": "x"}}})
	if reply["code"] != "LOCKED_TARGET" {
		t.Fatalf("reply %v", reply)
	}
}

func TestEngineSentenceMapsStaleAndAmbiguousCodes(t *testing.T) {
	for code, want := range map[string]Kind{
		"STALE_VERSION": Stale, "STALE_TARGET": Stale, "STALE_CURSOR": Stale,
		"AMBIGUOUS_TEXT": Invalid, "AMBIGUOUS_MATCH": Invalid,
		"LOCKED_TARGET": Invalid, "TEXT_TRUNCATED": Limit,
	} {
		e := engineSentence(OpEdit, code)
		if e.Kind != want || strings.Contains(e.Sentence, "couldn't") {
			t.Errorf("%s: %s %q", code, e.Kind, e.Sentence)
		}
	}
	if s := engineSentence(OpEdit, "AMBIGUOUS_TEXT").Sentence; s != engineSentence(OpEdit, "AMBIGUOUS_MATCH").Sentence {
		t.Errorf("AMBIGUOUS_TEXT says %q", s)
	}
	if s := engineSentence(OpEdit, "STALE_TARGET").Sentence; !strings.Contains(s, "Read the document again") {
		t.Errorf("STALE_TARGET says %q", s)
	}
}

func oneEdit(op map[string]any, format string) map[string]any {
	return map[string]any{"op": "edit", "format": format, "edits": []map[string]any{op}}
}

// Word text is read whole where a read stops at 100 runs, and where a window
// would split a surrogate pair.
func TestEngineReadsWordTextAcrossRunCutsAndSurrogates(t *testing.T) {
	long := words("", 9000) + " NEEDLE tail"
	fx := map[string]any{"runLen": 10, "paragraphs": []map[string]any{{"text": long}}}
	reply, saved := runStub(t, fx, oneEdit(map[string]any{"op": "replace_text", "at": "p1", "para": 1, "story": "body", "find": "NEEDLE", "replace": "PIN", "placeText": long}, "docx"))
	if reply["ok"] != true || int(saved["proposed"].([]any)[0].(map[string]any)["start"].(float64)) != strings.Index(long, "NEEDLE") {
		t.Fatalf("run cut: %v %v", reply, saved)
	}
	emoji := words("", 3990) + "abcdefghi😀" + words("", 100) + " NEEDLE"
	fx = map[string]any{"paragraphs": []map[string]any{{"text": emoji}}}
	reply, _ = runStub(t, fx, map[string]any{"op": "read", "format": "docx"})
	if got := reply["paragraphs"].([]any)[0].(map[string]any)["text"]; got != emoji {
		t.Fatalf("surrogate window: text of %d characters, want %d", len(got.(string)), len(emoji))
	}
}

// A text that would take more windows than the engine will page through is a
// page limit, not a truncated text.
func TestEngineReportsAPageLimitApart(t *testing.T) {
	fx := map[string]any{"window": 1, "paragraphs": []map[string]any{{"text": words("", 2000)}}}
	reply, _ := runStub(t, fx, map[string]any{"op": "read", "format": "docx"})
	if reply["code"] != "PAGE_LIMIT" {
		t.Fatalf("reply %v", reply)
	}
	if e := engineSentence(OpRead, "PAGE_LIMIT"); e.Kind != Limit {
		t.Fatalf("PAGE_LIMIT is %s", e.Kind)
	}
}

// A slide whose derived title is long doesn't stop the deck being read.
func TestEngineReadsADeckWithALongTitle(t *testing.T) {
	fx := deckFixture(2, "")
	fx["slides"].([]map[string]any)[0]["title"] = words("", 200)
	reply, _ := runStub(t, fx, map[string]any{"op": "read", "format": "pptx"})
	if reply["ok"] != true {
		t.Fatalf("reply %v", reply)
	}
	title := reply["slides"].([]any)[0].(map[string]any)["title"].(string)
	if !strings.HasPrefix(title, words("", 160)) || !strings.HasSuffix(title, "…") || len([]rune(title)) != 161 {
		t.Fatalf("title %q", title)
	}
}

// Shapes are found by name before any text is read whole, and a deck's text comes
// from a page of its list, not a snapshot per shape or story.
func TestEngineReadsOnlyTheNamedShapesWholeText(t *testing.T) {
	long := words("", 700) + " MARK end"
	fx := deckFixture(13, long)
	shapes := fx["slides"].([]map[string]any)[0]["shapes"].([]map[string]any)
	for i := range shapes {
		shapes[i]["text"] = words("", 700) + " other"
		if i >= 11 {
			shapes[i]["parent"] = "group"
		}
	}
	// The target is a table-like shape of three stories, a child of a group.
	shapes[12]["stories"] = []string{words("", 300) + " MARK", words("", 250), words("", 250)}
	whole := strings.Join(shapes[12]["stories"].([]string), "\n")
	reply, saved := runStub(t, fx, oneEdit(map[string]any{"op": "replace_text", "at": "s1.sp5", "slide": 1, "shape": "Box " + string(rune('A'+13)), "find": "MARK", "replace": "DONE", "placeText": whole}, "pptx"))
	if reply["ok"] != true {
		t.Fatalf("reply %v", reply)
	}
	calls := saved["calls"].(map[string]any)
	if n := calls["list"].(float64) + calls["read"].(float64); n > 6 || calls["readSlide"].(float64) != 0 {
		t.Fatalf("calls %v, want a list page and the target's reads only", calls)
	}
}

// A replace that changed more than the one place found is refused and saved nothing.
func TestEngineRefusesAnAnchoredReplaceThatHitsTwice(t *testing.T) {
	fx := map[string]any{"slides": []map[string]any{{"id": "slide:0:1", "title": "T", "shapes": []map[string]any{{"id": "a", "name": "A", "text": "one cat", "real": "cat cat"}}}}}
	reply, saved := runStub(t, fx, oneEdit(map[string]any{"op": "replace_text", "at": "s1.sp1", "slide": 1, "shape": "A", "find": "cat", "replace": "dog", "placeText": "one cat"}, "pptx"))
	if reply["ok"] != false || reply["code"] != "AMBIGUOUS_MATCH" || saved["writes"] != nil {
		t.Fatalf("reply %v saved %v", reply, saved)
	}
}

// A raw package's not-found isn't the text to change being missing.
func TestEngineRawNotFoundIsNotMissingText(t *testing.T) {
	fx := deckFixture(1, "")
	fx["rawFail"] = "not-found"
	reply, _ := runStub(t, fx, oneEdit(map[string]any{"op": "replace_text", "find": "text", "replace": "x"}, "pptx"))
	if reply["code"] != "UNKNOWN_TARGET" {
		t.Fatalf("reply %v", reply)
	}
	if s := engineSentence(OpEdit, "UNKNOWN_TARGET").Sentence; strings.Contains(s, "text to change") {
		t.Fatalf("says %q", s)
	}
}

func TestEngineSentencesFitTheirCalls(t *testing.T) {
	if s := engineSentence(OpRead, "TEXT_TRUNCATED").Sentence; strings.Contains(s, "nothing was changed") {
		t.Errorf("a read says %q", s)
	}
	if s := engineSentence(OpEdit, "STALE_TARGET").Sentence; !strings.Contains(s, "if it happens again") || strings.Contains(s, "since it was read") {
		t.Errorf("STALE_TARGET says %q", s)
	}
}
