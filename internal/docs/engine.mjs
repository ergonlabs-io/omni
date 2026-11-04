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

function fail(code) {
  process.stdout.write(JSON.stringify({ ok: false, code: (String(code || '').match(/^[A-Z0-9_]{1,40}/) || ['ENGINE_FAILED'])[0] }) + '\n');
  process.exit(0);
}
process.on('uncaughtException', (e) => fail(e && e.code));
process.on('unhandledRejection', (e) => fail(e && e.code));

async function stdin() {
  const chunks = [];
  for await (const c of process.stdin) chunks.push(c);
  return JSON.parse(Buffer.concat(chunks).toString('utf8'));
}

function slidesOf(p) {
  let o = p.outline({ limit: 100 });
  const slides = [...o.slides];
  while (o.nextOffset != null && slides.length < MAX_LIST) {
    o = p.outline({ offset: o.nextOffset, limit: 100 });
    slides.push(...o.slides);
  }
  return slides;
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
            for (const p of page.items ?? page.paragraphs ?? []) paragraphs.push({ ref: p.ref, text: p.text ?? '', style: p.style ?? '' });
            offset = page.nextOffset;
          }
          out.paragraphs = paragraphs;
        } else if (fmt === 'xlsx') {
          const o = doc.outline({ limit: 100 });
          out.sheets = o.items.map((s) => ({ name: s.name, range: s.usedRange ?? '' }));
          if (req.sheet && req.range) out.cells = cells(doc, req.sheet, req.range);
        } else {
          out.slides = slidesOf(doc).map((s) => ({ index: s.index, title: s.title ?? '', text: s.shapes.map((x) => x.text?.text ?? '').filter(Boolean) }));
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
      case 'edit':
        out.applied = [];
        for (const e of req.edits ?? []) out.applied.push(await editBO(doc, fmt, e));
        await writeFile(`${req.out}/document.${fmt}`, await doc.export());
        out.saved = true;
        break;
      case 'save':
        await writeFile(`${req.out}/document.${fmt}`, await doc.export());
        out.saved = true;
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
    for (const c of r.cells) found.push({ sheet, cell: c.a1, value: scalar(c.computed ?? c.value), formula: c.formula ?? '', text: c.displayText ?? '' });
    offset = r.nextOffset;
  }
  return found;
}

async function png(dir, n, r) {
  const name = `page-${String(n).padStart(4, '0')}.png`;
  await writeFile(`${dir}/${name}`, r.png);
  return { page: n, file: name, width: r.width, height: r.height, warnings: r.warnings ?? [] };
}

async function editBO(doc, fmt, e) {
  if (fmt === 'docx') {
    if (e.op === 'replace_text') {
      const hits = doc.grep({ query: e.find, caseSensitive: true, limit: 1 }).matches;
      if (!hits.length) fail('NOT_FOUND');
      const p = doc.propose({ author: 'omni', edits: [{ match: hits[0].match, newText: e.replace }] });
      const r = await doc.accept(p.id, e.tracked ? { tracked: true } : undefined);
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
  if (fmt === 'xlsx' && e.op === 'set_cells') {
    const version = doc.outline({ limit: 1 }).version;
    const edit = { sheet: e.sheet, range: e.range };
    if (e.formulas) edit.formulas = e.formulas; else edit.values = e.values;
    const r = doc.writeRanges({ version, edits: [edit] });
    return { op: e.op, changes: r.applied ? 1 : 0 };
  }
  if (fmt === 'pptx') {
    const version = doc.outline({ limit: 1 }).version;
    const ids = slidesOf(doc).map((s) => s.id);
    const slide = (n) => { if (!(n >= 1 && n <= ids.length)) fail('SLIDE_OUT_OF_RANGE'); return ids[n - 1]; };
    let edit;
    if (e.op === 'replace_text') edit = { op: 'find_replace', query: e.find, replacement: e.replace, caseSensitive: true };
    else if (e.op === 'delete_slide') edit = { op: 'delete_slide', slide: slide(e.slide) };
    else if (e.op === 'move_slide') edit = { op: 'move_slide', slide: slide(e.slide), after: slide(e.to) };
    if (edit) {
      const r = doc.edit({ version, edits: [edit] });
      return { op: e.op, changes: r.applied ? 1 : 0 };
    }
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

const req = await stdin();
const bytes = await readFile(req.input);
const result = req.engine === 'docx-core' ? await docxCore(req, bytes) : await betteroffice(req, bytes);
process.stdout.write(JSON.stringify({ ok: true, rss: process.memoryUsage().rss, ...result }) + '\n');
process.exit(0);
