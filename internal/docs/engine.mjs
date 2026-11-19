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

// sheetsOf is every sheet of a workbook. An outline page stops at a character
// budget, so it can hold fewer than asked for; nextOffset says where to go on.
function sheetsOf(wb) {
  const items = [];
  let offset = 0;
  for (let pages = 0; offset != null; pages++) {
    if (pages >= 1000) fail('PAGE_LIMIT');
    const o = wb.outline({ offset, limit: 100 });
    items.push(...o.items);
    offset = o.nextOffset;
  }
  return items;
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

// xlsxField is a cell's whole displayText, formula or text value.
function xlsxField(wb, ref, field) {
  return windowed((start) => wb.read(ref, { field, start, length: 16000 })).text;
}

// wholeCell is a cell as readCells gave it, with what it cut at 400 characters put back.
function wholeCell(wb, c) {
  if (!c.truncated) return c;
  const whole = { ...c, displayText: xlsxField(wb, c.ref, 'displayText') };
  if (c.formula != null) whole.formula = xlsxField(wb, c.ref, 'formula');
  if (c.value?.kind === 'text') whole.value = whole.computed = { kind: 'text', value: xlsxField(wb, c.ref, 'value') };
  return whole;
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

function scalar(v) {
  if (!v || v.kind === 'empty') return null;
  return { kind: v.kind, value: v.value ?? null };
}

async function openBO(fmt, bytes, render) {
  const bo = await import('@betteroffice/agents');
  if (fmt === 'docx') {
    const opts = {};
    if (render) opts.renderer = (await import('@betteroffice/agents/render')).renderDocxPage;
    return bo.openDocx(bytes, opts);
  }
  if (fmt === 'xlsx') return bo.openXlsx(bytes);
  return bo.openPptx(bytes);
}

async function betteroffice(req, bytes) {
  const fmt = req.format;
  const doc = await openBO(fmt, bytes, req.op === 'render');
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
        } else if (fmt === 'xlsx') {
          out.sheets = sheetsOf(doc).map((s) => ({ name: s.name, range: s.usedRange ?? '' }));
          if (req.sheet && req.range) {
            out.cells = cells(doc, req.sheet, req.range);
            if (out.cells.cut) out.truncated = 'cells';
          }
        } else {
          // A title is for display, and its first 160 characters say what it is.
          const all = slidesOf(doc);
          if (all.cut) out.truncated = 'slides';
          out.slides = all.map((s) => ({ index: s.index, title: (s.title ?? '') + (s.titleTruncated ? '…' : ''), text: s.shapes.map((x) => shapeText(doc, s, x)).filter(Boolean) }));
        }
        break;
      case 'recalculate':
        if (fmt !== 'xlsx') fail('UNSUPPORTED_FORMAT');
        out.cells = [];
        for (const c of req.cells ?? []) out.cells.push(...cells(doc, c.sheet, c.range));
        break;
      case 'render': {
        out.pages = [];
        const want = new Set(req.pages ?? []);
        const max = req.maxPages || 12;
        if (fmt === 'docx') {
          let count = Infinity;
          const order = want.size ? [...want].sort((a, b) => a - b) : null;
          for (let k = 0; out.pages.length < max; k++) {
            const i = order ? order[k] : k + 1;
            if (i === undefined || i > count) break;
            const r = await doc.render(i);
            count = r.pageCount;
            out.pages.push(await png(req.out, i, r));
          }
          out.pageCount = count === Infinity ? 0 : count;
        } else if (fmt === 'pptx') {
          const o = doc.outline({ limit: 1 });
          const slides = slidesOf(doc);
          const { width, height } = o.size.points;
          const px1 = (width * 96 / 72) * (height * 96 / 72);
          const scale = Math.max(0.25, Math.min(3, 150 / 96, Math.sqrt(16e6 / px1) * 0.995));
          for (const s of slides) {
            if (out.pages.length >= max) break;
            if (want.size && !want.has(s.index)) continue;
            out.pages.push(await png(req.out, s.index, await doc.preview(s.id, { scale })));
          }
          out.pageCount = slides.length;
        } else {
          fail('UNSUPPORTED_FORMAT');
        }
        break;
      }
      case 'edit': {
        // Every place is found before any edit is made: the anchors were read off
        // the document as it was, and an earlier edit of the batch moves what an
        // ordinal or a slide number names. Each edit then goes to the place found.
        const edits = resolveBatch(doc, fmt, req.edits ?? []);
        out.applied = new Array(edits.length);
        for (const i of applyOrder(edits)) out.applied[i] = await editBO(doc, fmt, edits[i]);
        await writeFile(`${req.out}/document.${fmt}`, await doc.export());
        out.saved = true;
        break;
      }
      case 'save':
        await writeFile(`${req.out}/document.${fmt}`, await doc.export());
        out.saved = true;
        break;
      case 'check':
        // Opening it is the first check. A workbook is then recalculated by a
        // second engine, since BetterOffice keeps a saved value for a function
        // it can't calculate and says nothing (DOC-01).
        if (fmt === 'xlsx') Object.assign(out, await recalcBoth(doc, req.maxCells || 200000));
        else if (fmt === 'pptx') slidesOf(doc);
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

function cells(wb, sheet, range) {
  const found = [];
  let offset = 0;
  while (offset != null && found.length < MAX_LIST) {
    const r = wb.readCells({ sheet, range, offset, limit: 100 });
    for (const w of r.cells) {
      const c = wholeCell(wb, w);
      found.push({ sheet, cell: c.a1, value: scalar(c.computed ?? c.value), formula: c.formula ?? '', text: c.displayText ?? '' });
    }
    offset = r.nextOffset;
  }
  // A range of more than MAX_LIST cells is read to there; the read says so.
  found.cut = offset != null;
  return found;
}

function paged(read) {
  const items = [];
  let offset = 0;
  while (offset != null) {
    const r = read(offset);
    items.push(...(r.items ?? r.cells ?? []));
    offset = r.nextOffset;
  }
  return items;
}

// recalcBoth gives each formula cell's value as BetterOffice computed it on
// opening, and as IronCalc computes it from the same cells and names.
async function recalcBoth(wb, maxCells) {
  const sheets = sheetsOf(wb).filter((s) => s.kind === 'worksheet' || s.kind == null);
  const all = [];
  let count = 0;
  for (const s of sheets) {
    if (!s.usedRange) { all.push([]); continue; }
    const cells = [];
    let offset = 0;
    while (offset != null) {
      const r = wb.readCells({ sheet: s.name, range: s.usedRange, offset, limit: 100 });
      for (const w of r.cells) {
        if (w.formula == null && (!w.value || w.value.kind === 'empty')) continue;
        const c = wholeCell(wb, w);
        cells.push(c);
        if (++count > maxCells) return { tooLarge: true, cellCount: count };
      }
      offset = r.nextOffset;
    }
    all.push(cells);
  }
  const ic = await import('@ironcalc/wasm');
  ic.initSync({ module: await readFile(new URL('wasm_bg.wasm', import.meta.resolve('@ironcalc/wasm'))) });
  const m = new ic.Model('workbook', 'en', 'UTC', 'en');
  m.pauseEvaluation();
  sheets.forEach((s, i) => { if (i > 0) m.newSheet(); m.renameSheet(i, s.name); });
  let names = [];
  try { names = paged((offset) => wb.listDefinedNames({ offset, limit: 100 })); } catch { names = []; }
  for (const n of names) {
    try { m.newDefinedName(n.name, n.scope ?? null, String(n.refersTo).replace(/^=/, '')); } catch { /* IronCalc can't take it; cells using it disagree */ }
  }
  const pos = (a1) => { const x = /^([A-Z]+)(\d+)$/.exec(a1); return x ? [+x[2], ic.columnNumberFromName(x[1])] : null; };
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
      try { m.setUserInput(i, p[0], p[1], input); } catch { /* left empty: it will disagree */ }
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
    // Every digit IronCalc has, whatever format the cell had.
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
      formulas.push({ sheet: sheets[i].name, cell: c.a1, formula: String(c.formula), bo: scalar(c.computed ?? c.value), ic: icv });
    }
  });
  m.free();
  return { formulas, cellCount: count };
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
    if (!['replace_text', 'add_slide', 'delete_slide', 'move_slide'].includes(e.op)) return e;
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
    const prop = doc.propose({ author, edits: [{ ref: p.ref, revision: p.revision, oldText: e.find, newText: e.replace ?? '', start }] });
    const r = await doc.accept(prop.id, e.tracked ? { tracked: true, date: isoNow() } : undefined);
    return { op: e.op, changes: r.changes };
  }
  if (e.op === 'insert_paragraph') {
    const version = doc.overview({ limit: 1 }).version;
    const para = { text: e.text ?? '' };
    if (e.style) para.style = e.style;
    await doc.edit({ version, edits: [{ op: 'insert_paragraphs', after: p.ref, paragraphs: [para], runFormat: e.style ? 'style' : 'anchor' }] });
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

// resolveSlides names a deck edit's slides by id, and an anchored replace's
// shape, on the deck as it was opened: slideId is the slide the edit is on,
// afterId the one it goes after (none: first), shapeId the shape it changes.
function resolveSlides(doc, slides, e) {
  const at = (n) => { if (!(n >= 1 && n <= slides.length)) fail('SLIDE_OUT_OF_RANGE'); return slides[n - 1]; };
  const r = { ...e };
  if (e.op === 'replace_text') {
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
    onceIn(textOf(shapes[0]), e.find);
    r.slideId = slide.id;
    r.shapeId = shapes[0].id;
    r.shapeText = textOf(shapes[0]);
  } else if (e.op === 'add_slide') {
    const to = e.to ?? 0;
    if (!(to >= 0 && to <= slides.length)) fail('SLIDE_OUT_OF_RANGE');
    if (to > 0) r.afterId = slides[to - 1].id;
    if (!e.layout && to > 0 && slides[to - 1].layoutId) r.layout = slides[to - 1].layoutId;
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
  if (e.op === 'replace_text') {
    const slide = live(e.slideId);
    const shape = slide.shapes.find((x) => x.id === e.shapeId) ?? fail('OVERLAPPING_EDITS');
    // The shape holds the text it held when the anchor was read, or an earlier
    // edit changed it. Before any edit, it is the text resolveSlides read.
    const text = editedDecks.has(doc) ? shapeText(doc, slide, shape) : e.shapeText;
    if (letters(text) !== letters(e.shapeText)) fail('OVERLAPPING_EDITS');
    onceIn(text, e.find);
    edit = { op: 'find_replace', query: e.find, replacement: e.replace ?? '', caseSensitive: true, slide: slide.id, shape: shape.id };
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
      const hits = doc.grep({ query: e.after, caseSensitive: true, limit: 1 }).matches;
      if (!hits.length) fail('NOT_FOUND');
      const version = doc.overview().version;
      await doc.edit({ version, edits: [{ op: 'insert_paragraphs', after: hits[0].ref, paragraphs: [{ text: e.text, ...(e.style ? { style: e.style } : {}) }], runFormat: 'anchor' }] });
      return { op: e.op, changes: 1 };
    }
  }
  if (fmt === 'xlsx' && e.op === 'recalculate') {
    // BetterOffice saves a sheet it hasn't changed as it was, cached values and
    // all, missing ones included. Changing one formula and putting it back makes
    // it calculate and write every formula of the sheet, so each sheet with one
    // gets that, and ends as it began but for the values.
    let touched = 0;
    for (const s of sheetsOf(doc)) {
      if (!s.usedRange) continue;
      let f = null;
      for (let offset = 0; offset != null && !f;) {
        const r = doc.readCells({ sheet: s.name, range: s.usedRange, offset, limit: 100 });
        f = r.cells.find((c) => c.formula) ?? null;
        offset = r.nextOffset;
      }
      // The formula is written back, so it is written back whole.
      if (f) f = wholeCell(doc, f);
      if (!f) continue;
      for (const formula of ['=0', '=' + f.formula]) {
        doc.writeRanges({ version: doc.outline({ limit: 1 }).version, edits: [{ sheet: s.name, range: f.a1, formulas: [[formula]] }] });
      }
      touched++;
    }
    return { op: e.op, changes: touched };
  }
  if (fmt === 'xlsx' && e.op === 'set_cells') {
    const version = doc.outline({ limit: 1 }).version;
    const edit = { sheet: e.sheet, range: e.range };
    if (e.formulas) edit.formulas = e.formulas; else edit.values = e.values;
    const r = doc.writeRanges({ version, edits: [edit] });
    return { op: e.op, changes: r.applied ? 1 : 0 };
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
