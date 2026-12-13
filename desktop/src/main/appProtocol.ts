import { readFile } from 'node:fs/promises'
import { extname, isAbsolute, join, relative, resolve, sep } from 'node:path'
import { CSP } from './csp'

// The built page is served from app://omni/, a scheme of the app's own, and not from
// file://. A file:// page needs Electron's extra file privileges (the
// grantFileProtocolExtraPrivileges fuse) for its module scripts and its worker, and with
// them it could read any file:// URL. This scheme serves the renderer's folder and nothing
// else, and every answer carries the content policy.
export const SCHEME = 'app'
export const ORIGIN = `${SCHEME}://omni`
export const PAGE_URL = `${ORIGIN}/index.html`

// What index.ts registers before the app is ready: a standard, secure origin, so 'self'
// in the policy means this one, module scripts and the worker load from it, and the page
// keeps its storage.
export const PRIVILEGES = { standard: true, secure: true, supportFetchAPI: true, codeCache: true } as const

const TYPES: Record<string, string> = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
}

// assetPath is the file an app://omni/ URL names inside root, or undefined for any other
// address, a path that leaves root, or a kind of file the page doesn't have.
export function assetPath(root: string, url: string): string | undefined {
  let parsed: URL
  try {
    parsed = new URL(url)
  } catch {
    return undefined
  }
  if (`${parsed.protocol}//${parsed.host}` !== ORIGIN) return undefined
  let path: string
  try {
    path = decodeURIComponent(parsed.pathname)
  } catch {
    return undefined
  }
  if (path.includes('\0') || path.includes('\\')) return undefined
  if (path === '/' || path === '') path = '/index.html'
  const file = resolve(root, `.${path}`)
  const inside = relative(resolve(root), file)
  if (!inside || inside === '..' || inside.startsWith(`..${sep}`) || isAbsolute(inside)) return undefined
  if (!TYPES[extname(file).toLowerCase()]) return undefined
  return file
}

const answer = (status: number, body: BodyInit | null, type = 'text/plain; charset=utf-8') =>
  new Response(body, {
    status,
    headers: { 'Content-Type': type, 'Content-Security-Policy': CSP, 'X-Content-Type-Options': 'nosniff', 'Cache-Control': 'no-store' },
  })

// serveAsset answers one request on the scheme.
export async function serveAsset(root: string, url: string, read: (path: string) => Promise<Uint8Array> = readFile): Promise<Response> {
  const file = assetPath(root, url)
  if (!file) return answer(404, 'Not found')
  let body: Uint8Array
  try {
    body = await read(file)
  } catch {
    return answer(404, 'Not found')
  }
  return answer(200, body as BodyInit, TYPES[extname(file).toLowerCase()])
}

export const rendererRoot = (mainDir: string) => join(mainDir, '../renderer')
