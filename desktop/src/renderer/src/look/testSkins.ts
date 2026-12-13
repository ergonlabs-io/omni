import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { loadSkin, type Loaded, type Skin, type SkinFiles } from './skin'

// The bundled skins read from disk, with the font's real bytes, so what the build
// ships is checked in full.
export const SKINS_DIR = join(import.meta.dirname, 'skins')

export function readSkinFiles(id: string): { manifest: unknown; files: SkinFiles } {
  const dir = join(SKINS_DIR, id)
  const files: SkinFiles = {}
  for (const f of readdirSync(dir)) if (f !== 'manifest.json') files[f] = { bytes: new Uint8Array(readFileSync(join(dir, f))), url: `/assets/${f}` }
  return { manifest: JSON.parse(readFileSync(join(dir, 'manifest.json'), 'utf8')), files }
}

export async function bundled(): Promise<{ loaded: Loaded[]; skins: Skin[] }> {
  const ids = readdirSync(SKINS_DIR).filter((d) => !d.includes('.'))
  const loaded = await Promise.all(ids.map((id) => { const { manifest, files } = readSkinFiles(id); return loadSkin(manifest, files) }))
  return { loaded, skins: loaded.flatMap((l) => (l.ok ? [l.skin] : [])) }
}
