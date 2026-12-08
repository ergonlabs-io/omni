package docs

import (
	"testing"
	"time"
)

// Stand-ins for the raw packages the workbook and deck-render paths run on, for
// what the engine script itself decides: how it reads a used range, and which
// slides it will draw. A workbook's sheets come from the fixture: a used range
// and the formulas in it, every other cell empty. A deck is fx.deckSlides empty
// slides, drawn as a blank canvas.
var stubRaw = map[string]string{
	"@betteroffice/xlsx/package.json":                `{"name":"@betteroffice/xlsx","type":"module","exports":"./index.js"}`,
	"@betteroffice/xlsx/generated/xlsx_wasm_bg.wasm": "",
	"@betteroffice/xlsx/index.js": `
import { readFileSync } from 'node:fs';
const fx = JSON.parse(readFileSync(process.env.STUB_FIXTURE, 'utf8'));
const col = (s) => [...s].reduce((n, c) => n * 26 + c.charCodeAt(0) - 64, 0);
const name = (n) => { let s = ''; for (; n; n = Math.floor((n - 1) / 26)) s = String.fromCharCode(65 + (n - 1) % 26) + s; return s; };
export const initWasm = async () => {};
export const openWorkbook = () => {
  const reads = [];
  const steps = [];
  const sheet = (id) => fx.sheets.find((s) => s.name === id);
  return {
    sheetInfo: () => ({ sheetNames: fx.sheets.map((s) => s.name), sheetIds: fx.sheets.map((s) => s.name) }),
    exportStructured: (o) => ({ ok: true, content: { sheets: [{ kind: 'worksheet', usedRange: fx.sheets[o.scope[0].sheet].usedRange }] } }),
    readCells: (o) => {
      const t = o.ranges[0];
      const m = /^([A-Z]+)(\d+):([A-Z]+)(\d+)$/.exec(t.range.a1);
      const [c0, r0, c1, r1] = [col(m[1]), +m[2], col(m[3]), +m[4]];
      reads.push((r1 - r0 + 1) * (c1 - c0 + 1));
      const formulas = sheet(t.sheetId).formulas ?? {};
      const names = [];
      for (let c = c0; c <= c1; c++) names.push(name(c));
      const rows = [];
      for (let r = r0; r <= r1; r++) rows.push(names.map((n) => ({ a1: n + r, value: { kind: 'empty' }, formula: formulas[n + r] ?? null, displayText: '' })));
      return { ok: true, ranges: [{ target: t, cells: rows }] };
    },
    version: () => 'v1',
    applyEdits: (e) => { steps.push(...e.steps); return { ok: true, applied: true }; },
    save: () => Buffer.from(JSON.stringify({ reads, steps })),
    dispose: () => {},
  };
};
`,
	"@betteroffice/pptx/package.json":                `{"name":"@betteroffice/pptx","type":"module","exports":"./index.js"}`,
	"@betteroffice/pptx/generated/pptx_wasm_bg.wasm": "",
	"@betteroffice/pptx/index.js": `
import { readFileSync } from 'node:fs';
const fx = JSON.parse(readFileSync(process.env.STUB_FIXTURE, 'utf8'));
export const initWasm = async () => {};
export const paintSlide = async () => {};
export const openPresentation = () => ({
  snapshot: () => ({ widthEmu: 9144000, heightEmu: 6858000, slides: Array.from({ length: fx.deckSlides }, () => ({ shapes: [] })) }),
  registerFont: () => {},
  layoutSlide: () => ({ width: 960, height: 720 }),
  dispose: () => {},
});
`,
	"@betteroffice/fonts/package.json": `{"name":"@betteroffice/fonts","type":"module","exports":"./index.js"}`,
	"@betteroffice/fonts/index.js": `
export const createFontProvider = () => ({ resolve: () => async () => new ArrayBuffer(4) });
export const resolveGlyphFallbackFace = () => null;
`,
	"@napi-rs/canvas/package.json": `{"name":"@napi-rs/canvas","type":"module","exports":"./index.js"}`,
	"@napi-rs/canvas/index.js": `
export const createCanvas = (width, height) => ({ width, height, getContext: () => ({}), encode: async () => Buffer.from('png') });
export const GlobalFonts = { register: () => {} };
export const loadImage = async () => null;
`,
	"image-size/package.json": `{"name":"image-size","type":"module","exports":"./index.js"}`,
	"image-size/index.js":     `export const imageSize = () => ({});`,
}

func recalc() map[string]any {
	return oneEdit(map[string]any{"op": "recalculate"}, "xlsx")
}

func sheetFixture(used string, formulas map[string]string) map[string]any {
	return map[string]any{"sheets": []map[string]any{{"name": "S", "usedRange": used, "formulas": formulas}}}
}

// A used range is read a block of rows at a time: a formula 30,000 rows down a
// single column is found in two reads, not 30,000.
func TestEngineReadsAUsedRangeInBlocks(t *testing.T) {
	reply, saved := runStub(t, sheetFixture("A1:A40000", map[string]string{"A30000": "=1+1"}), recalc())
	if reply["ok"] != true {
		t.Fatalf("reply %v", reply)
	}
	reads := saved["reads"].([]any)
	if len(reads) != 2 || reads[0] != float64(16384) {
		t.Fatalf("%d reads, the first of %v cells", len(reads), reads[0])
	}
	steps := saved["steps"].([]any)
	if len(steps) != 2 || steps[1].(map[string]any)["target"].(map[string]any)["range"].(map[string]any)["a1"] != "A30000" {
		t.Fatalf("steps %v", steps)
	}
	// A wide range is still read whole rows at a time, and every cell is seen.
	reply, saved = runStub(t, sheetFixture("A1:XFD3", map[string]string{"XFD3": "=2"}), recalc())
	if reads := saved["reads"].([]any); reply["ok"] != true || len(reads) != 3 || len(saved["steps"].([]any)) != 2 {
		t.Fatalf("wide: %v %v", reply, saved)
	}
}

// A used range of A1:XFD5000 with no formula in it took minutes a row at a time.
// It is refused once a request has looked through its budget of cells, by a
// recalculation and by the guard's check, and a range within the budget is read.
func TestEngineRefusesAUsedRangePastItsCellBudget(t *testing.T) {
	for _, req := range []map[string]any{recalc(), {"op": "check", "format": "xlsx"}} {
		start := time.Now()
		reply, _ := runStub(t, sheetFixture("A1:XFD5000", nil), req)
		if reply["ok"] != false || reply["code"] != "CELL_LIMIT" {
			t.Fatalf("%v: reply %v", req["op"], reply)
		}
		// The stand-in builds a cell in well under a microsecond; a minute is a
		// scan that wasn't stopped.
		if took := time.Since(start); took > time.Minute {
			t.Fatalf("%v: refused after %s", req["op"], took)
		}
	}
	// The budget is the request's, not a sheet's: two sheets of half of it and
	// one row more are refused, and exactly the budget is read.
	two := func(second string) map[string]any {
		return map[string]any{"sheets": []map[string]any{{"name": "S", "usedRange": "A1:XFD128"}, {"name": "T", "usedRange": second}}}
	}
	if reply, _ := runStub(t, two("A1:XFD128"), recalc()); reply["ok"] != true {
		t.Fatalf("at the budget: %v", reply)
	}
	if reply, _ := runStub(t, two("A1:XFD129"), recalc()); reply["code"] != "CELL_LIMIT" {
		t.Fatalf("a row past the budget: %v", reply)
	}
	e := engineSentence(OpEdit, "CELL_LIMIT")
	if e.Kind != Limit || e.Sentence != "A sheet's used range has more cells than the document engine will look through, so omni stopped there and changed nothing." {
		t.Fatalf("CELL_LIMIT is %s %q", e.Kind, e.Sentence)
	}
}

// A named range is still cut at the list limit and flagged, however far it reaches.
func TestEngineCutsALongNamedRange(t *testing.T) {
	reply, _ := runStub(t, sheetFixture("A1:A9", nil), map[string]any{"op": "read", "format": "xlsx", "sheet": "S", "range": "A1:XFD1048576"})
	if reply["ok"] != true || reply["truncated"] != "cells" || len(reply["cells"].([]any)) != 2000 {
		t.Fatalf("reply ok %v truncated %v", reply["ok"], reply["truncated"])
	}
}

// A deck's render refuses a slide number as a document's refuses a page: one that
// isn't a whole number from 1 is INVALID_ARGUMENT, a first one past the end is
// PAGE_OUT_OF_RANGE, and one past the end after a slide that was drawn ends the run.
func TestEngineChecksADecksSlideNumbers(t *testing.T) {
	render := func(pages ...any) map[string]any {
		req := map[string]any{"op": "render", "format": "pptx"}
		if pages != nil {
			req["pages"] = pages
		}
		reply, _ := runStub(t, map[string]any{"deckSlides": 2}, req)
		return reply
	}
	for code, cases := range map[string][][]any{
		"INVALID_ARGUMENT":  {{0}, {-1}, {1.5}, {100001}, {1, 0}, {"2"}},
		"PAGE_OUT_OF_RANGE": {{3}, {9}, {9, 12}},
	} {
		for _, pages := range cases {
			if reply := render(pages...); reply["ok"] != false || reply["code"] != code {
				t.Errorf("pages %v: reply %v, want %s", pages, reply, code)
			}
		}
	}
	drawn := func(reply map[string]any) []float64 {
		var ns []float64
		if reply["ok"] != true || reply["pageCount"] != float64(2) {
			t.Fatalf("reply %v", reply)
		}
		for _, p := range reply["pages"].([]any) {
			ns = append(ns, p.(map[string]any)["page"].(float64))
		}
		return ns
	}
	for _, c := range []struct {
		pages []any
		want  []float64
	}{{nil, []float64{1, 2}}, {[]any{2}, []float64{2}}, {[]any{2, 1, 2}, []float64{1, 2}}, {[]any{2, 9}, []float64{2}}} {
		got := drawn(render(c.pages...))
		if len(got) != len(c.want) || got[0] != c.want[0] || got[len(got)-1] != c.want[len(c.want)-1] {
			t.Errorf("pages %v: drew %v, want %v", c.pages, got, c.want)
		}
	}
	if e := engineSentence(OpRender, "PAGE_OUT_OF_RANGE"); e.Kind != Invalid || e.Sentence != "That page, slide, sheet or cell isn't in the document." {
		t.Errorf("PAGE_OUT_OF_RANGE is %s %q", e.Kind, e.Sentence)
	}
}
