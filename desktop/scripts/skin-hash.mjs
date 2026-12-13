// Fills a skin's `assets` with the sha256 of every file it uses, so a manifest names exactly
// the bytes it was made with. Run after changing any art:
//   node scripts/skin-hash.mjs src/renderer/src/look/skins/<id>   (or no argument for all)
import { createHash } from 'node:crypto'
import { readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'

const root = resolve(import.meta.dirname, '../src/renderer/src/look/skins')
const dirs = process.argv[2] ? [resolve(process.argv[2])] : readdirSync(root).map((d) => join(root, d)).filter((d) => statSync(d).isDirectory())
for (const dir of dirs) {
  const path = join(dir, 'manifest.json')
  const m = JSON.parse(readFileSync(path, 'utf8'))
  const used = new Set([m.pattern?.asset, m.font?.asset, ...Object.values(m.art ?? {}).map((a) => a.asset)].filter(Boolean))
  m.assets = Object.fromEntries([...used].sort().map((f) => [f, { sha256: createHash('sha256').update(readFileSync(join(dir, f))).digest('hex') }]))
  writeFileSync(path, `${JSON.stringify(m, null, 2)}\n`)
  console.log(m.id, [...used].join(' '))
}
