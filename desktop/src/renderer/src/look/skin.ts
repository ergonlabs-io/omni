import { over, parseColor, ratioOn } from './colors'
import { MAX_SVG_BYTES, sanitizeSvg } from './svg'
import { checkContrast, isThemeId, themeTokens, type ThemeId, type Tokens } from './themes'

// A skin is data: a manifest of this exact shape, and the files it names. There is no
// field that takes script, a URL, HTML, or CSS, and an unknown field refuses the skin. The
// app turns the manifest into styles itself (compile.ts), from fixed templates.

export const ANIMATIONS = ['float', 'twinkle', 'flicker', 'sway', 'drift'] as const
export type Animation = (typeof ANIMATIONS)[number]
export const ART_SLOTS = ['sidebar', 'empty', 'composer'] as const
// Each slot is a place the app keeps clear, so its size is capped: the sidebar's header row
// between the window buttons and the hide button, the empty state's own column, and the
// edge of the composer.
export const SLOT_MAX: Record<ArtSlot, number> = { sidebar: 36, empty: 160, composer: 44 }
export type ArtSlot = (typeof ART_SLOTS)[number]
export const TOKEN_KEYS = ['solid', 'on-solid', 'focus', 'green', 'amber', 'red'] as const

export type Art = { asset: string; size: number; opacity: number; animation?: Animation }
export type Manifest = {
  schema: 1
  id: string
  name: string
  description: string
  version: number
  extends: ThemeId
  season?: { from: string; to: string }
  tokens?: Partial<Record<(typeof TOKEN_KEYS)[number], string>>
  pattern?: { asset: string; size: number; opacity: number; animation?: 'drift' }
  art?: Partial<Record<ArtSlot, Art>>
  font?: { asset: string; family: string; use: 'display' }
  assets: Record<string, { sha256: string }>
  credits?: string
}

// What a skin's files look like to the loader: SVG and PNG as bytes, WOFF2 as bytes where
// they can be read (tests, and a future feed) or as the bundled URL where they can't (the
// renderer's CSP forbids fetch, so the bundle's own file is referenced).
export type SkinFile = { bytes: Uint8Array; url?: string } | { url: string; bytes?: undefined }
export type SkinFiles = Record<string, SkinFile>

export type Skin = {
  manifest: Manifest
  svg: Record<string, string> // sanitised, rebuilt
  png: Record<string, string> // data: URIs of checked PNGs
  fontUrl?: string
  theme: Tokens // the base theme with the skin's tokens applied
}
export type Loaded = { ok: true; skin: Skin } | { ok: false; id: string; reason: string }

export const MAX_PNG_BYTES = 64 * 1024
export const MAX_FONT_BYTES = 80 * 1024
export const MAX_ASSETS = 12

class Refusal extends Error {}
const no = (m: string): never => {
  throw new Refusal(m)
}

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)
function strict(v: unknown, where: string, keys: readonly string[], required: readonly string[] = []): Record<string, unknown> {
  if (!isObj(v)) return no(`${where} must be an object`)
  for (const k of Object.keys(v)) if (!keys.includes(k)) no(`${where} has a field that is not allowed: ${k.slice(0, 24)}`)
  for (const k of required) if (!(k in v)) no(`${where} needs ${k}`)
  return v
}
const text = (v: unknown, where: string, max: number, re = /^[^<>&"\\`\u0000-\u001f\u007f-\u009f\u202a-\u202e\u2066-\u2069]+$/): string => {
  if (typeof v !== 'string' || v.length === 0 || v.length > max || !re.test(v)) return no(`${where} must be 1 to ${max} plain characters`)
  return v
}
const int = (v: unknown, where: string, min: number, max: number): number => (typeof v === 'number' && Number.isInteger(v) && v >= min && v <= max ? v : no(`${where} must be a whole number from ${min} to ${max}`))
const real = (v: unknown, where: string, min: number, max: number): number => (typeof v === 'number' && Number.isFinite(v) && v >= min && v <= max ? v : no(`${where} must be a number from ${min} to ${max}`))
const IMAGE = ['svg', 'png'] as const
const ASSET = /^[a-z0-9][a-z0-9-]{0,40}\.(svg|png|woff2)$/
const asset = (v: unknown, where: string, exts: readonly string[], declared: Record<string, unknown>): string => {
  const name = text(v, where, 48, ASSET)
  if (!exts.some((e) => name.endsWith(`.${e}`))) no(`${where} must be a ${exts.map((e) => `.${e}`).join(' or ')} file`)
  if (!(name in declared)) no(`${where} names ${name}, which is not in assets`)
  return name
}
const hex = (v: unknown, where: string): string => (typeof v === 'string' && /^#(?:[0-9a-f]{6})$/i.test(v) ? v : no(`${where} must be a #rrggbb colour`))
const day = (v: unknown, where: string): string => {
  const s = text(v, where, 5, /^(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])$/)
  return s
}

// parseManifest checks the shape alone, and throws a Refusal with the reason.
export function parseManifest(raw: unknown): Manifest {
  const m = strict(raw, 'the manifest', ['schema', 'id', 'name', 'description', 'version', 'extends', 'season', 'tokens', 'pattern', 'art', 'font', 'assets', 'credits'], ['schema', 'id', 'name', 'description', 'version', 'extends', 'assets'])
  if (m.schema !== 1) no('schema must be 1')
  const id = text(m.id, 'id', 32, /^[a-z][a-z0-9-]{1,31}$/)
  if (!isThemeId(m.extends)) no('extends must be a built-in theme')
  const assetsRaw = strict(m.assets, 'assets', Object.keys(isObj(m.assets) ? m.assets : {}))
  if (Object.keys(assetsRaw).length > MAX_ASSETS) no(`more than ${MAX_ASSETS} assets`)
  const assets: Manifest['assets'] = {}
  for (const [name, info] of Object.entries(assetsRaw)) {
    if (!ASSET.test(name)) no(`asset name ${name.slice(0, 24)} is not allowed`)
    assets[name] = { sha256: text(strict(info, `assets.${name}`, ['sha256'], ['sha256']).sha256, `assets.${name}.sha256`, 64, /^[0-9a-f]{64}$/) }
  }
  const out: Manifest = {
    schema: 1,
    id,
    name: text(m.name, 'name', 40),
    description: text(m.description, 'description', 140),
    version: int(m.version, 'version', 1, 9999),
    extends: m.extends as ThemeId,
    assets,
  }
  if (m.season !== undefined) {
    const s = strict(m.season, 'season', ['from', 'to'], ['from', 'to'])
    out.season = { from: day(s.from, 'season.from'), to: day(s.to, 'season.to') }
  }
  if (m.tokens !== undefined) {
    const t = strict(m.tokens, 'tokens', TOKEN_KEYS)
    out.tokens = {}
    for (const k of TOKEN_KEYS) if (k in t) out.tokens[k] = hex(t[k], `tokens.${k}`)
  }
  if (m.pattern !== undefined) {
    const p = strict(m.pattern, 'pattern', ['asset', 'size', 'opacity', 'animation'], ['asset', 'size', 'opacity'])
    if (p.animation !== undefined && p.animation !== 'drift') no('pattern.animation must be drift')
    out.pattern = { asset: asset(p.asset, 'pattern.asset', IMAGE, assets), size: int(p.size, 'pattern.size', 24, 400), opacity: real(p.opacity, 'pattern.opacity', 0.02, 0.2), ...(p.animation ? { animation: 'drift' as const } : {}) }
  }
  if (m.art !== undefined) {
    const a = strict(m.art, 'art', ART_SLOTS)
    out.art = {}
    for (const slot of ART_SLOTS) {
      if (!(slot in a)) continue
      const e = strict(a[slot], `art.${slot}`, ['asset', 'size', 'opacity', 'animation'], ['asset', 'size', 'opacity'])
      if (e.animation !== undefined && !(ANIMATIONS as readonly unknown[]).includes(e.animation)) no(`art.${slot}.animation is not one of ${ANIMATIONS.join(', ')}`)
      out.art[slot] = { asset: asset(e.asset, `art.${slot}.asset`, IMAGE, assets), size: int(e.size, `art.${slot}.size`, 16, SLOT_MAX[slot]), opacity: real(e.opacity, `art.${slot}.opacity`, 0.3, 1), ...(e.animation ? { animation: e.animation as Animation } : {}) }
    }
  }
  if (m.font !== undefined) {
    const f = strict(m.font, 'font', ['asset', 'family', 'use'], ['asset', 'family', 'use'])
    if (f.use !== 'display') no('font.use must be display')
    out.font = { asset: asset(f.asset, 'font.asset', ['woff2'], assets), family: text(f.family, 'font.family', 32, /^[A-Za-z][A-Za-z0-9 ]*$/), use: 'display' }
  }
  if (m.credits !== undefined) out.credits = text(m.credits, 'credits', 140)
  // Every file that is declared is used, so nothing rides along unchecked.
  const used = new Set([out.pattern?.asset, out.font?.asset, ...Object.values(out.art ?? {}).map((a) => a?.asset)].filter(Boolean))
  for (const name of Object.keys(assets)) if (!used.has(name)) no(`asset ${name} is declared but not used`)
  return out
}

// The address of a bundled file: the app's own page (app://omni/), file or dev server, never a script, a data
// or a blob URL, and with nothing in it that could end a CSS string. (The CSP allows fonts
// from 'self' only, so another origin would not load anyway.)
const safeUrl = (u: string) => /^(?:app:\/\/omni\/|file:\/\/|https?:\/\/(?:localhost|127\.0\.0\.1)(?::\d+)?)?\/?[\w./@%-]+$/.test(u) && !/^(?:javascript|data|blob):/i.test(u)

const PNG_SIGNATURE = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]
const toHex = (b: ArrayBuffer) => [...new Uint8Array(b)].map((x) => x.toString(16).padStart(2, '0')).join('')
export const sha256 = async (bytes: Uint8Array) => toHex(await crypto.subtle.digest('SHA-256', bytes as BufferSource))
const b64 = (bytes: Uint8Array) => {
  let s = ''
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return btoa(s)
}

// seasonal, for a date: inside the window, which may wrap the new year.
export function inSeason(season: Manifest['season'], now: Date): boolean {
  if (!season) return false
  const md = `${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`
  return season.from <= season.to ? md >= season.from && md <= season.to : md >= season.from || md <= season.to
}

// patternContrast: text over the worst of the pattern's colours at its opacity, on the
// canvas. A pattern is only ever behind content, and it may not take text below AA.
function checkPattern(m: Manifest, tokens: Tokens, colors: string[]): void {
  const canvas = parseColor(tokens['--canvas'] ?? '')
  if (!m.pattern || !canvas) return
  for (const c of colors) {
    const ink = parseColor(c)
    if (!ink) continue
    const under = over({ ...ink, a: m.pattern.opacity }, canvas)
    const hexUnder = `rgb(${Math.round(under.r)}, ${Math.round(under.g)}, ${Math.round(under.b)})`
    for (const t of ['--text', '--text-2', '--text-3']) {
      const r = ratioOn(tokens[t] ?? '', hexUnder)
      if (r === undefined || r < 4.5) no(`the pattern takes ${t} text below 4.5:1 (${r?.toFixed(2)}) where it is darkest`)
    }
  }
}

// loadSkin validates a manifest and its files, in full, before any of it is used. It
// never throws: a skin that fails comes back with the reason.
export async function loadSkin(raw: unknown, files: SkinFiles): Promise<Loaded> {
  const id = isObj(raw) && typeof raw.id === 'string' ? raw.id.slice(0, 32) : '?'
  try {
    const manifest = parseManifest(raw)
    const skin: Skin = { manifest, svg: {}, png: {}, theme: {} }
    const patternColors: string[] = []
    for (const name of Object.keys(files)) if (!(name in manifest.assets)) no(`the skin carries ${name.slice(0, 48)}, which the manifest does not declare`)
    for (const [name, info] of Object.entries(manifest.assets)) {
      const f = files[name]
      if (!f) no(`${name} is declared but missing`)
      const file = f as SkinFile
      const ext = name.split('.').pop()
      if (ext === 'woff2' && !file.bytes) {
        // The bundled font is referenced by URL; its bytes were checked when the app was built (look.test.ts).
        if (!file.url || !safeUrl(file.url)) no(`${name} has no usable address`)
        skin.fontUrl = file.url
        continue
      }
      const bytes = file.bytes as Uint8Array
      if ((await sha256(bytes)) !== info.sha256) no(`${name} does not match its sha256`)
      if (ext === 'svg') {
        if (bytes.length > MAX_SVG_BYTES) no(`${name} is larger than ${MAX_SVG_BYTES / 1024} KB`)
        const r = sanitizeSvg(new TextDecoder('utf-8', { fatal: true }).decode(bytes))
        if (!r.ok) no(`${name}: ${r.reason}`)
        else {
          skin.svg[name] = r.svg
          if (manifest.pattern?.asset === name) patternColors.push(...r.colors)
        }
      } else if (ext === 'png') {
        if (bytes.length > MAX_PNG_BYTES) no(`${name} is larger than ${MAX_PNG_BYTES / 1024} KB`)
        if (!PNG_SIGNATURE.every((b, i) => bytes[i] === b)) no(`${name} is not a PNG`)
        const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
        if (bytes.length < 33 || view.getUint32(12) !== 0x49484452 || view.getUint32(16) > 512 || view.getUint32(20) > 512) no(`${name} is larger than 512 by 512 pixels`)
        skin.png[name] = `data:image/png;base64,${b64(bytes)}`
      } else {
        if (bytes.length > MAX_FONT_BYTES) no(`${name} is larger than ${MAX_FONT_BYTES / 1024} KB`)
        if (!(bytes[0] === 0x77 && bytes[1] === 0x4f && bytes[2] === 0x46 && bytes[3] === 0x32)) no(`${name} is not a WOFF2 font`)
        if (!file.url || !safeUrl(file.url)) no(`${name} has no usable address`)
        skin.fontUrl = file.url
      }
    }
    const base = themeTokens(manifest.extends)
    skin.theme = { ...base }
    for (const [k, v] of Object.entries(manifest.tokens ?? {})) skin.theme[`--${k}`] = v
    const failed = checkContrast(skin.theme, manifest.extends)
    if (failed.length) no(`${failed[0]?.fg} on ${failed[0]?.bg} is ${failed[0]?.ratio?.toFixed(2)}, under the ${failed[0]?.min}:1 it needs`)
    checkPattern(manifest, skin.theme, patternColors)
    return { ok: true, skin }
  } catch (e) {
    if (e instanceof Refusal) return { ok: false, id, reason: e.message }
    if (e instanceof TypeError || e instanceof RangeError) return { ok: false, id, reason: `a file could not be read: ${e.message}` }
    throw e
  }
}
