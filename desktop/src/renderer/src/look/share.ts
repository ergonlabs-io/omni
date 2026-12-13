import { copyPng } from '../clipboard'
import type { Skin } from './skin'
import { THEMES, type ThemeId } from './themes'

// "Share this look": a card with the look's name, drawn in the look's own colours and art,
// copied to the clipboard as an image. It is made here, from what is on screen, and goes
// nowhere else: no network, no file, no upload.
export function lookName(theme: ThemeId, skin?: Skin): string {
  return skin ? `${skin.manifest.name} skin` : `${THEMES.find((t) => t.id === theme)?.name ?? theme} theme`
}

export const CARD = { width: 1200, height: 630 }

const image = async (src: string): Promise<HTMLImageElement> => {
  const img = new Image()
  img.src = src
  await img.decode()
  return img
}
const svgUri = (svg: string) => `data:image/svg+xml,${encodeURIComponent(svg)}`

export async function drawCard(canvas: HTMLCanvasElement, name: string, skin?: Skin): Promise<void> {
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new Error('no canvas')
  const css = getComputedStyle(document.documentElement)
  const t = (n: string) => css.getPropertyValue(n).trim()
  const family = skin?.manifest.font?.family
  if (family) await document.fonts.load(`24px "${family}"`).catch(() => undefined)
  const { width: W, height: H } = CARD
  canvas.width = W
  canvas.height = H
  const sans = t('--sans') || 'sans-serif'
  const mono = t('--mono') || 'monospace'

  ctx.fillStyle = t('--canvas')
  ctx.fillRect(0, 0, W, H)
  if (skin?.manifest.pattern) {
    const p = skin.manifest.pattern
    const svg = skin.svg[p.asset]
    if (svg) {
      const tile = await image(svgUri(svg))
      ctx.globalAlpha = p.opacity
      for (let x = 0; x < W; x += p.size * 2) for (let y = 0; y < H; y += p.size * 2) ctx.drawImage(tile, x, y, p.size * 2, p.size * 2)
      ctx.globalAlpha = 1
    }
  }
  // sidebar and a mock of a session, so the look is seen in use
  ctx.fillStyle = t('--sidebar')
  ctx.fillRect(0, 0, 300, H)
  ctx.fillStyle = t('--line')
  ctx.fillRect(300, 0, 2, H)
  ctx.fillStyle = t('--selected')
  ctx.beginPath()
  ctx.roundRect(20, 150, 260, 44, 10)
  ctx.fill()
  ctx.fillStyle = t('--text-2')
  ctx.font = `500 20px ${sans}`
  ;['New session', 'order-validation', 'frontend-checkout', 'nightly-cleanup'].forEach((s, i) => ctx.fillText(s, 40, 80 + i * 70 + (i ? 0 : 0)))
  ctx.fillStyle = t('--green')
  ctx.beginPath()
  ctx.arc(262, 172, 6, 0, Math.PI * 2)
  ctx.fill()

  ctx.fillStyle = t('--bubble')
  ctx.beginPath()
  ctx.roundRect(520, 70, 640, 70, 16)
  ctx.fill()
  ctx.fillStyle = t('--text')
  ctx.font = `400 24px ${sans}`
  ctx.fillText('Add a 422 for invalid orders.', 548, 114)
  ctx.fillStyle = t('--text-2')
  ctx.fillText('The handler returns 500 on validation failures,', 340, 210)
  ctx.fillText('so I added a typed error and mapped it to 422.', 340, 246)
  ctx.fillStyle = t('--surface')
  ctx.beginPath()
  ctx.roundRect(340, 290, 820, 70, 12)
  ctx.fill()
  ctx.fillStyle = t('--text-3')
  ctx.font = `400 20px ${mono}`
  ctx.fillText('go test ./api/...   ok', 364, 332)
  ctx.fillStyle = t('--solid')
  ctx.beginPath()
  ctx.roundRect(340, 390, 190, 48, 10)
  ctx.fill()
  ctx.fillStyle = t('--on-solid')
  ctx.font = `600 20px ${sans}`
  ctx.fillText('Looks good', 374, 421)

  if (skin?.manifest.art?.empty) {
    const a = skin.manifest.art.empty
    const svg = skin.svg[a.asset]
    if (svg) ctx.drawImage(await image(svgUri(svg)), 980, 380, 180, 180)
  }
  ctx.fillStyle = t('--text')
  ctx.font = family ? `400 40px "${family}", ${sans}` : `600 40px ${sans}`
  ctx.fillText(name, 340, 540)
  ctx.fillStyle = t('--text-3')
  ctx.font = `400 20px ${sans}`
  ctx.fillText('omni', 340, 578)
}

// copyLook copies the card to the clipboard. It says why when it can't.
export async function copyLook(name: string, skin?: Skin): Promise<{ ok: true } | { ok: false; reason: string }> {
  try {
    const canvas = document.createElement('canvas')
    await drawCard(canvas, name, skin)
    const blob = await new Promise<Blob | null>((done) => canvas.toBlob(done, 'image/png'))
    if (!blob) return { ok: false, reason: 'The card could not be drawn.' }
    await copyPng(blob)
    return { ok: true }
  } catch (e) {
    return { ok: false, reason: e instanceof Error ? e.message : 'The clipboard refused it.' }
  }
}
