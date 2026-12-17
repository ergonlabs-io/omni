import type { ChromeInstallResult } from './chromeInstall'

// Why real websites have no browser to run in, as the daemon says (browserSetup's
// chrome): omni's Chrome for Testing isn't installed, or changed.
export type ChromeWant = 'missing' | 'changed'

// What the window shows of omni's browser. Nothing while there is nothing to do; an
// offer to download Chrome for Testing when real websites have no browser; then its
// progress in omni setup's own words.
export type ChromeReady =
  | { state: 'idle' }
  | { state: 'offer'; want: ChromeWant }
  | { state: 'installing'; line?: string }
  | { state: 'ready' }
  | { state: 'failed'; output: string }

// The daemon's answer about its browser (daemon.status's browserSetup), or undefined
// when it can't be asked or is too old to say.
export type BrowserSetup = { on: boolean; chrome?: string }

type Deps = {
  platform: string
  setup(): Promise<BrowserSetup | undefined>
  install(onLine: (line: string) => void): Promise<ChromeInstallResult>
  publish(state: ChromeReady): void
}

const WANTS: readonly string[] = ['missing', 'changed']

// chromeKeeper asks once per app run, when the daemon answers, whether omni's browser
// has something to run real websites in. On a Mac that is only omni's Chrome for
// Testing, never the person's own Chrome, whose links macOS would hand to it. When it
// isn't there the window offers it, about 200 MB, and nothing is downloaded until a
// person presses Download. The download is
// the one version omni pins, checked by size and SHA-256 before it is unpacked, run
// from this process only; the renderer names no command and no argument.
export function chromeKeeper(deps: Deps) {
  let state: ChromeReady = { state: 'idle' }
  let asked = false
  const set = (next: ChromeReady) => {
    state = next
    deps.publish(next)
  }
  return {
    state: () => state,
    // ensure is the daemon answering. Only the first time does anything.
    ensure: async (): Promise<void> => {
      if (asked || deps.platform !== 'darwin') return
      asked = true
      let setup: BrowserSetup | undefined
      try {
        setup = await deps.setup()
      } catch {
        setup = undefined
      }
      if (!setup?.on || !setup.chrome || !WANTS.includes(setup.chrome)) return
      set({ state: 'offer', want: setup.chrome as ChromeWant })
    },
    // download is a person's press on the offer, or on Try again after a failure.
    download: async (): Promise<void> => {
      if (state.state !== 'offer' && state.state !== 'failed') return
      set({ state: 'installing' })
      const result = await deps.install((line) => set({ state: 'installing', line }))
      set(result.ok ? { state: 'ready' } : { state: 'failed', output: result.output })
    },
  }
}
