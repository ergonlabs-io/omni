// An SVG from a skin is untrusted data. This is a strict allowlist parser, not a filter:
// anything it does not recognise refuses the whole file, and what comes back is rebuilt
// from the parsed tree, so what is drawn is exactly what was checked. No script, style,
// foreignObject, image, text, animation element, external reference, entity, doctype,
// comment, CDATA or event attribute can get through, because none is on the list.
export const MAX_SVG_BYTES = 24 * 1024
const MAX_ELEMENTS = 400
const MAX_DEPTH = 12
const MAX_USES = 24

const ELEMENTS = new Set(['svg', 'g', 'defs', 'path', 'circle', 'ellipse', 'rect', 'line', 'polyline', 'polygon', 'linearGradient', 'radialGradient', 'stop', 'clipPath', 'use'])

const NUM = /^-?\d*\.?\d+(?:e-?\d+)?%?$/i
const NUMS = /^[-\d\s.,eE+]*$/
const PATH = /^[MmLlHhVvCcSsQqTtAaZz\d\s.,eE+-]*$/
const TRANSFORM = /^(?:(?:translate|scale|rotate|skewX|skewY|matrix)\([-\d\s.,eE+]*\)\s*)+$/
const ID = /^[A-Za-z][\w-]*$/
const HEX = /^#(?:[0-9a-f]{3}|[0-9a-f]{6})$/i
const REF = /^url\(#([A-Za-z][\w-]*)\)$/
const ENUM = (...v: string[]) => (s: string) => v.includes(s)

type Check = (value: string) => boolean
const paint: Check = (v) => v === 'none' || HEX.test(v) || REF.test(v)
const num: Check = (v) => NUM.test(v)
const unit: Check = (v) => NUM.test(v) && Number(v.replace('%', '')) >= 0 && Number(v.replace('%', '')) <= 1

const ATTRIBUTES: Record<string, Check> = {
  d: (v) => PATH.test(v) && v.length <= 4000,
  points: (v) => NUMS.test(v) && v.length <= 2000,
  fill: paint,
  stroke: paint,
  'stop-color': (v) => HEX.test(v),
  'stroke-width': num,
  'stroke-linecap': ENUM('butt', 'round', 'square'),
  'stroke-linejoin': ENUM('miter', 'round', 'bevel'),
  'fill-rule': ENUM('nonzero', 'evenodd'),
  'clip-rule': ENUM('nonzero', 'evenodd'),
  opacity: unit,
  'fill-opacity': unit,
  'stroke-opacity': unit,
  'stop-opacity': unit,
  offset: (v) => NUM.test(v),
  transform: (v) => TRANSFORM.test(v) && v.length <= 200,
  gradientTransform: (v) => TRANSFORM.test(v) && v.length <= 200,
  gradientUnits: ENUM('userSpaceOnUse', 'objectBoundingBox'),
  cx: num, cy: num, r: num, rx: num, ry: num, x: num, y: num, x1: num, y1: num, x2: num, y2: num, fx: num, fy: num, width: num, height: num,
  viewBox: (v) => /^-?[\d.]+(?:[\s,]+-?[\d.]+){3}$/.test(v),
  id: (v) => ID.test(v),
  'clip-path': (v) => REF.test(v),
  href: (v) => /^#[A-Za-z][\w-]*$/.test(v),
  xmlns: (v) => v === 'http://www.w3.org/2000/svg',
}

type Node = { name: string; attrs: [string, string][]; children: Node[] }
export type SvgResult = { ok: true; svg: string; colors: string[] } | { ok: false; reason: string }

const refuse = (reason: string): SvgResult => ({ ok: false, reason })

export function sanitizeSvg(source: string): SvgResult {
  if (typeof source !== 'string') return refuse('not text')
  if (new TextEncoder().encode(source).length > MAX_SVG_BYTES) return refuse(`larger than ${MAX_SVG_BYTES / 1024} KB`)
  const text = source.trim()
  if (/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f‪-‮⁦-⁩]/.test(text)) return refuse('control characters')
  if (text.includes('&')) return refuse('entities are not allowed')
  if (/<[!?]/.test(text)) return refuse('doctype, comments, CDATA and processing instructions are not allowed')

  const root: Node = { name: '#root', attrs: [], children: [] }
  const stack: Node[] = [root]
  let at = 0
  let count = 0
  while (at < text.length) {
    const lt = text.indexOf('<', at)
    const between = text.slice(at, lt < 0 ? undefined : lt)
    if (between.trim()) return refuse('text content is not allowed')
    if (lt < 0) break
    const gt = text.indexOf('>', lt)
    if (gt < 0) return refuse('unterminated tag')
    const inner = text.slice(lt + 1, gt)
    at = gt + 1
    if (inner.includes('<')) return refuse('malformed tag')
    if (inner.startsWith('/')) {
      const name = inner.slice(1).trim()
      const top = stack.pop()
      if (!top || stack.length === 0 || top.name !== name) return refuse('mismatched closing tag')
      continue
    }
    const selfClosing = inner.endsWith('/')
    const m = /^([A-Za-z][A-Za-z0-9]*)((?:\s+[A-Za-z][-A-Za-z0-9:]*\s*=\s*"[^"<>]*")*)\s*$/.exec(selfClosing ? inner.slice(0, -1) : inner)
    if (!m) return refuse('malformed tag or an attribute that is not double-quoted')
    const name = m[1] as string
    if (!ELEMENTS.has(name)) return refuse(`<${name}> is not allowed`)
    if (++count > MAX_ELEMENTS) return refuse(`more than ${MAX_ELEMENTS} elements`)
    const attrs: [string, string][] = []
    for (const a of (m[2] ?? '').matchAll(/\s+([A-Za-z][-A-Za-z0-9:]*)\s*=\s*"([^"]*)"/g)) {
      const key = a[1] as string
      const value = (a[2] as string).trim()
      const ok = ATTRIBUTES[key]
      if (!ok || !Object.hasOwn(ATTRIBUTES, key)) return refuse(`attribute ${key.slice(0, 24)} is not allowed`)
      if (!ok(value)) return refuse(`attribute ${key} has a value that is not allowed`)
      if (attrs.some(([k]) => k === key)) return refuse(`attribute ${key} is repeated`)
      if (key === 'xmlns' && name !== 'svg') return refuse('xmlns only on the root')
      attrs.push([key, value])
    }
    const node: Node = { name, attrs, children: [] }
    const parent = stack.at(-1) as Node
    if (parent === root && (root.children.length > 0 || name !== 'svg')) return refuse('the root must be one <svg>')
    parent.children.push(node)
    if (!selfClosing) {
      stack.push(node)
      if (stack.length - 1 > MAX_DEPTH) return refuse('nested too deeply')
    }
  }
  if (stack.length !== 1) return refuse('unclosed element')
  const svg = root.children[0]
  if (!svg) return refuse('no <svg>')
  if (!svg.attrs.some(([k]) => k === 'viewBox')) return refuse('the root needs a viewBox')

  // Every reference stays inside the file, and a <use> can't reach another <use>.
  const ids = new Map<string, Node>()
  const all: Node[] = []
  const walk = (n: Node): SvgResult | undefined => {
    all.push(n)
    const id = n.attrs.find(([k]) => k === 'id')?.[1]
    if (id) {
      if (ids.has(id)) return refuse(`id ${id} is repeated`)
      ids.set(id, n)
    }
    for (const c of n.children) {
      const bad = walk(c)
      if (bad) return bad
    }
  }
  const dup = walk(svg)
  if (dup) return dup
  const hasUse = (n: Node): boolean => n.name === 'use' || n.children.some(hasUse)
  let uses = 0
  for (const n of all) {
    for (const [k, v] of n.attrs) {
      const target = k === 'href' ? v.slice(1) : REF.exec(v)?.[1]
      if (target !== undefined && !ids.has(target)) return refuse(`reference to #${target} that is not in the file`)
      if (k === 'href') {
        if (n.name !== 'use') return refuse('href only on <use>')
        const t = ids.get(target as string) as Node
        if (hasUse(t)) return refuse('<use> reaching another <use>')
      }
    }
    if (n.name === 'use' && ++uses > MAX_USES) return refuse(`more than ${MAX_USES} <use>`)
  }

  const colors = new Set<string>()
  const SHAPES = new Set(['path', 'circle', 'ellipse', 'rect', 'polyline', 'polygon'])
  const out = (n: Node, filled = false): string => {
    const own = n.attrs.some(([k]) => k === 'fill')
    // A shape with no fill anywhere above it draws black, which counts as a colour it uses.
    if (SHAPES.has(n.name) && !own && !filled) colors.add('#000000')
    const attrs = n.attrs.map(([k, v]) => {
      if ((k === 'fill' || k === 'stroke' || k === 'stop-color') && HEX.test(v)) colors.add(v.toLowerCase())
      return ` ${k}="${v}"`
    })
    const xmlns = n === svg && !n.attrs.some(([k]) => k === 'xmlns') ? ' xmlns="http://www.w3.org/2000/svg"' : ''
    const inner = n.children.map((c) => out(c, filled || own)).join('')
    return inner ? `<${n.name}${xmlns}${attrs.join('')}>${inner}</${n.name}>` : `<${n.name}${xmlns}${attrs.join('')}/>`
  }
  return { ok: true, svg: out(svg), colors: [...colors] }
}
