// Apache-2.0 attribution. The workbook operations (the xlsx() section) and the page
// renders (renderDocx, renderPptx) below are derived from @betteroffice/agents 0.3.0,
// Copyright 2026 Elia Hilse, The OpenOOXML Project, licensed under the Apache License,
// Version 2.0 (https://www.apache.org/licenses/LICENSE-2.0); the licence text and this
// notice are in THIRD_PARTY_NOTICES.md at the repository root. agents 0.3.0 ships no
// NOTICE file.
//
// Modified by Ergonlabs, Inc., 2026: rewritten on the raw @betteroffice/xlsx, docx and
// pptx packages, with the error contract, limits, paging and truncation flag changed to
// omni's, and the document laid out once per render.
// Copyright 2026 Ergonlabs, Inc. (for these modifications).
//
// omni's document engine script. The worker runs it with the staged, pinned Node,
// inside the sandbox and under Node's own permission model. It reads one request
// as JSON on stdin and prints one JSON line. The document it opens is the copy
// the worker rebuilt from what it checked, never the file the session named.
//
// Nothing here explains a failure in words. It reports the engine's error code,
// and the worker turns that into omni's own sentence: an engine's message can
// carry the document's text, a path or a stack.
import { readFile, writeFile } from 'node:fs/promises';

const MAX_LIST = 2000;

// failCode is an engine's error code as omni's worker names them: capitals,
// digits and underscores. The xlsx and pptx packages pass their raw failures
// through as lowercase words with hyphens (stale-version, locked-target), which
// are the same codes spelled another way.
function failCode(code) {
  let c = String(code || '');
  if (/^[a-z][a-z0-9]*(-[a-z0-9]+)*$/.test(c)) {
    c = c.toUpperCase().replaceAll('-', '_');
    // A raw package's not-found is about whatever it was asked for, a sheet or a
    // slide as likely as text, so it isn't omni's NOT_FOUND (the text to change).
    if (c === 'NOT_FOUND') c = 'UNKNOWN_TARGET';
  }
  return (c.match(/^[A-Z0-9_]{1,40}/) || ['ENGINE_FAILED'])[0];
}

function fail(code) {
  process.stdout.write(JSON.stringify({ ok: false, code: failCode(code) }) + '\n');
  process.exit(0);
}
process.on('uncaughtException', (e) => fail(e && e.code));
process.on('unhandledRejection', (e) => fail(e && e.code));

async function stdin() {
  const chunks = [];
  for await (const c of process.stdin) chunks.push(c);
  return JSON.parse(Buffer.concat(chunks).toString('utf8'));
}

// slidesOf is every slide with every one of its shapes. An outline page holds
// the first few shapes of each slide and says where the rest start
// (nextShapeOffset); a shape the page left out is a shape an edit couldn't find.
function slidesOf(p) {
  let o = p.outline({ limit: 100, shapeLimit: 100 });
  const slides = [...o.slides];
  while (o.nextOffset != null && slides.length < MAX_LIST) {
    o = p.outline({ offset: o.nextOffset, limit: 100, shapeLimit: 100 });
    slides.push(...o.slides);
  }
  // A deck past MAX_LIST slides is read to there; the read says so.
  slides.cut = o.nextOffset != null;
  for (const s of slides) {
    for (let pages = 0; s.nextShapeOffset != null; pages++) {
      if (pages >= 1000) fail('PAGE_LIMIT');
      const more = p.outline({ offset: s.index - 1, limit: 1, shapeOffset: s.nextShapeOffset, shapeLimit: 100 }).slides[0];
      if (!more || more.index !== s.index || !more.shapes.length) fail('TEXT_TRUNCATED');
      s.shapes.push(...more.shapes);
      s.nextShapeOffset = more.nextShapeOffset;
    }
  }
  return slides;
}

// A text the engine hands over cut short comes back whole by asking for it in
// windows, or not at all: nothing is compared, matched or written from a prefix.
const WINDOWS = 1000;

// windowed is a text read in windows until the engine says there is no more.
// readAt(start) gives {text, start, nextStart}; a window may begin a character
// early, to keep a surrogate pair whole, so it is laid over the text so far.
function windowed(readAt) {
  let text = '';
  let first = null;
  let start = 0;
  for (let n = 0; ; n++) {
    if (n >= WINDOWS) fail('PAGE_LIMIT');
    const r = readAt(start);
    first ??= r;
    if (r.start > text.length) fail('TEXT_TRUNCATED');
    text = text.slice(0, r.start) + r.text;
    if (r.nextStart == null) return { text, first };
    start = r.nextStart;
  }
}

// docxRead is a paragraph read whole: one read stops at 4000 characters or 100
// runs, by default, and says where to go on (nextStart).
function docxRead(doc, ref) {
  const { text, first } = windowed((start) => doc.read(ref, { start, length: 16000 }));
  return { ...first, text, nextStart: null };
}

// deckParagraphs is every paragraph of a deck, by the shape it is in. A list
// item gives the first 120 characters of a paragraph and its whole length. One
// pass over the list serves every shape; reading a deck's content costs a
// snapshot, so it is done a page at a time, not once per shape or story.
const paragraphsOfDeck = new WeakMap();
function deckParagraphs(doc) {
  let by = paragraphsOfDeck.get(doc);
  if (by) return by;
  by = new Map();
  let offset = 0;
  for (let pages = 0; offset != null; pages++) {
    if (pages >= 1000) fail('PAGE_LIMIT');
    const r = doc.list({ offset, limit: 100 });
    for (const it of r.items ?? []) {
      if (!by.has(it.shapeId)) by.set(it.shapeId, []);
      by.get(it.shapeId).push(it);
    }
    offset = r.nextOffset;
  }
  paragraphsOfDeck.set(doc, by);
  return by;
}

// shapeText is a shape's whole text: an outline gives the first 160 characters.
// Its paragraphs are joined by a line break within a story and its stories by
// another, as the outline does.
function shapeText(doc, slide, shape) {
  if (!shape.text?.truncated) return shape.text?.text ?? '';
  const stories = [];
  const index = new Map();
  for (const it of deckParagraphs(doc).get(shape.id) ?? []) {
    const text = it.length > (it.text ?? '').length ? windowed((start) => doc.read(it.ref, { start, length: 16000 })).text : it.text ?? '';
    if (!index.has(it.story)) { index.set(it.story, []); stories.push(index.get(it.story)); }
    // The list writes a line break inside a paragraph as a newline; the outline
    // writes it as a vertical tab, and a newline only between paragraphs.
    index.get(it.story).push(text.replaceAll('\n', '\v'));
  }
  const whole = stories.map((ps) => ps.join('\n')).join('\n');
  // What the list gave must be what the outline cut: a text of another length,
  // or that doesn't begin with the outline's, isn't one to compare or edit against.
  if (whole.length !== shape.text.length || !letters(whole).startsWith(letters(shape.text.text ?? ''))) fail('TEXT_TRUNCATED');
  return whole;
}

async function openBO(fmt, bytes) {
  const bo = await import('@betteroffice/agents');
  if (fmt === 'docx') return bo.openDocx(bytes, {});
  return bo.openPptx(bytes);
}

// ---- workbooks on @betteroffice/xlsx, page renders on @betteroffice/docx and /pptx ----
// ---- what we own: A1 ranges and the write limits agents enforced ----
const colNumber = (s) => [...s.toUpperCase()].reduce((n, c) => n * 26 + c.charCodeAt(0) - 64, 0) - 1;
function colName(i) { let s = ''; for (let n = i + 1; n; n = Math.floor((n - 1) / 26)) s = String.fromCharCode(65 + (n - 1) % 26) + s; return s; }
function corners(range) {
  const m = /^\$?([A-Z]{1,3})\$?([1-9]\d*)(?::\$?([A-Z]{1,3})\$?([1-9]\d*))?$/i.exec(range);
  if (!m) fail('INVALID_RANGE');
  const start = { row: +m[2] - 1, col: colNumber(m[1]) };
  const end = { row: +(m[4] ?? m[2]) - 1, col: colNumber(m[3] ?? m[1]) };
  if (start.row > end.row || start.col > end.col || end.row >= 1048576 || end.col >= 16384) fail('INVALID_RANGE');
  return { start, end, rows: end.row - start.row + 1, cols: end.col - start.col + 1 };
}
const a1 = (row, col) => `${colName(col)}${row + 1}`;
const plain = (v) => { if (typeof v !== 'string' || /[\u0000-\u0008\u000b\u000c\u000e-\u001f\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/.test(v)) fail('INVALID_ARGUMENT'); };
function scalar(v) {
  if (v === null) return { kind: 'empty' };
  if (typeof v === 'number') { if (!Number.isFinite(v)) fail('INVALID_VALUE'); return { kind: 'number', value: v }; }
  if (typeof v === 'boolean') return { kind: 'bool', value: v };
  plain(v);
  if (v.length > 16000) fail('EDIT_LIMIT');
  return { kind: 'text', value: v };
}
const cellValue = (v) => (!v || v.kind === 'empty' ? null : { kind: v.kind, value: v.value ?? null });

// ---- what we own: opening the workbook (agents' initialize + openXlsx) ----
async function open(bytes) {
  const { initWasm, openWorkbook } = await import('@betteroffice/xlsx');
  const entry = import.meta.resolve('@betteroffice/xlsx');
  await initWasm(await readFile(new URL('./generated/xlsx_wasm_bg.wasm', entry)));
  return openWorkbook(bytes);
}
const ok = (r) => { if (!r.ok) fail(r.failure.code); return r; };
const sheetsOf = (h) => { const i = h.sheetInfo(); return i.sheetNames.map((name, k) => ({ name, id: i.sheetIds[k], index: k })); };
// Sheets are named by their names: the worker never sends agents' sheet:N ids (nothing in
// omni's Go side builds one), so they are not accepted here.
const sheetNamed = (h, name) => sheetsOf(h).find((s) => s.name === name) ?? fail('UNKNOWN_SHEET');

// usedRange and kind of each sheet, as agents' outline gets them.
function outline(h) {
  return sheetsOf(h).map((s) => {
    const x = ok(h.exportStructured({ scope: [{ sheet: s.index }], includeHiddenSheets: true, includeHiddenRows: true, includeHiddenColumns: true, includeDefinedNames: false, maxCells: 1, maxBytes: 64000 })).content.sheets[0];
    return { ...s, kind: x.kind, usedRange: x.usedRange ?? '' };
  });
}

// cells in a range, row-major, read a block of rows at a time (the raw read has
// no page size of its own, so the cap and the truncation flag are ours). One
// call reads about READ_CELLS cells, and a request looks through at most
// SCAN_CELLS cells in all: a used range can reach XFD1048576, and a wide one
// costs about 1.6 µs a cell, so past that it is CELL_LIMIT, not minutes.
const READ_CELLS = 16384;
const SCAN_CELLS = 1 << 22;
let scanned = 0;
function* cellsOf(h, sheet, range) {
  const { start, end, cols } = corners(range);
  const step = Math.max(1, Math.floor(READ_CELLS / cols));
  for (let r = start.row; r <= end.row; r += step) {
    const last = Math.min(end.row, r + step - 1);
    scanned += (last - r + 1) * cols;
    if (scanned > SCAN_CELLS) fail('CELL_LIMIT');
    const rows = ok(h.readCells({ ranges: [{ sheetId: sheet.id, range: { kind: 'a1', a1: `${a1(r, start.col)}:${a1(last, end.col)}` } }] })).ranges[0].cells;
    for (const row of rows) yield* row;
  }
}
function readRange(h, sheetName, range) {
  const sheet = sheetNamed(h, sheetName);
  const found = [];
  let cut = false;
  for (const c of cellsOf(h, sheet, range)) {
    if (found.length >= MAX_LIST) { cut = true; break; }
    found.push({ sheet: sheetName, cell: c.a1, value: cellValue(c.value), formula: c.formula ?? '', text: c.displayText ?? '' });
  }
  found.cut = cut;
  return found;
}

// ---- what we own: the write path (agents' writeXlsx, version check and limits) ----
function write(h, sheetName, range, matrix, kind) {
  // The batch's size is checked before anything in it, as agents' batch() did: the
  // edit as it was given, serialized, must fit in 64000 characters.
  if (JSON.stringify([{ sheet: sheetName, range, [kind]: matrix }]).length > 64e3) fail('EDIT_LIMIT');
  const sheet = sheetNamed(h, sheetName);
  const b = corners(range);
  if (b.rows * b.cols > 1024) fail('RANGE_LIMIT');
  if (!Array.isArray(matrix) || matrix.length !== b.rows || matrix.some((r) => !Array.isArray(r) || r.length !== b.cols)) fail('INVALID_MATRIX');
  extendFormat(h, sheet, b, (r, c) => kind === 'values' && typeof matrix[r - b.start.row][c - b.start.col] === 'string');
  const target = { sheetId: sheet.id, range: { kind: 'a1', a1: range } };
  const step = kind === 'values'
    ? { op: 'setCellValues', target, values: matrix.map((r) => r.map(scalar)) }
    : { op: 'setFormulas', target, formulas: matrix.map((r) => r.map((f) => { plain(f); if (!f.length || f.length > 16000) fail('INVALID_FORMULA'); return f.replace(/^=/, ''); })) };
  return ok(h.applyEdits({ expectVersion: h.version(), source: 'agent', steps: [step] }));
}

// extendFormat gives a header written just to the right of a sheet's header
// row the look of that row: a header written in D1 next to a green header row
// comes out green, not as a plain cell beside it. Only text in the used range's
// first row with no format of its own takes one, from the last used column, and
// not that cell's number format. Numbers written beside a column keep the plain
// look, as they always have: a bold total beside them is not a table's style.
function extendFormat(h, sheet, b, isText) {
  const used = outline(h)[sheet.index].usedRange;
  if (!used) return;
  const span = corners(used);
  if (b.end.col <= span.end.col || span.start.col === span.end.col && span.start.row === span.end.row) return;
  const plainCell = JSON.stringify(h.captureFormat(sheet.index, 'XFD1048576').formats[0]);
  const r = span.start.row;
  if (r < b.start.row || r > b.end.row) return;
  {
    const from = h.captureFormat(sheet.index, a1(r, span.end.col));
    const look = from.formats[0];
    if (!look || JSON.stringify(look) === plainCell) return;
    for (let c = Math.max(b.start.col, span.end.col + 1); c <= b.end.col; c++) {
      if (!isText(r, c)) continue;
      const own = h.captureFormat(sheet.index, a1(r, c)).formats[0];
      if (JSON.stringify(own) !== plainCell) continue;
      h.applyFormat(sheet.index, a1(r, c), { ...from, formats: [{ ...look, numberFormat: own.numberFormat }] });
    }
  }
}

// numberFormat gives every cell of a range a number format, by its pattern: the
// cells keep their values, formulas and the rest of their style. "General" is the
// format a cell has with none. A range takes up to the package's own limit of
// 100000 cells, past which it refuses the whole batch; a protected sheet that
// doesn't allow formatting cells refuses it too (locked-target). It returns how
// many cells' formats changed.
const FORMAT_CELLS = 100000;
function numberFormat(h, sheetName, range, pattern) {
  plain(pattern);
  // Characters, as the worker counts them, not UTF-16 units.
  if (!pattern.length || [...pattern].length > 255) fail('INVALID_FORMAT');
  const sheet = sheetNamed(h, sheetName);
  const b = corners(range);
  if (b.rows * b.cols > FORMAT_CELLS) fail('RANGE_LIMIT');
  const format = /^general$/i.test(pattern) ? 'automatic' : { type: 'custom', pattern };
  const r = ok(h.applyEdits({ expectVersion: h.version(), source: 'agent', steps: [{ op: 'setNumberFormat', target: { sheetId: sheet.id, range: { kind: 'a1', a1: range } }, format }] }));
  return r.receipts[0].changedCells.length;
}

// addSheet adds an empty sheet: after the sheet named after, first, or last. The
// package's documented edits have no step for it, so it goes through the handle's
// raw op list, the one it keeps for structural changes. That op takes a name it has
// already (in any case) or one Excel can't keep as an error with no code, so the
// name is checked here first: omni's side checked its form, and this checks it
// against the workbook's sheets. Sheet-scoped names and print areas follow their
// sheets. A workbook whose structure is protected never gets here: the worker
// refuses it, as the package doesn't.
function addSheet(h, name, after, first) {
  const sheets = sheetsOf(h);
  const fold = (s) => s.normalize('NFC').toLocaleUpperCase('en-US');
  if (sheets.some((s) => fold(s.name) === fold(name))) fail('SHEET_EXISTS');
  const index = first ? 0 : after ? sheetNamed(h, after).index + 1 : sheets.length;
  let r;
  try { r = h.applyOps([{ type: 'addSheet', index, name }]); } catch { fail('INVALID_SHEET_NAME'); }
  if (!r?.applied || !sheetsOf(h).some((s) => s.name === name)) fail(r?.failure?.code ?? 'INVALID_SHEET_NAME');
  return 1;
}

// lines inserts or deletes e.count rows or columns of a sheet from e.index (from
// 1, as the sheet stands when the edit is made). The package moves the cells and
// every formula, name, filter, merge, hyperlink and chart range that points at
// them; what it leaves where it was (rules, comments, drawings, tables) the
// worker moves after the save (rows.go). New rows take the formatting of the row
// above them and new columns that of the column to their left, across the sheet's
// used range, as Excel's insert does. An insert that would push cells past the
// sheet's last row or column is refused, as Excel refuses it.
function lines(h, e) {
  const sheet = sheetNamed(h, e.sheet);
  const cols = e.op.endsWith('_columns');
  const del = e.op.startsWith('delete_');
  const last = cols ? 16384 : 1048576;
  const at = e.index, n = e.count;
  if (!Number.isInteger(at) || !Number.isInteger(n) || at < 1 || n < 1 || at + n - 1 > last) fail('INVALID_RANGE');
  const used = outline(h)[sheet.index].usedRange;
  const span = used ? corners(used) : null;
  if (!del && span) {
    const end = (cols ? span.end.col : span.end.row) + 1;
    if (end >= at && end + n > last) fail('SHEET_FULL');
  }
  const type = (del ? 'delete' : 'insert') + (cols ? 'Cols' : 'Rows');
  const r = h.applyOps([{ type, sheet: sheet.index, at: at - 1, count: n }]);
  if (!r?.applied) fail(r?.failure?.code ?? 'INVALID_RANGE');
  if (!del && at > 1 && span) {
    let from, to, cells;
    if (cols) {
      from = `${a1(span.start.row, at - 2)}:${a1(span.end.row, at - 2)}`;
      to = `${a1(span.start.row, at - 1)}:${a1(span.end.row, at + n - 2)}`;
      cells = n * span.rows;
    } else {
      from = `${a1(at - 2, span.start.col)}:${a1(at - 2, span.end.col)}`;
      to = `${a1(at - 1, span.start.col)}:${a1(at + n - 2, span.end.col)}`;
      cells = n * span.cols;
    }
    if (cells > FORMAT_CELLS) fail('RANGE_LIMIT');
    h.applyFormat(sheet.index, to, h.captureFormat(sheet.index, from));
  }
  return n;
}

// recalculate: one formula per sheet changed and put back makes the sheet write
// every formula's value; the formula comes back whole, as the raw read gives it.
function recalculate(h) {
  let touched = 0;
  for (const s of outline(h)) {
    if (!s.usedRange) continue;
    // Stop at the first formula; cellsOf bounds how far it looks.
    let f = null;
    for (const c of cellsOf(h, s, s.usedRange)) if (c.formula) { f = c; break; }
    if (!f) continue;
    for (const formula of ['=0', '=' + f.formula.replace(/^=/, '')]) write(h, s.name, f.a1, [[formula]], 'formulas');
    touched++;
  }
  return touched;
}

// ---- check: each formula cell as the workbook has it, then IronCalc (unchanged) ----
async function recalcBoth(h, maxCells) {
  const sheets = outline(h).filter((s) => s.kind === 'worksheet' || s.kind == null);
  const all = [];
  let count = 0;
  for (const s of sheets) {
    const cells = [];
    if (s.usedRange) {
      for (const c of cellsOf(h, s, s.usedRange)) {
        if (c.formula == null && (!c.value || c.value.kind === 'empty')) continue;
        cells.push(c);
        if (++count > maxCells) return { tooLarge: true, cellCount: count };
      }
    }
    all.push(cells);
  }
  const ic = await import('@ironcalc/wasm');
  ic.initSync({ module: await readFile(new URL('wasm_bg.wasm', import.meta.resolve('@ironcalc/wasm'))) });
  const m = new ic.Model('workbook', 'en', 'UTC', 'en');
  m.pauseEvaluation();
  sheets.forEach((s, i) => { if (i > 0) m.newSheet(); m.renameSheet(i, s.name); });
  const names = [];
  try { for (let o = 0; o != null;) { const r = h.listDefinedNames({ offset: o, limit: 100 }); names.push(...r.items); o = r.nextOffset; } } catch { /* none */ }
  for (const n of names) { try { m.newDefinedName(n.name, n.scope ?? null, String(n.refersTo).replace(/^=/, '')); } catch { /* disagrees */ } }
  const pos = (a) => { const x = /^([A-Z]+)(\d+)$/.exec(a); return x ? [+x[2], ic.columnNumberFromName(x[1])] : null; };
  all.forEach((cells, i) => {
    for (const c of cells) {
      const p = pos(c.a1);
      if (!p) continue;
      let input;
      if (c.formula != null) input = '=' + String(c.formula).replace(/^=/, '');
      else if (c.value.kind === 'number') input = String(c.value.value);
      else if (c.value.kind === 'bool') input = c.value.value ? 'TRUE' : 'FALSE';
      else if (c.value.kind === 'error') input = String(c.value.value);
      else input = "'" + String(c.value.value ?? '');
      try { m.setUserInput(i, p[0], p[1], input); } catch { /* disagrees */ }
    }
  });
  m.resumeEvaluation();
  m.evaluate();
  const formulas = [];
  all.forEach((cells, i) => {
    const fs = cells.filter((c) => c.formula != null);
    if (!fs.length) return;
    let r0 = Infinity, r1 = 0, c0 = Infinity, c1 = 0;
    for (const c of fs) { const p = pos(c.a1); if (!p) continue; r0 = Math.min(r0, p[0]); r1 = Math.max(r1, p[0]); c0 = Math.min(c0, p[1]); c1 = Math.max(c1, p[1]); }
    if (r1 >= r0) m.updateRangeStyle({ sheet: i, row: r0, column: c0, width: c1 - c0 + 1, height: r1 - r0 + 1 }, 'num_fmt', '0.00000000000000E+00');
    for (const c of fs) {
      const p = pos(c.a1);
      let icv = null;
      if (p) {
        const t = m.getCellType(i, p[0], p[1]);
        const text = m.getFormattedCellValue(i, p[0], p[1]);
        if (t === 1) icv = text === '' ? null : { kind: 'number', value: Number(text) };
        else if (t === 2) icv = { kind: 'text', value: text };
        else if (t === 4) icv = { kind: 'bool', value: text === 'TRUE' };
        else if (t === 16) icv = { kind: 'error', value: text };
      }
      formulas.push({ sheet: sheets[i].name, cell: c.a1, formula: String(c.formula), bo: cellValue(c.value), ic: icv });
    }
  });
  m.free?.();
  return { formulas, cellCount: count };
}

// ---- the operations ----
async function xlsx(req, bytes) {
  const h = await open(bytes);
  const res = {};
  try {
    switch (req.op) {
      case 'read':
        res.sheets = outline(h).map((s) => ({ name: s.name, range: s.usedRange }));
        if (req.sheet && req.range) { res.cells = readRange(h, req.sheet, req.range); if (res.cells.cut) res.truncated = 'cells'; }
        break;
      case 'recalculate':
        res.cells = [];
        for (const c of req.cells ?? []) {
          const found = readRange(h, c.sheet, c.range);
          if (found.cut) res.truncated = 'cells';
          res.cells.push(...found);
        }
        break;
      case 'edit':
        // No anchors to resolve first: a workbook edit names a sheet and a range as
        // the sheet stands when it is made (the worker renumbers a row or column edit
        // through the ones before it, and refuses a cell edit after one), so the
        // edits apply in order.
        res.applied = [];
        for (const e of req.edits ?? []) {
          if (e.op === 'recalculate') res.applied.push({ op: e.op, changes: recalculate(h) });
          else if (e.op === 'set_cells') {
            const r = write(h, e.sheet, e.range, e.formulas ?? e.values, e.formulas ? 'formulas' : 'values');
            res.applied.push({ op: e.op, changes: r.applied ? 1 : 0 });
          } else if (e.op === 'set_number_format') res.applied.push({ op: e.op, changes: numberFormat(h, e.sheet, e.range, e.numberFormat) });
          else if (e.op === 'add_sheet') res.applied.push({ op: e.op, changes: addSheet(h, e.sheet, e.after, e.first) });
          else if (/^(insert|delete)_(rows|columns)$/.test(e.op)) res.applied.push({ op: e.op, changes: lines(h, e) });
          else if (e.op === 'add_chart') res.applied.push({ op: e.op, changes: 1 });
          else fail('UNSUPPORTED');
        }
        // Charts last, from the cells as the batch left them.
        const charts = (req.edits ?? []).filter((e) => e.op === 'add_chart').map((e) => chartData(h, e));
        let saved = h.save();
        if (charts.length) saved = await addCharts(saved, charts);
        await writeFile(`${req.out}/document.xlsx`, saved);
        res.saved = true;
        break;
      case 'save':
        await writeFile(`${req.out}/document.xlsx`, h.save());
        res.saved = true;
        break;
      case 'check':
        Object.assign(res, await recalcBoth(h, req.maxCells || 200000));
        break;
      case 'render':
        fail('UNSUPPORTED_FORMAT');
        break;
      default:
        fail('UNKNOWN_OP');
    }
  } finally {
    h.dispose();
  }
  return res;
}

// ---- a workbook's new chart: parts the package has no edit for ----
// add_chart draws the cells of a range: its first column the categories, each
// other column a series, named by its first row. The chart is a part of its
// own, anchored in the sheet's drawing to the right of the cells the sheet
// uses, and keeps a copy of the values it shows, as Excel does, so a viewer
// that doesn't calculate draws it too. Excel redraws it from the cells.
const SML = 'http://schemas.openxmlformats.org/spreadsheetml/2006/main';
const RELS = 'http://schemas.openxmlformats.org/officeDocument/2006/relationships';
const CHART_TYPES = { column: 'col', bar: 'bar', line: 'line', pie: 'pie' };

function chartData(h, e) {
  const sheet = sheetNamed(h, e.sheet);
  const b = corners(e.range);
  if (b.rows < 2 || b.cols < 2 || b.rows > 1001 || b.cols > 51) fail('INVALID_RANGE');
  const kind = e.chart || 'column';
  if (!CHART_TYPES[kind]) fail('INVALID_ARGUMENT');
  const grid = Array.from({ length: b.rows }, () => new Array(b.cols).fill(null));
  for (const c of cellsOf(h, sheet, e.range)) {
    const m = /^([A-Z]+)(\d+)$/.exec(c.a1);
    if (m) grid[+m[2] - 1 - b.start.row][colNumber(m[1]) - b.start.col] = c;
  }
  const text = (c) => (c ? String(c.displayText ?? c.value?.value ?? '') : '');
  const num = (c) => (c && c.value?.kind === 'number' ? Number(c.value.value) : null);
  const used = outline(h)[sheet.index].usedRange;
  return {
    sheet: e.sheet, b, kind, title: e.text ?? '',
    categories: grid.slice(1).map((r) => text(r[0])),
    series: grid[0].slice(1).map((head, k) => ({ name: text(head), col: b.start.col + k + 1, values: grid.slice(1).map((r) => num(r[k + 1])) })),
    at: Math.max(used ? corners(used).end.col : 0, b.end.col) + 2,
  };
}

function chartXML(c) {
  const sheet = /^[A-Za-z_][A-Za-z0-9_.]*$/.test(c.sheet) ? c.sheet : `'${c.sheet.replaceAll("'", "''")}'`;
  const first = c.b.start.row + 2, last = c.b.end.row + 1;
  const ref = (col, r1, r2) => esc(`${sheet}!$${colName(col)}$${r1}${r2 > r1 ? `:$${colName(col)}$${r2}` : ''}`);
  const strCache = (vals) => `<c:strCache><c:ptCount val="${vals.length}"/>${vals.map((v, i) => `<c:pt idx="${i}"><c:v>${esc(v)}</c:v></c:pt>`).join('')}</c:strCache>`;
  const numCache = (vals) => `<c:numCache><c:formatCode>General</c:formatCode><c:ptCount val="${vals.length}"/>${vals.map((v, i) => (v == null || !Number.isFinite(v) ? '' : `<c:pt idx="${i}"><c:v>${v}</c:v></c:pt>`)).join('')}</c:numCache>`;
  const series = c.series.map((s, i) => `<c:ser><c:idx val="${i}"/><c:order val="${i}"/>` +
    `<c:tx><c:strRef><c:f>${ref(s.col, c.b.start.row + 1, c.b.start.row + 1)}</c:f>${strCache([s.name])}</c:strRef></c:tx>` +
    (c.kind === 'line' ? '<c:marker><c:symbol val="none"/></c:marker>' : '') +
    `<c:cat><c:strRef><c:f>${ref(c.b.start.col, first, last)}</c:f>${strCache(c.categories)}</c:strRef></c:cat>` +
    `<c:val><c:numRef><c:f>${ref(s.col, first, last)}</c:f>${numCache(s.values)}</c:numRef></c:val>` +
    (c.kind === 'line' ? '<c:smooth val="0"/>' : '') + '</c:ser>').join('');
  const axes = '<c:axId val="500000001"/><c:axId val="500000002"/>';
  let plot;
  if (c.kind === 'pie') plot = `<c:pieChart><c:varyColors val="1"/>${series}<c:firstSliceAng val="0"/></c:pieChart>`;
  else if (c.kind === 'line') plot = `<c:lineChart><c:grouping val="standard"/><c:varyColors val="0"/>${series}<c:marker val="1"/>${axes}</c:lineChart>`;
  else plot = `<c:barChart><c:barDir val="${CHART_TYPES[c.kind]}"/><c:grouping val="clustered"/><c:varyColors val="0"/>${series}<c:gapWidth val="150"/>${axes}</c:barChart>`;
  if (c.kind !== 'pie') {
    const [catPos, valPos] = c.kind === 'bar' ? ['l', 'b'] : ['b', 'l'];
    plot += `<c:catAx><c:axId val="500000001"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="${catPos}"/><c:numFmt formatCode="General" sourceLinked="1"/><c:tickLblPos val="nextTo"/><c:crossAx val="500000002"/><c:crosses val="autoZero"/><c:auto val="1"/><c:lblAlgn val="ctr"/><c:lblOffset val="100"/></c:catAx>` +
      `<c:valAx><c:axId val="500000002"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="${valPos}"/><c:majorGridlines/><c:numFmt formatCode="General" sourceLinked="1"/><c:tickLblPos val="nextTo"/><c:crossAx val="500000001"/><c:crosses val="autoZero"/><c:crossBetween val="between"/></c:valAx>`;
  }
  const title = c.title
    ? `<c:title><c:tx><c:rich><a:bodyPr/><a:lstStyle/><a:p><a:r><a:t>${esc(c.title)}</a:t></a:r></a:p></c:rich></c:tx><c:overlay val="0"/></c:title><c:autoTitleDeleted val="0"/>`
    : '<c:autoTitleDeleted val="1"/>';
  const legend = c.series.length > 1 || c.kind === 'pie' ? '<c:legend><c:legendPos val="r"/><c:overlay val="0"/></c:legend>' : '';
  return '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>\n' +
    `<c:chartSpace xmlns:c="${CML}" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="${RELS}"><c:roundedCorners val="0"/>` +
    `<c:chart>${title}<c:plotArea><c:layout/>${plot}</c:plotArea>${legend}<c:plotVisOnly val="1"/><c:dispBlanksAs val="gap"/></c:chart></c:chartSpace>`;
}

// The elements a worksheet may hold after its drawing, which comes before them.
const AFTER_DRAWING = ['legacyDrawing', 'legacyDrawingHF', 'drawingHF', 'picture', 'oleObjects', 'controls', 'webPublishItems', 'tableParts', 'extLst'];
const EMPTY_RELS = '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>\n<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"></Relationships>';

async function addCharts(bytes, charts) {
  const z = await zipOf(bytes);
  const book = await xmlOf(z, 'xl/workbook.xml');
  const bookRels = await relsOf(z, 'xl/workbook.xml');
  let types = await z.file('[Content_Types].xml').async('string');
  const next = (re) => 1 + Math.max(0, ...Object.keys(z.files).map((n) => +(re.exec(n)?.[1] ?? 0)));
  const relsName = (part) => part.replace(/([^/]+)$/, '_rels/$1.rels');
  const addRel = async (part, type, target) => {
    const name = relsName(part);
    let x = (await z.file(name)?.async('string')) ?? EMPTY_RELS;
    const id = 'rId' + (1 + Math.max(0, ...[...x.matchAll(/Id="rId(\d+)"/g)].map((m) => +m[1])));
    x = x.replace('</Relationships>', `<Relationship Id="${id}" Type="${RELS}/${type}" Target="${esc(target)}"/></Relationships>`);
    z.file(name, x, { createFolders: false });
    return id;
  };
  const override = (part, type) => {
    if (!types.includes(`PartName="/${part}"`)) types = types.replace('</Types>', `<Override PartName="/${part}" ContentType="application/vnd.openxmlformats-officedocument.${type}"/></Types>`);
  };
  for (const c of charts) {
    const el = [...book.getElementsByTagNameNS(SML, 'sheet')].find((x) => x.getAttribute('name') === c.sheet) ?? fail('UNKNOWN_SHEET');
    const sheetPart = bookRels.get(el.getAttributeNS(RELS, 'id'))?.target ?? fail('UNKNOWN_SHEET');
    let sheetXml = await z.file(sheetPart).async('string');
    const chartPart = `xl/charts/chart${next(/^xl\/charts\/chart(\d+)\.xml$/)}.xml`;
    z.file(chartPart, chartXML(c), { createFolders: false });
    override(chartPart, 'drawingml.chart+xml');
    // The sheet's drawing, or a new one.
    let drawingPart;
    const has = /<drawing\s+r:id="([^"]+)"\s*\/>/.exec(sheetXml);
    if (has) drawingPart = (await relsOf(z, sheetPart)).get(has[1])?.target;
    if (has && !drawingPart) fail('UNSUPPORTED');
    if (!drawingPart) {
      drawingPart = `xl/drawings/drawing${next(/^xl\/drawings\/drawing(\d+)\.xml$/)}.xml`;
      z.file(drawingPart, '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>\n<xdr:wsDr xmlns:xdr="http://schemas.openxmlformats.org/drawingml/2006/spreadsheetDrawing" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"></xdr:wsDr>', { createFolders: false });
      override(drawingPart, 'drawing+xml');
      const id = await addRel(sheetPart, 'drawing', '../drawings/' + drawingPart.split('/').pop());
      const open = /<worksheet\b[^>]*>/.exec(sheetXml) ?? fail('UNSUPPORTED');
      if (!open[0].includes(`xmlns:r="${RELS}"`)) {
        if (/\sxmlns:r=/.test(open[0])) fail('UNSUPPORTED');
        sheetXml = sheetXml.replace(/<worksheet\b/, `<worksheet xmlns:r="${RELS}"`);
      }
      const before = AFTER_DRAWING.map((t) => sheetXml.search(new RegExp(`<${t}[\\s/>]`))).filter((i) => i >= 0);
      const at = before.length ? Math.min(...before) : sheetXml.lastIndexOf('</worksheet>');
      sheetXml = sheetXml.slice(0, at) + `<drawing r:id="${id}"/>` + sheetXml.slice(at);
      z.file(sheetPart, sheetXml, { createFolders: false });
    }
    const chartRel = await addRel(drawingPart, 'chart', '../charts/' + chartPart.split('/').pop());
    let d = await z.file(drawingPart).async('string');
    if (!d.includes('</xdr:wsDr>')) fail('UNSUPPORTED');
    const id = 1 + Math.max(1, ...[...d.matchAll(/<xdr:cNvPr id="(\d+)"/g)].map((m) => +m[1]));
    const from = `<xdr:from><xdr:col>${c.at}</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>${c.b.start.row}</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from>`;
    const to = `<xdr:to><xdr:col>${c.at + 8}</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>${c.b.start.row + 16}</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to>`;
    const a = 'xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"';
    const frame = `<xdr:twoCellAnchor>${from}${to}<xdr:graphicFrame macro=""><xdr:nvGraphicFramePr><xdr:cNvPr id="${id}" name="Chart ${id - 1}"/><xdr:cNvGraphicFramePr/></xdr:nvGraphicFramePr>` +
      `<xdr:xfrm><a:off ${a} x="0" y="0"/><a:ext ${a} cx="0" cy="0"/></xdr:xfrm><a:graphic ${a}><a:graphicData uri="${CML}"><c:chart xmlns:c="${CML}" xmlns:r="${RELS}" r:id="${chartRel}"/></a:graphicData></a:graphic></xdr:graphicFrame><xdr:clientData/></xdr:twoCellAnchor>`;
    d = d.replace('</xdr:wsDr>', frame + '</xdr:wsDr>');
    z.file(drawingPart, d, { createFolders: false });
  }
  z.file('[Content_Types].xml', types, { createFolders: false });
  return zipBytes(z);
}

// Warning is one of our own sentences about an image. Any other failure (a decoder's
// message can carry the document's bytes or a path) is replaced by a fixed sentence.
class Warning extends Error {}

// How this differs from agents' render, on purpose: agents rendered a fork of the session
// (openDocx + loadState) and laid the document out again for each page, and made a new font
// provider for each slide, counting a deck's slides with a paged outline that could stop with
// TEXT_TRUNCATED or PAGE_LIMIT. Here the session is the one just seeded from the bytes (no
// edit has been made, so a fork is the same document, tracked changes included), the layout
// is done once, one font provider serves the deck, and the slide count is the snapshot's.
// The differential tests compare the PNGs byte for byte, with tracked changes and a slide of
// 150 shapes among the cases.

// ---- docx: lay the whole document out once, paint the pages asked for ----
async function renderDocx(req, bytes) {
  const { createCanvas, loadImage, Path2D } = await import('@napi-rs/canvas');
  const { imageSize } = await import('image-size');
  const { createFontProvider } = await import('@betteroffice/fonts');
  const { createYrsSession } = await import('@betteroffice/docx/yrs');
  const { buildResidentRegionLayoutRequest, computeLayout, getLayoutKernelInputs } = await import('@betteroffice/docx/editor');
  const { createRustMeasureSource } = await import('@betteroffice/docx/layout');
  const { buildRustDisplayList, drawDisplayPage, GlyphCache } = await import('@betteroffice/docx/layout/render');
  const session = await createYrsSession();
  try {
    // A page named must be a whole number from 1 to 100000, as agents' render() checked.
    for (const n of req.pages ?? []) if (!Number.isSafeInteger(n) || n < 1 || n > 1e5) fail('INVALID_ARGUMENT');
    session.seedFromDocx(bytes);
    const document = session.materializeDocx();
    if (!document) fail('UNSUPPORTED');
    const source = createRustMeasureSource({ engine: session, bundled: createFontProvider() });
    const request = buildResidentRegionLayoutRequest(document, 0, {});
    const requirements = JSON.parse(session.layoutFontRequirementsJson(JSON.stringify(request)));
    await source.prepareFontRequirements(requirements);
    const measurement = source.measurementConfigForRequirements(requirements);
    if (!measurement) fail('FONT_UNAVAILABLE');
    const { layout, notesConverged } = computeLayout({ document, pageGap: 0, session, renderEnv: {}, measurement });
    const display = await buildRustDisplayList({ ...getLayoutKernelInputs(layout), layout, fontChains: measurement.fontChains }, session);
    const glyphCache = new GlyphCache({ provider: (font, glyph) => session.outlineGlyphJson(font, glyph), createPath: () => new Path2D() });
    const media = document.package.media;
    const bySource = new Map([...media?.values() ?? []].map((f) => [f.dataUrl, f]));
    const out = { pages: [], pageCount: display.pages.length };
    const want = new Set(req.pages ?? []);
    const max = req.maxPages || 12;
    const order = want.size ? [...want].sort((a, b) => a - b) : null;
    for (let k = 0; out.pages.length < max; k++) {
      const i = order ? order[k] : k + 1;
      if (i === undefined) break;
      // A first page past the end is an error, as agents' renderer made it; a later one ends the run.
      if (i > display.pages.length) { if (!out.pages.length) fail('PAGE_OUT_OF_RANGE'); break; }
      const page = display.pages[i - 1];
      if (!Number.isFinite(page.width) || !Number.isFinite(page.height) || page.width <= 0 || page.height <= 0 || Math.ceil(page.width) * Math.ceil(page.height) > 16e6) fail('PAGE_TOO_LARGE');
      const canvas = createCanvas(Math.ceil(page.width), Math.ceil(page.height));
      const warnings = new Set(['Preview uses BetterOffice layout and bundled substitute fonts; compare with the target Office application when exact fidelity matters.']);
      if (!notesConverged) warnings.add('Footnote pagination did not converge.');
      const prims = [...page.primitives, ...page.header?.primitives ?? [], ...page.footer?.primitives ?? [], ...(page.noteAreas ?? []).flatMap((a) => [...a.separatorPrimitives ?? [], ...a.primitives ?? []])];
      if (prims.some((p) => p.kind === 'glyphRun' && p.glyphs.some((g) => g.id === 0))) warnings.add('Some characters have no glyph in the available fonts. Their preview may show replacement boxes.');
      const images = new Map();
      let decoded = 0;
      await drawDisplayPage(canvas.getContext('2d'), { ...page, background: page.background ?? '#ffffff' }, {
        glyphCache,
        resolveImage: async (id) => {
          if (images.has(id)) return images.get(id);
          const rel = document.package.relationships?.get(id);
          const target = rel?.target.replace(/^\//, '').replace(/^\.\//, '');
          const file = bySource.get(id) ?? media?.get(id) ?? (target ? media?.get(target) ?? media?.get(`word/${target}`) : undefined);
          let image = null;
          try {
            if (!file) throw new Warning('Image unavailable in the embedded document media.');
            if (file.data.byteLength > 16 * 1024 * 1024) throw new Warning('An embedded image exceeds the preview image limits.');
            const size = imageSize(new Uint8Array(file.data));
            const px = size.width * size.height;
            if (!['png', 'jpg', 'gif', 'webp', 'bmp', 'ico'].includes(size.type ?? '')) throw new Warning('An embedded image uses an unsupported encoding; previews support raster images only.');
            if (!Number.isSafeInteger(px) || px <= 0 || px > 16e6 || decoded + px > 64e6) throw new Warning('An embedded image exceeds the preview image limits.');
            decoded += px;
            image = await loadImage(Buffer.from(file.data));
          } catch (e) { warnings.add(e instanceof Warning ? e.message : 'An embedded image could not be decoded.'); }
          images.set(id, image);
          return image;
        },
      });
      out.pages.push(await png(req.out, i, { png: await canvas.encode('png'), width: canvas.width, height: canvas.height, warnings: [...warnings] }));
    }
    return out;
  } finally {
    session.destroy();
  }
}

// ---- pptx: one slide at a time, fonts registered with the canvas and the deck ----
async function paintPptx(handle, page, scale, provider) {
  const { createCanvas, GlobalFonts, loadImage } = await import('@napi-rs/canvas');
  const { imageSize } = await import('image-size');
  const { resolveGlyphFallbackFace } = await import('@betteroffice/fonts');
  const { paintSlide } = await import('@betteroffice/pptx');
  const deck = handle.snapshot();
  const slide = deck.slides[page - 1];
  const warnings = new Set(['Preview uses the presentation engine and bundled substitute fonts.']);
  const faces = new Map([['Arial:false:false', { family: 'Arial', bold: false, italic: false }]]);
  (function collect(shapes) {
    for (const s of shapes) {
      for (const st of s.textStories) for (const p of st.paragraphs) for (const r of p.runs) {
        const f = { family: r.style.fontFamily ?? 'Arial', bold: r.style.bold ?? false, italic: r.style.italic ?? false };
        faces.set(`${f.family}:${f.bold}:${f.italic}`, f);
      }
      collect(s.children);
    }
  })(slide.shapes);
  if (faces.size > 64) fail('FONT_LIMIT');
  const covered = new Set();
  for (const f of faces.values()) {
    let buffer;
    try { buffer = await provider.resolve(f.family, f.bold, f.italic)?.(); } catch { /* last resort */ }
    buffer ??= await provider.resolveLastResort(f.family, f.bold, f.italic, 'powerpoint')();
    const bytes = new Uint8Array(buffer);
    handle.registerFont({ ...f, bytes });
    GlobalFonts.register(Buffer.from(bytes), f.family);
    const cf = resolveGlyphFallbackFace(f.family, f.bold, f.italic, 'powerpoint');
    const cover = provider.resolveGlyphFallback?.(f.family, f.bold, f.italic, 'powerpoint');
    const key = cf && `${cf.file}:${cf.weight === 700}:${f.italic}`;
    if (cover && cf && key && !covered.has(key)) {
      let fb;
      try { fb = new Uint8Array(await cover()); } catch { continue; }
      covered.add(key);
      handle.registerFallbackFont({ family: cf.family, bold: cf.weight === 700, italic: f.italic, bytes: fb });
      GlobalFonts.register(Buffer.from(fb), cf.family);
    }
  }
  const list = handle.layoutSlide(page - 1);
  const width = Math.ceil(list.width * scale);
  const height = Math.ceil(list.height * scale);
  if (![width, height].every((n) => Number.isSafeInteger(n) && n > 0) || width * height > 16e6) fail('PAGE_TOO_LARGE');
  const canvas = createCanvas(width, height);
  const cache = new Map();
  let pixels = 0;
  const resolveImage = async (asset) => {
    if (cache.has(asset)) return cache.get(asset);
    let result = null;
    try {
      const b = handle.mediaBytes(asset);
      if (b.length > 8 * 1024 * 1024) throw new Warning('Image exceeds the 8 MiB preview limit.');
      const info = imageSize(b);
      if (!['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp'].includes(info.type ?? '')) throw new Warning('Image preview supports raster images only.');
      const px = info.width * info.height;
      if (!Number.isSafeInteger(px) || px <= 0 || px > 16e6 || pixels + px > 32e6) throw new Warning('Image exceeds the preview pixel limit.');
      pixels += px;
      result = await loadImage(Buffer.from(b));
    } catch (e) { warnings.add(e instanceof Warning ? e.message : 'Image could not be decoded.'); }
    cache.set(asset, result);
    return result;
  };
  await paintSlide(canvas.getContext('2d'), list, 1, scale, { resolveImage, maxShadowPixels: 0 });
  return { png: new Uint8Array(await canvas.encode('png')), width, height, warnings: [...warnings, 'Shadow effects are omitted in server previews.'] };
}

async function renderPptx(req, bytes) {
  if (bytes.length > 64 * 1024 * 1024) fail('FILE_TOO_LARGE');
  const { initWasm, openPresentation } = await import('@betteroffice/pptx');
  const { createFontProvider } = await import('@betteroffice/fonts');
  await initWasm(await readFile(new URL('./generated/pptx_wasm_bg.wasm', import.meta.resolve('@betteroffice/pptx'))));
  // A slide named must be a whole number from 1 to 100000, as a docx page.
  for (const n of req.pages ?? []) if (!Number.isSafeInteger(n) || n < 1 || n > 1e5) fail('INVALID_ARGUMENT');
  const handle = openPresentation(bytes.slice());
  try {
    const deck = handle.snapshot();
    const px1 = (deck.widthEmu / 12700 * 96 / 72) * (deck.heightEmu / 12700 * 96 / 72);
    const scale = Math.max(0.25, Math.min(3, 150 / 96, Math.sqrt(16e6 / px1) * 0.995));
    const provider = createFontProvider();
    const out = { pages: [], pageCount: deck.slides.length };
    const want = new Set(req.pages ?? []);
    const max = req.maxPages || 12;
    const order = want.size ? [...want].sort((a, b) => a - b) : null;
    for (let k = 0; out.pages.length < max; k++) {
      const i = order ? order[k] : k + 1;
      if (i === undefined) break;
      // As docx: a first slide past the end is an error; a later one ends the run.
      if (i > deck.slides.length) { if (order && !out.pages.length) fail('PAGE_OUT_OF_RANGE'); break; }
      out.pages.push(await png(req.out, i, await paintPptx(handle, i, scale, provider)));
    }
    return out;
  } finally {
    handle.dispose();
  }
}

async function betteroffice(req, bytes) {
  const fmt = req.format;
  // Workbooks and page renders run on the raw packages; the rest is agents.
  if (fmt === 'xlsx') return xlsx(req, bytes);
  if (req.op === 'render' && fmt === 'docx') return renderDocx(req, bytes);
  if (req.op === 'render' && fmt === 'pptx') return renderPptx(req, bytes);
  // A chart's data is changed in the deck's parts before the rest of the batch.
  const input = bytes;
  let charts = null;
  if (req.op === 'edit' && fmt === 'pptx' && (req.edits ?? []).some((e) => e.op === 'set_chart')) {
    charts = await chartEdits(bytes, req.edits);
    bytes = charts.bytes;
  }
  const doc = await openBO(fmt, bytes);
  const out = {};
  try {
    switch (req.op) {
      case 'read':
        if (fmt === 'docx') {
          const paragraphs = [];
          let offset = 0;
          while (offset != null && paragraphs.length < MAX_LIST) {
            const page = doc.list({ offset, limit: 100 });
            for (const p of page.items ?? page.paragraphs ?? []) {
              // A list item's text is its first 120 characters; length is the whole.
              const text = p.length > (p.text ?? '').length ? docxRead(doc, p.ref).text : p.text ?? '';
              paragraphs.push({ ref: p.ref, text, style: p.style ?? '' });
            }
            offset = page.nextOffset;
          }
          out.paragraphs = paragraphs;
          if (offset != null) out.truncated = 'paragraphs';
        } else {
          // A title is for display, and its first 160 characters say what it is.
          const all = slidesOf(doc);
          if (all.cut) out.truncated = 'slides';
          out.slides = all.map((s) => ({ index: s.index, title: (s.title ?? '') + (s.titleTruncated ? '…' : ''), text: s.shapes.map((x) => shapeText(doc, s, x)).filter(Boolean) }));
        }
        break;
      case 'recalculate':
        fail('UNSUPPORTED_FORMAT');
        break;
      case 'render':
        fail('UNSUPPORTED_FORMAT');
        break;
      case 'edit': {
        // Every place is found before any edit is made: the anchors were read off
        // the document as it was, and an earlier edit of the batch moves what an
        // ordinal or a slide number names. Each edit then goes to the place found.
        const edits = resolveBatch(doc, fmt, req.edits ?? []);
        out.applied = new Array(edits.length);
        for (const i of applyOrder(edits)) out.applied[i] = charts?.applied.get(i) ?? await editBO(doc, fmt, edits[i]);
        let saved = await doc.export();
        if (fmt === 'docx' && lookJobs.length) saved = await lookLikeNeighbours(saved);
        if (fmt === 'docx' && trackedInserts.length) saved = await markInsertions(saved);
        if (fmt === 'pptx' && deckLooks.length) saved = await lookLikeOtherSlides(saved);
        if (fmt === 'pptx' && edits.some((e) => e.op === 'add_slide')) saved = await fillNewSlides(input, saved);
        if (added.length) out.added = added;
        await writeFile(`${req.out}/document.${fmt}`, saved);
        out.saved = true;
        break;
      }
      case 'save':
        await writeFile(`${req.out}/document.${fmt}`, await doc.export());
        out.saved = true;
        break;
      case 'check':
        // Opening it is the first check (a workbook's second one is in xlsx()).
        if (fmt === 'pptx') slidesOf(doc);
        else doc.overview();
        break;
      default:
        fail('UNKNOWN_OP');
    }
  } finally {
    doc.close();
  }
  return out;
}

async function png(dir, n, r) {
  const name = `page-${String(n).padStart(4, '0')}.png`;
  await writeFile(`${dir}/${name}`, r.png);
  return { page: n, file: name, width: r.width, height: r.height, warnings: r.warnings ?? [] };
}

// letters is a place's text by its letters and digits alone, as the worker
// compares it (samePlace in anchors.go).
const letters = (s) => [...(s || '')].filter((c) => /[\p{L}\p{N}]/u.test(c)).join('');

// isoNow is the time a tracked change or comment is dated, to the second.
const isoNow = () => new Date().toISOString().replace(/\.\d+Z$/, 'Z');

function hasStory(doc, story) {
  let offset = 0;
  for (let pages = 0; offset != null && pages < 1000; pages++) {
    const o = doc.overview({ offset, limit: 100 });
    if (o.stories.some((s) => s.story === story)) return true;
    offset = o.nextOffset;
  }
  return false;
}

// A batch's edits name their places as the view the worker read showed them:
// p3 is the body's third paragraph, s2 the deck's second slide, before any edit
// of the batch. Found again after an earlier edit, an ordinal or a slide number
// can name a neighbour, and a neighbour with the same text passes the check. So
// resolveBatch finds every place first, on the document as it was opened, and
// names it by what an edit doesn't move: a paragraph's ref, a slide's or a
// shape's id. Each edit is then made at that place, which must still be there
// as it was. One an earlier edit changed or removed is OVERLAPPING_EDITS (the
// view and the engine agreed; the batch's own edits collide), and nothing is
// saved. A place that disagrees with the view is still ANCHOR_MISMATCH.
function resolveBatch(doc, fmt, edits) {
  if (fmt === 'docx') return edits.map((e) => (e.at ? { ...e, target: bodyParagraph(doc, e) } : e));
  if (fmt !== 'pptx') return edits;
  let slides = null;
  return edits.map((e) => {
    // Slide numbers come from the view, anchored or not ("delete-slide s3").
    if (!['replace_text', 'set_text', 'add_slide', 'delete_slide', 'move_slide'].includes(e.op)) return e;
    if (e.op === 'replace_text' && !e.at) return e;
    slides ??= slidesOf(doc);
    return resolveSlides(doc, slides, e);
  });
}

// applyOrder is the order a batch's edits are made in: as given, but for edits
// that add after the same place (paragraphs after one paragraph, slides after
// one slide). Each goes straight after that place, so made as given they would
// end up in reverse; they are made last first, when the first of them comes.
// Where an addition goes depends on its place's ref or id alone, which no edit
// moves, so nothing else in the batch sees the difference.
function applyOrder(edits) {
  const key = (e) => {
    if (e.op === 'insert_paragraph' && e.target) return 'p:' + e.target.ref;
    if (e.op === 'add_slide') return 's:' + (e.afterId ?? '');
    return null;
  };
  const order = [];
  const seen = new Set();
  edits.forEach((e, i) => {
    const k = key(e);
    if (k == null) { order.push(i); return; }
    if (seen.has(k)) return;
    seen.add(k);
    const same = [];
    for (let j = i; j < edits.length; j++) if (key(edits[j]) === k) same.push(j);
    order.push(...same.reverse());
  });
  return order;
}

// bodyParagraph finds the engine's paragraph the worker named, and checks it
// holds the text the worker read there. It names it by ref, which the engine
// keeps for the paragraph whatever is inserted or changed around it.
function bodyParagraph(doc, e) {
  const story = e.story || 'body';
  if (!hasStory(doc, story)) fail('ANCHOR_MISMATCH');
  const page = doc.list({ story, offset: Math.max(0, e.para - 1), limit: 1 });
  const p = page.items.find((x) => x.paragraph === e.para);
  if (!p) fail('ANCHOR_MISMATCH');
  const read = docxRead(doc, p.ref);
  if (letters(read.text) !== letters(e.placeText)) fail('ANCHOR_MISMATCH');
  return { ref: read.ref };
}

// liveParagraph is the paragraph resolveBatch found, as it is now. A replace or
// a comment needs the text the anchor was read from, by its letters as before
// any edit: an earlier edit that changed them leaves a find that may mean
// something else. An insert after it needs only the paragraph. Its revision
// isn't compared: a punctuation change moves it on and leaves the letters.
function liveParagraph(doc, e) {
  let read;
  try {
    read = docxRead(doc, e.target.ref);
  } catch (err) {
    // A paragraph that is no longer there; any other failure is the engine's.
    if (err?.code === 'UNKNOWN_REF') fail('OVERLAPPING_EDITS');
    throw err;
  }
  if (e.op !== 'insert_paragraph' && letters(read.text) !== letters(e.placeText)) fail('OVERLAPPING_EDITS');
  return read;
}

// onceIn is where find is in text, which must be once.
function onceIn(text, find) {
  const at = text.indexOf(find);
  if (at < 0) fail('NOT_FOUND');
  if (text.indexOf(find, at + 1) >= 0) fail('AMBIGUOUS_MATCH');
  return at;
}

// anchoredDocx is an edit scoped to one body paragraph.
async function anchoredDocx(doc, e) {
  const p = liveParagraph(doc, e);
  const author = e.author || 'omni';
  if (e.op === 'replace_text') {
    const start = onceIn(p.text, e.find);
    // A replace that empties a paragraph takes the paragraph out with its
    // text, as deleting a line in Word does, rather than leaving a blank line.
    // A tracked one stays a tracked deletion of the text.
    if (!e.tracked && !(e.replace ?? '') && !letters(p.text.slice(0, start) + p.text.slice(start + e.find.length))) {
      await removeParagraph(doc, p);
      return { op: e.op, changes: 1 };
    }
    const prop = doc.propose({ author, edits: [{ ref: p.ref, revision: p.revision, oldText: e.find, newText: e.replace ?? '', start }] });
    const r = await doc.accept(prop.id, e.tracked ? { tracked: true, date: isoNow() } : undefined);
    return { op: e.op, changes: r.changes };
  }
  if (e.op === 'insert_paragraph') {
    const version = doc.overview({ limit: 1 }).version;
    // A line a paragraph, each marked for lookLikeNeighbours to give it the
    // look of the paragraph it is like once the document is saved.
    const paras = (e.text ?? '').split(/\r?\n/).map((line) => {
      lookJobs.push({ like: e.likeText != null && e.likeIndex ? { text: e.likeText, index: e.likeIndex } : null, style: e.style || '' });
      let text = lookMark(lookJobs.length - 1) + line.replace(/\t/g, TAB);
      if (e.tracked) {
        trackedInserts.push({ author: e.author || 'omni', date: isoNow() });
        text = insMark(trackedInserts.length - 1) + text;
      }
      // The style is given once the document is saved too: the engine
      // refuses some of a document's own styles, such as a list's.
      return { text };
    });
    await doc.edit({ version, edits: [{ op: 'insert_paragraphs', after: p.ref, paragraphs: paras, runFormat: 'anchor' }] });
    return { op: e.op, changes: paras.length };
  }
  if (e.op === 'delete_paragraph') {
    await removeParagraph(doc, p);
    return { op: e.op, changes: 1 };
  }
  if (e.op === 'add_comment') {
    const start = onceIn(p.text, e.find);
    let match = null;
    let cursor;
    for (let pages = 0; !match && pages < 1000; pages++) {
      const g = doc.grep({ query: e.find, caseSensitive: true, story: p.story, limit: 100, ...(cursor ? { cursor } : {}) });
      match = g.matches.find((m) => m.ref === p.ref && m.start === start) ?? null;
      if (!g.nextCursor) break;
      cursor = g.nextCursor;
    }
    if (!match) fail('ANCHOR_MISMATCH');
    const version = doc.overview({ limit: 1 }).version;
    await doc.edit({ version, edits: [{ op: 'add_comment', match: match.match, author, text: e.text ?? '', date: isoNow() }] });
    return { op: e.op, changes: 1 };
  }
  fail('UNSUPPORTED');
}

// removeParagraph deletes a body paragraph. A table cell's only paragraph
// can't go (a cell must hold one), so its text is emptied instead.
async function removeParagraph(doc, p) {
  const version = doc.overview({ limit: 1 }).version;
  try {
    await doc.edit({ version, edits: [{ op: 'delete_paragraph', paragraph: p.ref }] });
  } catch (err) {
    if (!p.text) throw err;
    const prop = doc.propose({ author: 'omni', edits: [{ ref: p.ref, revision: p.revision, oldText: p.text, newText: '', start: 0 }] });
    await doc.accept(prop.id);
  }
}

// resolveSlides names a deck edit's slides by id, and an anchored replace's
// shape, on the deck as it was opened: slideId is the slide the edit is on,
// afterId the one it goes after (none: first), shapeId the shape it changes.
function resolveSlides(doc, slides, e) {
  const at = (n) => { if (!(n >= 1 && n <= slides.length)) fail('SLIDE_OUT_OF_RANGE'); return slides[n - 1]; };
  const r = { ...e };
  if (e.op === 'replace_text' || e.op === 'set_text') {
    const slide = at(e.slide);
    const whole = new Map();
    const textOf = (x) => { if (!whole.has(x)) whole.set(x, shapeText(doc, slide, x)); return whole.get(x); };
    let shapes;
    if (e.shape !== undefined && e.shape !== '' || e.placeText) {
      // By name first: only the shapes of that name have their text read whole.
      shapes = slide.shapes.filter((x) => x.name === e.shape).filter((x) => letters(textOf(x)) === letters(e.placeText));
      if (shapes.length !== 1) fail('ANCHOR_MISMATCH');
    } else {
      shapes = slide.shapes.filter((x) => textOf(x).includes(e.find));
    }
    if (!shapes.length) fail('NOT_FOUND');
    if (shapes.length > 1) fail('AMBIGUOUS_MATCH');
    if (e.op === 'replace_text') onceIn(textOf(shapes[0]), e.find);
    r.slideId = slide.id;
    r.shapeId = shapes[0].id;
    r.shapeText = textOf(shapes[0]);
  } else if (e.op === 'add_slide') {
    const to = e.to ?? 0;
    if (!(to >= 0 && to <= slides.length)) fail('SLIDE_OUT_OF_RANGE');
    if (to > 0) r.afterId = slides[to - 1].id;
    if (e.layout) r.layout = layoutId(doc, e.layout);
    else if (to > 0 && slides[to - 1].layoutId) r.layout = slides[to - 1].layoutId;
  } else {
    r.slideId = at(e.slide).id;
    if (e.op === 'move_slide' && e.to) r.afterId = at(e.to).id;
  }
  return r;
}

// slideEdit is a deck edit made at the slides and shape resolveSlides found,
// where they are now.
function slideEdit(doc, e) {
  const slides = slidesOf(doc);
  const version = doc.outline({ limit: 1 }).version;
  // A slide an earlier edit of the batch deleted can't be edited, moved or added after.
  const live = (id) => slides.find((s) => s.id === id) ?? fail('OVERLAPPING_EDITS');
  let edit;
  if (e.op === 'replace_text' || e.op === 'set_text') {
    const slide = live(e.slideId);
    const shape = slide.shapes.find((x) => x.id === e.shapeId) ?? fail('OVERLAPPING_EDITS');
    // The shape holds the text it held when the anchor was read, or an earlier
    // edit changed it. Before any edit, it is the text resolveSlides read.
    const text = editedDecks.has(doc) ? shapeText(doc, slide, shape) : e.shapeText;
    if (letters(text) !== letters(e.shapeText)) fail('OVERLAPPING_EDITS');
    if (e.op === 'set_text') {
      // A line a paragraph, each taking the shape's own formatting; the first
      // marked for lookLikeOtherSlides (an empty placeholder has none of its own).
      deckLooks.push({ empty: !letters(text) });
      const lines = (e.text ?? '').split('\n');
      lines[0] = deckMark(deckLooks.length - 1) + lines[0];
      edit = { op: 'set_paragraphs', slide: slide.id, shape: shape.id, paragraphs: lines.map((t) => ({ runs: [{ text: t }] })) };
    } else {
      onceIn(text, e.find);
      edit = { op: 'find_replace', query: e.find, replacement: e.replace ?? '', caseSensitive: true, slide: slide.id, shape: shape.id };
    }
  } else if (e.op === 'add_slide') {
    edit = { op: 'add_slide', index: e.afterId ? slides.indexOf(live(e.afterId)) + 2 : 1 };
    if (e.layout) edit.layout = e.layout;
  } else if (e.op === 'delete_slide') {
    edit = { op: 'delete_slide', slide: live(e.slideId).id };
  } else {
    const slide = live(e.slideId);
    edit = e.afterId ? { op: 'move_slide', slide: slide.id, after: live(e.afterId).id } : { op: 'move_slide', slide: slide.id, index: 1 };
  }
  const r = doc.edit({ version, edits: [edit] });
  deckEdited(doc);
  const changes = pptxChanges(r, edit);
  // The text was found once, and a replace that changed more than one place
  // isn't the edit that was asked for. Nothing is saved when this fails.
  if (edit.op === 'find_replace' && changes !== 1) fail('AMBIGUOUS_MATCH');
  return { op: e.op, changes };
}

// deckEdited notes that a deck has changed since its places were resolved: its
// paragraphs are listed again, and a shape's text read again, for the next edit.
const editedDecks = new WeakSet();
function deckEdited(doc) {
  editedDecks.add(doc);
  paragraphsOfDeck.delete(doc);
}

// pptxChanges is what a deck edit changed. A batch says applied: true even when
// a find_replace found nothing, so that edit's hits are counted, and none is
// a text that isn't there.
function pptxChanges(r, edit) {
  if (edit.op === 'find_replace') {
    const hits = Number(r.results?.[0]?.replacements) || 0;
    if (!hits) fail('NOT_FOUND');
    return hits;
  }
  return r.applied ? 1 : 0;
}

async function editBO(doc, fmt, e) {
  if (fmt === 'docx' && e.target) return anchoredDocx(doc, e);
  if (fmt === 'pptx' && (e.slideId || e.op === 'add_slide' || e.op === 'move_slide')) return slideEdit(doc, e);
  if (fmt === 'docx') {
    if (e.op === 'replace_text') {
      const hits = doc.grep({ query: e.find, caseSensitive: true, limit: 1 }).matches;
      if (!hits.length) fail('NOT_FOUND');
      const p = doc.propose({ author: 'omni', edits: [{ match: hits[0].match, newText: e.replace }] });
      const r = await doc.accept(p.id, e.tracked ? { tracked: true, date: isoNow() } : undefined);
      return { op: e.op, changes: r.changes };
    }
    if (e.op === 'insert_paragraph') {
      // A tracked insertion is made only at an anchor (anchoredDocx).
      if (e.tracked) fail('UNSUPPORTED');
      const hits = doc.grep({ query: e.after, caseSensitive: true, limit: 1 }).matches;
      if (!hits.length) fail('NOT_FOUND');
      const version = doc.overview().version;
      await doc.edit({ version, edits: [{ op: 'insert_paragraphs', after: hits[0].ref, paragraphs: [{ text: e.text, ...(e.style ? { style: e.style } : {}) }], runFormat: 'anchor' }] });
      return { op: e.op, changes: 1 };
    }
  }
  if (fmt === 'pptx' && e.op === 'replace_text') {
    // Not anchored: every place in the deck that holds the text.
    const edit = { op: 'find_replace', query: e.find, replacement: e.replace, caseSensitive: true };
    const r = doc.edit({ version: doc.outline({ limit: 1 }).version, edits: [edit] });
    deckEdited(doc);
    return { op: e.op, changes: pptxChanges(r, edit) };
  }
  fail('UNSUPPORTED');
}

// ---- what we own: edits the packages can't make, on the package's own parts ----
// The packages can't make an inserted paragraph a tracked change, give a new
// slide its layout's placeholders, or change a chart's data. These edits do,
// in the parts themselves: jszip and @xmldom/xmldom are the packages' own
// dependencies, pinned with them in the engine's bundle.
async function zipOf(bytes) {
  const { default: JSZip } = await import('jszip');
  return JSZip.loadAsync(bytes);
}
const zipBytes = (z) => z.generateAsync({ type: 'uint8array', compression: 'DEFLATE' });
async function xmlOf(z, name) {
  const f = z.file(name);
  if (!f) return null;
  const { DOMParser } = await import('@xmldom/xmldom');
  return new DOMParser({ onError: () => fail('INVALID_XML') }).parseFromString(await f.async('string'), 'text/xml');
}
async function xmlText(doc) {
  const { XMLSerializer } = await import('@xmldom/xmldom');
  return new XMLSerializer().serializeToString(doc);
}
const esc = (v) => String(v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
// relsOf is a part's relationships by id, each with its target resolved against
// the part's folder.
async function relsOf(z, part) {
  const dir = part.slice(0, part.lastIndexOf('/') + 1);
  const doc = await xmlOf(z, `${dir}_rels/${part.slice(dir.length)}.rels`);
  const out = new Map();
  if (!doc) return out;
  for (const r of [...doc.getElementsByTagName('Relationship')]) {
    const external = /^external$/i.test(r.getAttribute('TargetMode') || '');
    const t = r.getAttribute('Target') || '';
    let target = t;
    if (!external) {
      const kept = [];
      for (const x of (t.startsWith('/') ? t.slice(1) : dir + t).split('/')) {
        if (x === '..') kept.pop();
        else if (x !== '.') kept.push(x);
      }
      target = kept.join('/');
    }
    out.set(r.getAttribute('Id'), { type: (r.getAttribute('Type') || '').split('/').pop(), target, external });
  }
  return out;
}

// A tracked insertion: the paragraph goes in with a marker the packages keep
// as text, and once the document is saved, the marked paragraph's runs and its
// mark are wrapped as an insertion by its author. Rejecting it removes the
// paragraph whole. The marker is two private-use characters around a number;
// the worker refuses those characters in any edit's text.
const trackedInserts = [];
const insMark = (k) => `${k}`;
async function markInsertions(bytes) {
  const z = await zipOf(bytes);
  const name = 'word/document.xml';
  let s = await z.file(name).async('string');
  let id = 0;
  for (const n of Object.keys(z.files)) {
    if (!/^word\/[^/]+\.xml$/.test(n)) continue;
    for (const m of (await z.file(n).async('string')).matchAll(/w:id="(\d+)"/g)) id = Math.max(id, +m[1]);
  }
  for (const [k, t] of trackedInserts.entries()) {
    const at = s.indexOf(insMark(k));
    if (at < 0 || s.indexOf(insMark(k), at + 1) >= 0) fail('ENGINE_FAILED');
    let start = -1;
    for (const m of s.slice(0, at).matchAll(/<w:p[\s>]/g)) start = m.index;
    const end = s.indexOf('</w:p>', at) + '</w:p>'.length;
    if (start < 0 || end < at) fail('ENGINE_FAILED');
    const sign = () => `w:id="${++id}" w:author="${esc(t.author)}" w:date="${t.date}"`;
    let p = s.slice(start, end).replace(insMark(k), '');
    p = p.replace(/<w:r[\s>][\s\S]*?<\/w:r>/g, (r) => `<w:ins ${sign()}>${r}</w:ins>`);
    const mark = `<w:ins ${sign()}/>`;
    const ppr = /<w:pPr\/>|<w:pPr>[\s\S]*?<\/w:pPr>/.exec(p);
    if (!ppr) {
      p = p.replace(/^<w:p(\s[^>]*)?>/, (open) => `${open}<w:pPr><w:rPr>${mark}</w:rPr></w:pPr>`);
    } else {
      let q = ppr[0] === '<w:pPr/>' ? '<w:pPr></w:pPr>' : ppr[0];
      if (q.includes('<w:rPr/>')) q = q.replace('<w:rPr/>', `<w:rPr>${mark}</w:rPr>`);
      else if (q.includes('<w:rPr>')) q = q.replace('<w:rPr>', `<w:rPr>${mark}`);
      else q = q.replace('</w:pPr>', `<w:rPr>${mark}</w:rPr></w:pPr>`);
      p = p.slice(0, ppr.index) + q + p.slice(ppr.index + ppr[0].length);
    }
    s = s.slice(0, start) + p + s.slice(end);
  }
  z.file(name, s, { createFolders: false });
  return zipBytes(z);
}

// An inserted paragraph looks like its neighbours, as one typed into Word
// does: the package gives it a style and, at most, the anchor's run format, so
// a bullet added under a list's items comes out with no bullet, and text in a
// list whose look is direct formatting (a font, a colour) comes out plain. Once
// the document is saved, each new paragraph, marked as lookMark, takes the
// paragraph properties (its list, indents, spacing) and the run format of the
// paragraph it is like:
//   - the one the edit named with "like";
//   - with a style, the nearest paragraph of that style, a list item first;
//   - with neither, the paragraph it was inserted after, as before;
//   - and for text typed as a bullet ("• ", "- "), the nearest list item when
//     that paragraph isn't one. The typed bullet is dropped once the paragraph
//     is a list item: the list draws its own.
// A list can also be typed: TextEdit, and people, write a bullet as characters
// ("\t•\t") with no list behind it. Beside one of those, or like one, the new
// paragraph starts with the same characters; told only "Saved", a model that
// lost them spent a turn finding out why. Typed numbers are left alone, as
// copying one would repeat it.
const lookJobs = [];
// The mark carries a number drawn for this run, so text a document already holds
// can't pass for one: its paragraph would be restyled, and read back as new.
const lookKey = `\uE000L${globalThis.crypto.randomUUID()}.`;
const lookMark = (k) => `${lookKey}${k}\uE001`;
const LOOK = new RegExp(`${lookKey.replace('.', '\\.')}(\\d+)\uE001`);
// TAB stands for a tab until the document is saved: the package refuses one in a
// new paragraph's text, though not in a replacement's.
const TAB = '\uE000T\uE001';
const BULLET = /^[ \t]*(?:[•◦▪‣●○■□➢►]\s*|[-*–]\s+)/;

// spanEnd is where the element that starts at i, of the given tag, ends,
// counting elements of the same tag nested inside it.
function spanEnd(s, i, tag) {
  const re = new RegExp(`<${tag}(?=[\\s/>])[^>]*?(/?)>|</${tag}>`, 'g');
  re.lastIndex = i;
  let depth = 0;
  for (let m; (m = re.exec(s));) {
    if (m[0].startsWith('</')) depth--;
    else if (!m[1]) depth++;
    if (depth === 0) return re.lastIndex;
  }
  fail('ENGINE_FAILED');
}

// paragraphsOf lists a document part's paragraphs in the order they start,
// each with its span and whether it holds another (a text box's).
function paragraphsOf(s) {
  const out = [];
  for (const m of s.matchAll(/<w:p(?=[\s/>])/g)) out.push({ start: m.index, end: spanEnd(s, m.index, 'w:p') });
  for (const p of out) p.leaf = !out.some((q) => q !== p && q.start > p.start && q.start < p.end);
  return out;
}

const pPrOf = (x) => {
  const m = /^<w:p(?:\s[^>]*)?>/.exec(x);
  if (!m || x.endsWith('/>') && x.length === m[0].length) return null;
  const at = m[0].length;
  if (!x.startsWith('<w:pPr', at)) return null;
  return { start: at, end: spanEnd(x, at, 'w:pPr') };
};
// unesc is XML text as a person reads it, each reference decoded once.
const NAMED = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'" };
const unesc = (s) => s.replace(/&(?:#x([0-9a-fA-F]+)|#(\d+)|(amp|lt|gt|quot|apos));/g, (whole, hex, dec, name) => {
  if (name) return NAMED[name];
  const n = hex ? parseInt(hex, 16) : parseInt(dec, 10);
  return n <= 0x10ffff ? String.fromCodePoint(n) : whole;
});
// textOfPara is a paragraph's text, decoded: "like" is matched against the text
// the worker read, where "&amp;" is "&".
const textOfPara = (x) => unesc([...x.matchAll(/<w:t(?:\s[^>]*)?>([^<]*)<\/w:t>/g)].map((m) => m[1]).join(''));
// tidy drops what a copied property shouldn't carry: section breaks, and
// tracked changes and their history, which belong to the paragraph they were on.
const tidy = (x) => x
  .replace(/<w:sectPr[\s>][\s\S]*?<\/w:sectPr>|<w:sectPr\/>/g, '')
  .replace(/<w:(pPrChange|rPrChange)[\s>][\s\S]*?<\/w:\1>/g, '')
  .replace(/<w:(ins|del|moveFrom|moveTo)(\s[^>]*)?\/>/g, '');

// shownRuns is a paragraph's text as the view shows it, tabs and all, in
// stretches of one run format each.
const shownRuns = (x) => {
  const r = pPrOf(x);
  const body = (r ? x.slice(r.end) : x).replace(/<w:(del|moveFrom)[\s>][\s\S]*?<\/w:\1>/g, '');
  const out = [];
  for (const [run] of body.matchAll(/<w:r(?=[\s>])[\s\S]*?<\/w:r>/g)) {
    const text = unesc([...run.matchAll(/<w:t(?:\s[^>]*)?>([^<]*)<\/w:t>|<w:tab\/>/g)].map((m) => m[1] ?? '\t').join(''));
    if (!text) continue;
    const rPr = tidy(/^<w:r(?:\s[^>]*)?>(<w:rPr>[\s\S]*?<\/w:rPr>|<w:rPr\/>)?/.exec(run)[1] ?? '');
    if (out.length && out.at(-1).rPr === rPr) out.at(-1).text += text;
    else out.push({ text, rPr });
  }
  return out;
};
const shownText = (x) => shownRuns(x).map((r) => r.text).join('');

// dressed is text in the run formats of the runs it is like. A line that changes
// format once, at a mark such as " (" or ": ", is a pattern a person sees ("Shop
// manager, Green Door (2021 to now)", the title bold and the dates plain), so
// text with that mark once changes there too. Any other takes the first format.
const MARK_MAX = 32;
function dressed(text, runs) {
  if (runs.length === 2) {
    const [a, b] = runs;
    // Only the end is looked at: a mark is short, and a search for the end of a
    // long line of punctuation starts again at each character of it.
    const tail = /[^\p{L}\p{N}]*$/u.exec(a.text.slice(-MARK_MAX))[0];
    const mark = tail + /^[^\p{L}\p{N}]*/u.exec(b.text)[0];
    const at = text.indexOf(mark);
    if (tail.length < MARK_MAX && mark.trim() && at > 0 && text.indexOf(mark, at + 1) < 0) {
      const cut = at + tail.length;
      return [{ text: text.slice(0, cut), rPr: a.rPr }, { text: text.slice(cut), rPr: b.rPr }].filter((r) => r.text);
    }
  }
  return [{ text, rPr: runs[0]?.rPr ?? '' }];
}

async function lookLikeNeighbours(bytes) {
  // The tests' stand-in for the package saves JSON, which has no parts: only
  // the marks come out, so its text is what was asked for.
  if (bytes[0] !== 0x50 || bytes[1] !== 0x4b) {
    const text = new TextDecoder().decode(bytes).replaceAll(TAB, '\\t').replace(/(?:\uE000|\\u[eE]000)L[-\da-f]+\.\d+(?:\uE001|\\u[eE]001)/g, '');
    return new TextEncoder().encode(text);
  }
  const z = await zipOf(bytes);
  const name = 'word/document.xml';
  let s = await z.file(name).async('string');
  const styles = (await z.file('word/styles.xml')?.async('string')) ?? '';
  const styleLists = new Set([...styles.matchAll(/<w:style\b[^>]*w:styleId="([^"]+)"[^>]*>([\s\S]*?)<\/w:style>/g)].filter((m) => m[2].includes('<w:numPr>')).map((m) => m[1]));
  const paras = paragraphsOf(s);
  const xml = (p) => p.bare ?? s.slice(p.start, p.end);
  const styleOf = (x) => { const r = pPrOf(x); return r ? /<w:pStyle w:val="([^"]*)"/.exec(x.slice(r.start, r.end))?.[1] ?? '' : ''; };
  // A heading's outline level, from its own properties or its style's; a
  // title is above every heading. Null for a paragraph that isn't one.
  const headingStyles = new Map([...styles.matchAll(/<w:style\b[^>]*w:styleId="([^"]+)"[^>]*>([\s\S]*?)<\/w:style>/g)].flatMap((m) => {
    const lvl = /<w:outlineLvl w:val="(\d+)"/.exec(m[2]);
    if (lvl) return [[m[1], +lvl[1]]];
    const name = /<w:name w:val="([^"]*)"/.exec(m[2])?.[1]?.toLowerCase() ?? '';
    if (name === 'title') return [[m[1], -1]];
    const h = /^heading (\d)$/.exec(name);
    return h ? [[m[1], +h[1] - 1]] : [];
  }));
  const headingLevel = (x) => {
    const r = pPrOf(x);
    const own = r ? /<w:outlineLvl w:val="(\d+)"/.exec(x.slice(r.start, r.end)) : null;
    if (own && +own[1] < 9) return +own[1];
    return headingStyles.get(styleOf(x)) ?? null;
  };
  const isList = (x) => { const r = pPrOf(x); return !!r && (x.slice(r.start, r.end).includes('<w:numPr>') || styleLists.has(styleOf(x))); };
  // typed is the bullet a paragraph starts with as characters, when no list draws it.
  const typed = (x) => (isList(x) ? '' : BULLET.exec(shownText(x))?.[0] ?? '');
  const marked = new Map();
  for (const p of paras) {
    const m = LOOK.exec(xml(p));
    if (m && p.leaf) marked.set(p, +m[1]);
  }
  const old = paras.filter((p) => p.leaf && !marked.has(p));
  // nearest is the old paragraph closest to p that passes test, before it
  // first. Distance counts old paragraphs only, so lines inserted together
  // find the same one.
  const nearest = (p, test) => {
    const k = old.findIndex((q) => q.start > p.start);
    const at = k < 0 ? old.length : k;
    for (let d = 0; d < old.length; d++) {
      for (const q of [old[at - 1 - d], old[at + d]]) if (q && test(xml(q))) return q;
    }
    return null;
  };
  const edits = [];
  const bulletLook = new Map();
  for (const [p, k] of [...marked].sort((a, b) => a[0].start - b[0].start)) {
    const job = lookJobs[k];
    const x = xml(p);
    const text = textOfPara(x).replaceAll(TAB, '\t').replace(/\uE000[^\uE001]*\uE001/g, '');
    let donor = null;
    if (job.like) {
      // The paragraph named, found by its text, the one nearest its place in the view.
      const want = letters(job.like.text);
      const hits = old.filter((q) => letters(textOfPara(xml(q))) === want);
      const index = (q) => paras.filter((r) => !marked.has(r) && r.start < q.start).length + 1;
      donor = hits.sort((a, b) => Math.abs(index(a) - job.like.index) - Math.abs(index(b) - job.like.index))[0] ?? null;
      // Saved without the look it was asked for, it would be reported as done.
      if (!donor) fail('LIKE_GONE');
    } else if (job.style) {
      donor = nearest(p, (y) => styleOf(y) === job.style && isList(y)) ?? nearest(p, (y) => styleOf(y) === job.style);
      // No paragraph has the style yet: the style alone, in its own font.
      if (!donor) donor = { bare: `<w:p><w:pPr><w:pStyle w:val="${esc(job.style)}"/></w:pPr><w:r><w:t>x</w:t></w:r></w:p>` };
    } else {
      const i = paras.indexOf(p);
      for (let j = i - 1; j >= 0 && !donor; j--) if (paras[j].leaf && !marked.has(paras[j])) donor = paras[j];
      // After a heading, the lines are the start of its section, not more
      // headings: each takes the look of the paragraph in that place of the
      // section as it was, the first a sub-heading if the section opens with
      // one, the rest its items, as a person copying the block below would.
      const level = donor ? headingLevel(xml(donor)) : null;
      if (level != null) {
        let j = 0;
        for (let k = i - 1; k >= 0 && paras[k] !== donor; k--) if (marked.has(paras[k])) j++;
        const section = [];
        for (const q of old.filter((q) => q.start > donor.start)) {
          const l = headingLevel(xml(q));
          if (l != null && l <= level) break;
          section.push(q);
        }
        if (section.length) donor = section[Math.min(j, section.length - 1)];
      }
    }
    const bullet = BULLET.test(text);
    if (bullet && !job.like && !job.style && !(donor && (isList(xml(donor)) || typed(xml(donor))))) donor = nearest(p, (y) => isList(y) || typed(y)) ?? donor;
    // Typed bullets in one insert are one list: they all look like the first,
    // not like whichever paragraphs follow in the section.
    if (bullet && !job.like && !job.style) {
      const before = paras[paras.indexOf(p) - 1];
      if (bulletLook.has(before)) donor = bulletLook.get(before);
      bulletLook.set(p, donor);
    }
    // The donor's XML now: rewriting a paragraph before it moves its span.
    const d = donor ? xml(donor) : null;
    // A style is asked for its look alone, not for the bullet typed in whichever
    // paragraph has it.
    const lead = d && !job.style ? typed(d) : '';
    // An item's own bullet, or the tab before it, isn't written twice.
    edits.push({ p, d, lead, item: !!d && (isList(d) || !!lead) });
  }
  // Rewritten from the last, so the spans before each stay where they are.
  for (const { p, d, lead, item } of edits.sort((a, b) => b.p.start - a.p.start)) {
    let x = xml(p);
    if (d) {
      const dp = pPrOf(d);
      const pPr = dp ? tidy(d.slice(dp.start, dp.end)) : '';
      const own = pPrOf(x);
      x = own ? x.slice(0, own.start) + pPr + x.slice(own.end) : x.replace(/^<w:p(?:\s[^>]*)?>/, (open) => open + pPr);
    }
    // The tracked mark, when there is one, comes first and stays for markInsertions.
    x = x.replace(/<w:r(?:\s[^>]*)?>(<w:rPr>(?:(?!<\/w:rPr>)[\s\S])*<\/w:rPr>|<w:rPr\/>)?<w:t(?:\s[^>]*)?>((?:\uE000\d+\uE001)?)\uE000L[-\da-f]+\.\d+\uE001([^<]*)<\/w:t><\/w:r>/, (_, own, ins, rest) => {
      let t = unesc(rest).replaceAll(TAB, '\t');
      if (item) t = t.replace(BULLET, '').replace(/^\t+/, '');
      let out = [{ text: t, rPr: own ?? '' }];
      if (d) {
        const runs = shownRuns(d);
        // The bullet keeps its own format, and the words after it theirs.
        const bulletRPr = runs[0]?.rPr ?? '';
        for (let n = lead.length; n > 0 && runs.length;) {
          const cut = Math.min(n, runs[0].text.length);
          runs[0].text = runs[0].text.slice(cut);
          n -= cut;
          if (!runs[0].text) runs.shift();
        }
        out = dressed(t, runs.length ? runs : [{ text: '', rPr: bulletRPr }]);
        if (lead) out.unshift({ text: lead, rPr: bulletRPr });
      }
      return out.map((r, i) => `<w:r>${r.rPr}<w:t xml:space="preserve">${i ? '' : ins}${esc(r.text).replaceAll('\t', '</w:t><w:tab/><w:t xml:space="preserve">')}</w:t></w:r>`).join('').replaceAll('<w:t xml:space="preserve"></w:t>', '');
    });
    s = s.slice(0, p.start) + x + s.slice(p.end);
  }
  if (s.includes(lookKey)) fail('ENGINE_FAILED');
  // The new paragraphs' anchors, as the view numbers them: every paragraph in
  // the order it starts. Alternate content holds paragraphs the view counts
  // once, so a document with any isn't numbered here.
  if (!s.includes('<mc:AlternateContent')) {
    const n = [...marked.keys()].map((p) => paras.indexOf(p) + 1).sort((a, b) => a - b);
    // Each with how it starts, as saved: a new paragraph can be more or less than
    // the words given (a bullet added, or left for the list to draw).
    const now = paragraphsOf(s);
    for (const i of n) added.push({ at: `p${i}`, text: [...shownText(s.slice(now[i - 1].start, now[i - 1].end)).replace(/\uE000[^\uE001]*\uE001/g, '')].slice(0, 80).join('') });
  }
  z.file(name, s, { createFolders: false });
  return zipBytes(z);
}

// layoutId is the id the package names a layout by, from the name PowerPoint
// shows it under.
function layoutId(doc, name) {
  let offset = 0;
  for (let pages = 0; offset != null && pages < 100; pages++) {
    const o = doc.outline({ limit: 1, layoutOffset: offset });
    const hit = (o.layouts ?? []).find((l) => l.name === name || l.id === name);
    if (hit) return hit.id;
    offset = o.nextLayoutOffset;
  }
  fail('UNKNOWN_LAYOUT');
}

const PML = 'http://schemas.openxmlformats.org/presentationml/2006/main';
const CML = 'http://schemas.openxmlformats.org/drawingml/2006/chart';

// fillNewSlides gives each slide the batch added its layout's placeholders, as
// PowerPoint does: the package adds a slide with none, which shows nothing to
// type in and nothing set-text can name. A new slide is one the saved deck has
// with no shapes that the deck as opened didn't have as it is. The date, footer,
// slide number and header placeholders are left out, as PowerPoint leaves them.
async function fillNewSlides(before, bytes) {
  // A deck saved as something other than a package (the tests' stand-in for
  // the package saves JSON) has no slide parts to fill.
  if (bytes[0] !== 0x50 || bytes[1] !== 0x4b) return bytes;
  const z0 = await zipOf(before);
  const z = await zipOf(bytes);
  for (const name of Object.keys(z.files)) {
    if (!/^ppt\/slides\/slide\d+\.xml$/.test(name)) continue;
    let s = await z.file(name).async('string');
    if (/<p:(sp|pic|graphicFrame|grpSp|cxnSp|contentPart)[\s>]/.test(s)) continue;
    if (z0.file(name) && (await z0.file(name).async('string')) === s) continue;
    const layout = [...(await relsOf(z, name)).values()].find((r) => r.type === 'slideLayout' && !r.external);
    const lay = layout && await xmlOf(z, layout.target);
    if (!lay) continue;
    let id = 1;
    const shapes = [];
    const places = [];
    for (const sp of [...lay.getElementsByTagNameNS(PML, 'sp')]) {
      const ph = sp.getElementsByTagNameNS(PML, 'ph')[0];
      if (!ph || ['dt', 'ftr', 'sldNum', 'hdr'].includes(ph.getAttribute('type'))) continue;
      const attrs = ['type', 'orient', 'sz', 'idx'].filter((a) => ph.getAttribute(a)).map((a) => ` ${a}="${esc(ph.getAttribute(a))}"`).join('');
      const nm = sp.getElementsByTagNameNS(PML, 'cNvPr')[0]?.getAttribute('name') || 'Placeholder';
      places.push({ id: id + 1, name: nm });
      shapes.push(`<p:sp><p:nvSpPr><p:cNvPr id="${++id}" name="${esc(nm)}"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph${attrs}/></p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr/></a:p></p:txBody></p:sp>`);
    }
    if (!shapes.length) continue;
    if (!s.includes('</p:spTree>') || !s.includes('xmlns:a=')) fail('ENGINE_FAILED');
    s = s.replace('</p:spTree>', shapes.join('') + '</p:spTree>');
    z.file(name, s, { createFolders: false });
    filled.push({ name, places });
  }
  // Each new slide by its number, with the anchors set-text names its places by.
  if (filled.length) {
    const order = await slideOrder(z);
    for (const f of filled.sort((a, b) => order.indexOf(a.name) - order.indexOf(b.name))) {
      const n = order.indexOf(f.name) + 1;
      if (n > 0) for (const p of f.places) added.push({ at: `s${n}.sp${p.id}`, name: p.name });
    }
  }
  return zipBytes(z);
}

// slideOrder is a deck's slide parts in the order it shows them.
async function slideOrder(z) {
  const pres = await xmlOf(z, 'ppt/presentation.xml');
  if (!pres) return [];
  const rels = await relsOf(z, 'ppt/presentation.xml');
  return [...pres.getElementsByTagNameNS(PML, 'sldId')].map((x) => rels.get(x.getAttributeNS('http://schemas.openxmlformats.org/officeDocument/2006/relationships', 'id'))?.target).filter(Boolean);
}

// A shape's text set on a slide looks like the same place on the deck's other
// slides. The package writes each line as a plain run, which takes the shape's
// own formatting: in a placeholder that was empty, as a slide just added has,
// there is none, and a deck whose titles are green Georgia by direct
// formatting got a black title in the theme's font. Such a placeholder takes
// the first run's format and paragraph properties of the same placeholder on
// the nearest slide that has text in it, before it first. And a body that
// draws its own bullets doesn't get typed ones too: when every line of the
// text set in a body placeholder starts "• " or "- ", those are dropped.
const deckLooks = [];
const deckMark = (k) => `\uE000S${k}\uE001`;
const added = [];
const filled = [];
const phFamily = (sp) => {
  const ph = /<p:ph\b([^>]*)\/?>/.exec(sp);
  if (!ph) return null;
  const type = /\btype="([^"]+)"/.exec(ph[1])?.[1] ?? 'obj';
  const idx = /\bidx="([^"]+)"/.exec(ph[1])?.[1] ?? '';
  if (type === 'title' || type === 'ctrTitle') return { kind: 'title', idx };
  if (type === 'body' || type === 'obj') return { kind: 'body', idx };
  return { kind: type, idx };
};
const SHAPE = /<p:sp>[\s\S]*?<\/p:sp>/g;
const firstRPr = (sp) => /<a:r>(<a:rPr\b[^>]*\/>|<a:rPr\b[^>]*>[\s\S]*?<\/a:rPr>)?<a:t>(?=[^<]*[\p{L}\p{N}])/u.exec(sp);
const firstPPr = (sp) => /<a:p>(<a:pPr\b[^>]*\/>|<a:pPr\b[^>]*>[\s\S]*?<\/a:pPr>)?(?=(?:(?!<\/a:p>)[\s\S])*?<a:r>)/.exec(sp);

async function lookLikeOtherSlides(bytes) {
  if (bytes[0] !== 0x50 || bytes[1] !== 0x4b) return bytes;
  const z = await zipOf(bytes);
  const order = await slideOrder(z);
  const xml = new Map();
  for (const name of order) xml.set(name, (await z.file(name)?.async('string')) ?? '');
  for (const [i, name] of order.entries()) {
    let s = xml.get(name);
    if (!/\uE000S\d+\uE001/.test(s)) continue;
    s = s.replace(SHAPE, (sp) => {
      const m = /\uE000S(\d+)\uE001/.exec(sp);
      if (!m) return sp;
      const job = deckLooks[+m[1]];
      sp = sp.replace(m[0], '');
      const fam = phFamily(sp);
      if (fam?.kind === 'body') {
        const lines = [...sp.matchAll(/<a:p>[\s\S]*?<\/a:p>/g)].map((p) => [...p[0].matchAll(/<a:t>([^<]*)<\/a:t>/g)].map((t) => t[1]).join('')).filter((t) => t.trim());
        if (lines.length && lines.every((t) => BULLET.test(t))) {
          sp = sp.replace(/(<a:p>(?:(?!<\/a:p>)[\s\S])*?<a:t>)([^<]*)/g, (_, head, t) => head + t.replace(BULLET, ''));
        }
      }
      if (!job.empty || !fam) return sp;
      // The same place on the nearest slide with text there.
      for (let d = 1; d < order.length; d++) {
        for (const j of [i - d, i + d]) {
          const other = order[j] && xml.get(order[j]);
          if (!other) continue;
          for (const o of other.match(SHAPE) ?? []) {
            const f = phFamily(o);
            if (!f || f.kind !== fam.kind || (f.kind !== 'title' && f.idx !== fam.idx)) continue;
            const r = firstRPr(o);
            if (!r) continue;
            const rPr = (r[1] ?? '').replace(/\s(?:dirty|err|smtClean|smtId)="[^"]*"/g, '');
            const pPr = firstPPr(o)?.[1] ?? '';
            sp = sp.replace(/<a:r>(?:<a:rPr\b[^>]*\/>|<a:rPr\b[^>]*>[\s\S]*?<\/a:rPr>)?/g, `<a:r>${rPr}`);
            if (pPr) sp = sp.replace(/<a:p>(?:<a:pPr\b[^>]*\/>|<a:pPr\b[^>]*>[\s\S]*?<\/a:pPr>)?/g, `<a:p>${pPr}`);
            return sp;
          }
        }
      }
      return sp;
    });
    if (/\uE000S/.test(s)) fail('ENGINE_FAILED');
    xml.set(name, s);
    z.file(name, s, { createFolders: false });
  }
  return zipBytes(z);
}

// chartEdits gives charts new data before the deck is opened for the rest of
// the batch: in the values the chart keeps with it, which are what a viewer
// draws, and in its embedded workbook, which PowerPoint edits them from. Each
// series' values, its labels and its name must each be one column of that
// workbook (or the chart has no workbook and keeps its data in itself), and the
// edit gives every series the chart has, in its order.
async function chartEdits(bytes, edits) {
  const z = await zipOf(bytes);
  const applied = new Map();
  for (const [i, e] of edits.entries()) if (e.op === 'set_chart') applied.set(i, { op: e.op, changes: await setChart(z, e) });
  return { bytes: await zipBytes(z), applied };
}

// ref is a chart's reference to workbook cells, one column: Sheet1!$B$2:$B$4.
function ref(f) {
  const m = /^(?:'((?:[^']|'')+)'|([^!'"]+))!\$?([A-Z]{1,3})\$?([1-9]\d*)(?::\$?([A-Z]{1,3})\$?([1-9]\d*))?$/.exec((f || '').trim());
  if (!m || (m[5] && m[5] !== m[3])) fail('UNSUPPORTED_CHART');
  return { sheet: m[1] ? m[1].replaceAll("''", "'") : m[2], quoted: !!m[1], col: m[3], first: +m[4], last: +(m[6] ?? m[4]) };
}
const refText = (r, first, last) => `${r.quoted ? `'${r.sheet.replaceAll("'", "''")}'` : r.sheet}!$${r.col}$${first}${last > first ? `:$${r.col}$${last}` : ''}`;

async function setChart(z, e) {
  const doc = (await xmlOf(z, e.part)) ?? fail('UNKNOWN_TARGET');
  const C = (el, name) => [...el.childNodes].find((k) => k.namespaceURI === CML && k.localName === name);
  const make = (like, name) => doc.createElementNS(CML, (like.prefix ? like.prefix + ':' : '') + name);
  const sers = [...doc.getElementsByTagNameNS(CML, 'ser')];
  if (sers.some((s) => !C(s, 'val') || C(s, 'xVal') || C(s, 'yVal'))) fail('UNSUPPORTED_CHART');
  if (sers.length !== e.series.length) fail('CHART_SERIES');
  const rels = await relsOf(z, e.part);
  const book = [...rels.values()].find((r) => r.type === 'package' && !r.external);
  if (!book && [...rels.values()].some((r) => r.type === 'oleObject' || r.external)) fail('UNSUPPORTED_CHART');
  const n = e.categories.length;
  const cells = []; // [sheet, col, row, value]: what the workbook's cells become
  // cache gives one of a series' references (its name, labels or values) the
  // values, and the cells under it.
  const cache = (holder, values, isNum) => {
    const refEl = C(holder, 'numRef') ?? C(holder, 'strRef');
    const lit = C(holder, 'strLit') ?? C(holder, 'numLit');
    if (C(holder, 'multiLvlStrRef') || (!refEl && !lit) || (refEl && !book)) fail('UNSUPPORTED_CHART');
    const old = refEl ? C(refEl, 'numCache') ?? C(refEl, 'strCache') : lit;
    const format = old && C(old, 'formatCode') ? C(old, 'formatCode').textContent : 'General';
    const fresh = make(holder, refEl ? (isNum ? 'numRef' : 'strRef') : (isNum ? 'numLit' : 'strLit'));
    let body = fresh;
    if (refEl) {
      const r = ref(C(refEl, 'f')?.textContent);
      const f = make(holder, 'f');
      f.appendChild(doc.createTextNode(refText(r, r.first, r.first + values.length - 1)));
      fresh.appendChild(f);
      body = make(holder, isNum ? 'numCache' : 'strCache');
      fresh.appendChild(body);
      for (let row = r.first; row <= Math.max(r.last, r.first + values.length - 1); row++) {
        cells.push([r.sheet, r.col, row, row - r.first < values.length ? values[row - r.first] : null]);
      }
    }
    if (isNum) {
      const fc = make(holder, 'formatCode');
      fc.appendChild(doc.createTextNode(format));
      body.appendChild(fc);
    }
    const count = make(holder, 'ptCount');
    count.setAttribute('val', String(values.length));
    body.appendChild(count);
    values.forEach((v, i) => {
      const pt = make(holder, 'pt');
      pt.setAttribute('idx', String(i));
      const ve = make(holder, 'v');
      ve.appendChild(doc.createTextNode(String(v)));
      pt.appendChild(ve);
      body.appendChild(pt);
    });
    for (const k of [...holder.childNodes]) holder.removeChild(k);
    holder.appendChild(fresh);
  };
  sers.forEach((ser, k) => {
    const s = e.series[k];
    if (s.name) cache(C(ser, 'tx') ?? fail('UNSUPPORTED_CHART'), [s.name], false);
    let cat = C(ser, 'cat');
    if (!cat) {
      cat = make(ser, 'cat');
      cat.appendChild(make(ser, 'strLit'));
      ser.insertBefore(cat, C(ser, 'val'));
    }
    cache(cat, e.categories, false);
    cache(C(ser, 'val'), s.values, true);
    // A point formatted or labelled on its own past the new last one goes.
    for (const name of ['dPt', 'dLbl']) {
      for (const el of [...ser.getElementsByTagNameNS(CML, name)]) {
        const idx = [...el.childNodes].find((x) => x.localName === 'idx');
        if (idx && +idx.getAttribute('val') >= n) el.parentNode.removeChild(el);
      }
    }
  });
  z.file(e.part, await xmlText(doc), { createFolders: false });
  if (book && cells.length) {
    const h = await open(await z.file(book.target).async('uint8array'));
    try {
      for (const [sheet, col, row, v] of cells) write(h, sheet, `${col}${row}`, [[v]], 'values');
      z.file(book.target, h.save(), { createFolders: false });
    } finally {
      h.dispose();
    }
  }
  return sers.length;
}

async function docxCore(req, bytes) {
  if (req.format !== 'docx') fail('UNSUPPORTED_FORMAT');
  const { DocxDocument } = await import('@usejunior/docx-core');
  const doc = await DocxDocument.load(bytes);
  const out = {};
  const norm = (s) => (s || '').replace(/\s+/g, ' ').trim();
  switch (req.op) {
    case 'read': {
      // docx-core names paragraphs by bookmarks it adds; this copy is never saved.
      doc.insertParagraphBookmarks('omni');
      const { paragraphs } = doc.readParagraphs({ limit: MAX_LIST });
      out.paragraphs = paragraphs.map((p) => ({ ref: String(p.id ?? p.nodeId ?? p.paragraphId ?? ''), text: p.text ?? '', style: p.style ?? '' }));
      return out;
    }
    case 'edit': {
      doc.insertParagraphBookmarks('omni');
      out.applied = [];
      for (const e of req.edits ?? []) {
        const { paragraphs } = doc.readParagraphs({ limit: 100000 });
        const id = (p) => p.id ?? p.nodeId ?? p.paragraphId;
        if (e.op === 'replace_text') {
          const p = paragraphs.find((q) => (q.text ?? '').includes(e.find));
          if (!p) fail('NOT_FOUND');
          doc.replaceText({ targetParagraphId: id(p), findText: e.find, replaceText: e.replace });
        } else if (e.op === 'insert_paragraph') {
          if (e.tracked) fail('UNSUPPORTED');
          const p = paragraphs.find((q) => norm(q.text).includes(norm(e.after)));
          if (!p) fail('NOT_FOUND');
          doc.insertParagraph({ positionalAnchorNodeId: id(p), relativePosition: 'AFTER', newText: e.text, styleSourceId: id(p) });
        } else {
          fail('UNSUPPORTED');
        }
        out.applied.push({ op: e.op, changes: 1 });
      }
      break;
    }
    case 'save':
      break;
    default:
      fail('UNSUPPORTED');
  }
  const r = await doc.toBuffer({ cleanBookmarks: true });
  await writeFile(`${req.out}/document.docx`, r.buffer);
  out.saved = true;
  return out;
}

// A read-only page map for semantic diffs. All document text still comes from
// omni's labelled view; the engine supplies physical preview pages only.
async function diffLocations(bytes) {
  const { exportDocxStructuredWithPages } = await import('@betteroffice/docx');
  const { BUNDLED_FONTS, loadBundledFontBytes } = await import('@betteroffice/fonts');
  const faces = BUNDLED_FONTS.filter((f) => !f.script);
  const fonts = [];
  const fontChains = {};
  for (const f of faces) {
    const key = f.file;
    fonts.push({ key, data: Buffer.from(await loadBundledFontBytes(f)).toString('base64') });
    for (const family of [f.family, f.metricCompatWith].filter(Boolean)) {
      fontChains[`${family.toLowerCase()}|${f.weight === 700}|${f.style === 'italic'}`] = [key];
      if (f.weight === 400 && f.style === 'normal') fontChains[family.toLowerCase()] = [key];
    }
  }
  const result = await exportDocxStructuredWithPages(bytes, {
    revisionView: 'markup', stories: ['body', 'headers', 'footers', 'footnotes', 'endnotes', 'comments'],
    maxBlocks: 100000, maxBytes: 32 << 20, maxFragments: 200000, maxLayoutBytes: 32 << 20,
  }, { fonts, fontChains, defaultChain: [faces.find((f) => f.metricCompatWith === 'Calibri' && f.weight === 400 && f.style === 'normal')?.file ?? faces[0].file] });
  const pages = new Map();
  for (const f of result.layout.fragments) {
    const ps = pages.get(f.blockId) ?? new Set(); ps.add(f.pageIndex + 1); pages.set(f.blockId, ps);
  }
  const locations = [];
  const textOf = (xs) => (xs ?? []).map((x) => x.text ?? (x.inlines ? textOf(x.inlines) : '')).join('');
  const visit = (x, part) => {
    if (!x || typeof x !== 'object') return;
    if (x.paragraph) locations.push({ part, text: textOf(x.paragraph.inlines), pages: [...(pages.get(x.id) ?? [])].sort((a,b) => a-b) });
    for (const [k,v] of Object.entries(x)) {
      if (k === 'paragraph') continue;
      if (Array.isArray(v)) v.forEach((y) => visit(y, part));
      else if (v && typeof v === 'object') visit(v, part);
    }
  };
  for (const story of result.structured.stories) visit(story.blocks, story.part ?? 'word/document.xml');
  return { locations };
}

const req = await stdin();
const bytes = await readFile(req.input);
const result = req.op === 'diff_locations' ? await diffLocations(bytes) : req.engine === 'docx-core' ? await docxCore(req, bytes) : await betteroffice(req, bytes);
// Exit once the answer is written: exiting straight after a large write to a
// pipe cuts it off.
process.stdout.write(JSON.stringify({ ok: true, rss: process.memoryUsage().rss, ...result }) + '\n', () => process.exit(0));
