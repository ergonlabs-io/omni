// Colour maths for the contrast checks: sRGB, WCAG 2.x relative luminance and ratio. Used by
// the tests and by the skin loader, which refuses a skin whose colours fail AA.
export type Rgba = { r: number; g: number; b: number; a: number }

const HEX = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i
const RGBA = /^rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})\s*(?:,\s*(\d*\.?\d+)\s*)?\)$/i

export function parseColor(value: string): Rgba | undefined {
  const v = value.trim()
  if (HEX.test(v)) {
    const h = v.slice(1)
    const full = h.length === 3 ? [...h].map((c) => c + c).join('') : h
    return { r: parseInt(full.slice(0, 2), 16), g: parseInt(full.slice(2, 4), 16), b: parseInt(full.slice(4, 6), 16), a: 1 }
  }
  const m = RGBA.exec(v)
  if (!m) return undefined
  const [r, g, b] = [Number(m[1]), Number(m[2]), Number(m[3])]
  const a = m[4] === undefined ? 1 : Number(m[4])
  if (r > 255 || g > 255 || b > 255 || a > 1) return undefined
  return { r, g, b, a }
}

// over composites a colour with alpha onto an opaque backdrop.
export function over(top: Rgba, under: Rgba): Rgba {
  const a = top.a
  return { r: top.r * a + under.r * (1 - a), g: top.g * a + under.g * (1 - a), b: top.b * a + under.b * (1 - a), a: 1 }
}

const channel = (c: number) => {
  const s = c / 255
  return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4
}
const luminance = (c: Rgba) => 0.2126 * channel(c.r) + 0.7152 * channel(c.g) + 0.0722 * channel(c.b)

// contrast is the WCAG ratio of two opaque colours, 1 to 21.
export function contrast(a: Rgba, b: Rgba): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number]
  return (hi + 0.05) / (lo + 0.05)
}

// ratioOn is the ratio of a foreground (alpha allowed) drawn over a background.
export function ratioOn(fg: string, bg: string): number | undefined {
  const f = parseColor(fg)
  const b = parseColor(bg)
  if (!f || !b) return undefined
  const base = b.a < 1 ? over(b, { r: 0, g: 0, b: 0, a: 1 }) : b
  return contrast(over(f, base), base)
}
