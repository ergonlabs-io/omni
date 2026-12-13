import { ANIMATIONS, ART_SLOTS, type Animation, type ArtSlot, type Skin } from './skin'

// compileSkin turns a validated skin into a stylesheet. The templates are this app's; the
// skin supplies only numbers, enum names, colours that passed #rrggbb, a font family that
// passed a letters-and-spaces check, and data: URIs the loader built. It cannot name a
// selector, a property or a URL of its own. Everything is scoped to the root's data-skin.
// Art is drawn as a background on a pseudo-element with no content, so it has no place in
// the accessibility tree, takes no pointer events, and sits in a slot the app keeps clear.

const uri = (svg: string) => `url("data:image/svg+xml,${encodeURIComponent(svg)}")`
// A skin's picture as a CSS value: an SVG the sanitiser rebuilt, or a PNG the loader checked.
const picture = (skin: Skin, name: string): string | undefined => {
  const svg = skin.svg[name]
  const png = skin.png[name]
  return svg ? uri(svg) : png ? `url("${png}")` : undefined
}

// Where each slot draws. All of them are ::before/::after of things the app already has.
const SLOT: Record<ArtSlot, (size: number) => { selector: string; rules: string }> = {
  sidebar: (s) => ({ selector: '.side-bar::before', rules: `position:absolute;left:84px;top:${Math.round((44 - s) / 2)}px;width:${s}px;height:${s}px;` }),
  empty: (s) => ({ selector: '.home-col.start::after', rules: `display:block;width:${s}px;height:${s}px;margin-top:var(--s4);` }),
  composer: (s) => ({ selector: '.comp-col::after', rules: `position:absolute;right:56px;top:-${Math.round(s * 0.62)}px;width:${s}px;height:${s}px;` }),
}

const KEYFRAMES: Record<Animation, (o: number) => { frames: string; timing: string }> = {
  float: () => ({ frames: '50%{transform:translateY(-3px)}', timing: '4.5s ease-in-out infinite' }),
  twinkle: (o) => ({ frames: `50%{opacity:${(o * 0.45).toFixed(2)}}`, timing: '2.6s ease-in-out infinite' }),
  flicker: (o) => ({ frames: `0%,100%{opacity:${o}}18%{opacity:${(o * 0.7).toFixed(2)}}32%{opacity:${o}}61%{opacity:${(o * 0.82).toFixed(2)}}`, timing: '3.4s steps(1) infinite' }),
  sway: () => ({ frames: '0%,100%{transform:rotate(-4deg)}50%{transform:rotate(4deg)}', timing: '5s ease-in-out infinite' }),
  drift: () => ({ frames: '50%{transform:translateX(5px)}', timing: '7s ease-in-out infinite' }),
}

export function compileSkin(skin: Skin): string {
  const m = skin.manifest
  const root = `html[data-skin="${m.id}"]`
  const calm: string[] = []
  const lively: string[] = []
  const frames: string[] = []

  for (const [k, v] of Object.entries(m.tokens ?? {})) calm.push(`${root}{--${k}:${v}}`)

  if (m.font && skin.fontUrl) {
    calm.push(`@font-face{font-family:"${m.font.family}";src:url("${skin.fontUrl}") format("woff2");font-display:swap}`)
    calm.push(`${root} h1,${root} h2,${root} h3,${root} .set-head h3{font-family:"${m.font.family}",var(--sans);font-synthesis:none;letter-spacing:.02em}`)
  }

  if (m.pattern) {
    const p = m.pattern
    const img = picture(skin, p.asset)
    if (img) {
      // Behind everything (z-index -1, above only the canvas colour), and larger than the
      // window by one tile so that its drift loops without a seam.
      calm.push(`${root} body::before{content:"";position:fixed;inset:-${p.size}px;z-index:-1;pointer-events:none;opacity:${p.opacity};background-image:${img};background-size:${p.size}px ${p.size}px}`)
      if (p.animation) {
        frames.push(`@keyframes skin-drift{to{transform:translate(${p.size}px,${p.size}px)}}`)
        lively.push(`${root} body::before{animation:skin-drift 90s linear infinite;will-change:transform}`)
      }
    }
  }

  for (const slot of ART_SLOTS) {
    const art = m.art?.[slot]
    const img = art && picture(skin, art.asset)
    if (!art || !img) continue
    const { selector, rules } = SLOT[slot](art.size)
    if (slot === 'sidebar') calm.push(`${root} .side-bar{position:relative}`)
    calm.push(`${root} ${selector}{content:"";pointer-events:none;opacity:${art.opacity};background:${img} center/contain no-repeat;${rules}}`)
    if (art.animation && (ANIMATIONS as readonly string[]).includes(art.animation)) {
      const k = KEYFRAMES[art.animation](art.opacity)
      frames.push(`@keyframes skin-${slot}{${k.frames}}`)
      lively.push(`${root} ${selector}{animation:skin-${slot} ${k.timing}}`)
    }
  }

  return [
    ...calm,
    ...frames,
    // Only where nobody has asked for less motion: the OS setting, or Reduce motion in Settings.
    `@media (prefers-reduced-motion:no-preference){${lively.map((r) => r.replace(/^html\[/, 'html:not([data-motion="reduce"])[')).join('')}}`,
  ].join('\n')
}
