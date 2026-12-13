import { readFileSync, renameSync, writeFileSync } from 'node:fs'
import { cleanPrefs, DEFAULT_PREFS, type Prefs } from './prefs'

// Apart from prefs.ts, which the renderer imports and which can't touch the disk.
export function loadPrefs(path: string): Prefs {
  try {
    return cleanPrefs(JSON.parse(readFileSync(path, 'utf8')))
  } catch {
    return DEFAULT_PREFS // a first run, or a file nothing can read
  }
}

export function savePrefs(path: string, prefs: Prefs): void {
  const tmp = `${path}.tmp`
  writeFileSync(tmp, JSON.stringify(prefs, null, 2))
  renameSync(tmp, path)
}
