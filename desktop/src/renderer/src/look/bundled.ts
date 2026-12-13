import { loadSkin, type Loaded, type SkinFiles } from './skin'

// The skins that ship inside the app, so they arrive with a signed update. Vite puts the
// SVGs in as text and the fonts as files of the bundle (the CSP allows fonts from 'self'
// only), and nothing here reads the network.
const manifests = import.meta.glob('./skins/*/manifest.json', { eager: true, import: 'default' }) as Record<string, unknown>
const svgs = import.meta.glob('./skins/*/*.svg', { eager: true, query: '?raw', import: 'default' }) as Record<string, string>
const fonts = import.meta.glob('./skins/*/*.woff2', { eager: true, query: '?url', import: 'default' }) as Record<string, string>

let loading: Promise<Loaded[]> | undefined

export function bundledSkins(): Promise<Loaded[]> {
  return (loading ??= Promise.all(
    Object.entries(manifests).map(([path, manifest]) => {
      const dir = path.slice(0, path.lastIndexOf('/') + 1)
      const files: SkinFiles = {}
      for (const [p, text] of Object.entries(svgs)) if (p.startsWith(dir)) files[p.slice(dir.length)] = { bytes: new TextEncoder().encode(text) }
      for (const [p, url] of Object.entries(fonts)) if (p.startsWith(dir)) files[p.slice(dir.length)] = { url }
      return loadSkin(manifest, files)
    }),
  ))
}
