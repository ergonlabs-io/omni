import type { BrowserWindowConstructorOptions } from 'electron'

// The window's settings and the rules its page is held to. Kept apart from index.ts, and
// free of Electron values, so index.test.ts can check them without a window.

// rendererURL is the dev server to load, if any. A packaged app never takes one from its
// environment: it would load that page with the bridge.
export function rendererURL(env: string | undefined, packaged: boolean): string | undefined {
  if (packaged || !env) return undefined
  return env
}

// What the preload looks for in its arguments, to offer a page the developer's own tools.
export const FROM_SOURCE = '--omni-from-source'

export function windowOptions(preload: string, dark: boolean, packaged = true): BrowserWindowConstructorOptions {
  return {
    width: 1280,
    height: 820,
    minWidth: 640,
    minHeight: 480,
    show: false,
    backgroundColor: dark ? '#17181a' : '#fbfbfa', // --canvas, so a launch doesn't flash
    titleBarStyle: 'hiddenInset',
    trafficLightPosition: { x: 14, y: 15 },
    webPreferences: {
      preload,
      contextIsolation: true,
      sandbox: true,
      nodeIntegration: false,
      nodeIntegrationInWorker: false,
      webSecurity: true,
      allowRunningInsecureContent: false,
      webviewTag: false,
      navigateOnDragDrop: false,
      additionalArguments: packaged ? [] : [FROM_SOURCE],
    },
  }
}

// staysOnPage: the app is one page. A reload of it, or a change of its #hash, stays;
// anything else is refused, and links leave only through open-external.
export function staysOnPage(current: string, target: string): boolean {
  const strip = (u: string) => u.replace(/#.*$/, '')
  return current !== '' && strip(current) === strip(target)
}

// The page asks for no permission: Copy goes through the main process's clipboard
// (clipboard:write-text), as Electron files a clipboard write under clipboard-read. So every
// request is refused without asking (camera, microphone, location, notifications, the
// clipboard, devices...), and every check says no.
export const permits = (_permission: string, _origin: string): boolean => false

// What a clipboard write may carry: text, or a PNG, of a sensible size.
export const CLIPBOARD_MAX = 32 * 1024 * 1024
const PNG = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]
export const clipboardText = (text: unknown): string | undefined => (typeof text === 'string' && text.length <= CLIPBOARD_MAX ? text : undefined)
export function clipboardPng(png: unknown): Uint8Array | undefined {
  if (!(png instanceof Uint8Array) || png.length > CLIPBOARD_MAX || png.length < PNG.length) return undefined
  return PNG.every((b, i) => png[i] === b) ? png : undefined
}

// externalURL is the address open-external may hand the system: an https URL, nothing else.
export function externalURL(url: unknown): string | undefined {
  if (typeof url !== 'string') return undefined
  let parsed: URL
  try {
    parsed = new URL(url)
  } catch {
    return undefined
  }
  if (parsed.protocol !== 'https:' || !parsed.hostname || parsed.username || parsed.password) return undefined
  return parsed.href
}
