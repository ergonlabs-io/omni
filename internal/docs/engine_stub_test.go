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
const win = (text, o = {}, def = 4000, max = 16000) => {
  const start = o.start ?? 0;
  const len = Math.min(o.length ?? def, max);
  const end = Math.min(text.length, start + len);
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
    read: (ref, o) => { const i = Number(ref.slice(1)) - 1; return { ref, revision: 1, story: 'body', style: '', ...win(ps[i].text, o) }; },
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
  const slides = fx.slides;
  const flat = (s) => s.shapes;
  const sum = (x) => ({ id: x.id, name: x.name, text: { text: x.text.slice(0, 160), length: x.text.length, truncated: x.text.length > 160 } });
  const outline = (o = {}) => {
    const off = o.offset ?? 0, lim = o.limit ?? 10, so = o.shapeOffset ?? 0, sl = o.shapeLimit ?? 10;
    const items = slides.slice(off, off + lim).map((s, k) => { const sel = flat(s).slice(so, so + sl).map(sum); return { index: off + k + 1, id: s.id, layoutId: 'L', title: s.title.slice(0, 160), titleTruncated: s.title.length > 160, shapes: sel, shapeCount: flat(s).length, nextShapeOffset: so + sel.length < flat(s).length ? so + sel.length : null }; });
    return { version: 'dv1', size: { points: { width: 720, height: 540 } }, slides: items, total: slides.length, nextOffset: off + items.length < slides.length ? off + items.length : null };
  };
  return {
    outline,
    readSlide: (o) => { const s = slides.find((x) => x.id === o.slide); const x = flat(s).find((y) => y.id === o.shape); const w = win(x.text, { start: o.textStart, length: o.textLength }, 1000, 4000); return { shapes: [{ ...sum(x), stories: [{ id: 'st', ...w }], storyCount: 1 }] }; },
    edit: (i) => {
      if (i.version !== 'dv1') fail('STALE_TARGET');
      if (fx.rawFail) fail(fx.rawFail);
      const e = i.edits[0];
      writes.push(e);
      if (e.op === 'find_replace') {
        const n = slides.flatMap((s) => (e.slide && s.id !== e.slide ? [] : flat(s))).filter((x) => !e.shape || x.id === e.shape).reduce((a, x) => a + x.text.split(e.query).length - 1, 0);
        return { applied: true, version: 'dv1', results: [{ index: 0, op: e.op, changed: n > 0, replacements: n }] };
      }
      return { applied: true, version: 'dv1', results: [{ index: 0, op: e.op }] };
    },
    export: () => Buffer.from(JSON.stringify({ writes })),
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
