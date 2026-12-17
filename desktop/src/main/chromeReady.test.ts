import { describe, expect, it } from 'vitest'
import { chromeKeeper, type ChromeReady } from './chromeReady'

function keeper(setup: { on: boolean; chrome?: string } | undefined, results: { ok: boolean; output: string }[], platform = 'darwin') {
  const states: ChromeReady[] = []
  let installs = 0
  const k = chromeKeeper({
    platform,
    setup: async () => setup,
    install: async (onLine) => {
      installs++
      onLine('Downloaded 20 of 200 MB.')
      return results.shift() ?? { ok: true, output: '' }
    },
    publish: (s) => states.push(s),
  })
  return { k, states, installs: () => installs }
}

describe('chromeKeeper', () => {
  it('offers Chrome for Testing once, and downloads nothing until a person presses Download', async () => {
    const { k, states, installs } = keeper({ on: true, chrome: 'missing' }, [{ ok: true, output: 'installed' }])
    await k.ensure()
    await k.ensure()
    expect(installs()).toBe(0)
    expect(states).toEqual([{ state: 'offer', want: 'missing' }])
    await k.download()
    expect(installs()).toBe(1)
    expect(states.slice(1)).toEqual([{ state: 'installing' }, { state: 'installing', line: 'Downloaded 20 of 200 MB.' }, { state: 'ready' }])
    await k.download()
    expect(installs()).toBe(1)
  })

  it('offers it again over one that changed', async () => {
    for (const chrome of ['changed']) {
      const { k, installs } = keeper({ on: true, chrome }, [])
      await k.ensure()
      expect(k.state()).toEqual({ state: 'offer', want: chrome })
      expect(installs()).toBe(0)
    }
  })

  it('offers nothing when the browser is off, has a browser, the daemon says nothing, or not on a Mac', async () => {
    for (const [setup, platform] of [
      [{ on: false }, 'darwin'],
      [{ on: true, chrome: 'installed' }, 'darwin'],
      [{ on: true }, 'darwin'],
      [{ on: true, chrome: 'something new' }, 'darwin'],
      [undefined, 'darwin'],
      [{ on: true, chrome: 'missing' }, 'linux'],
    ] as const) {
      const { k, states, installs } = keeper(setup, [], platform)
      await k.ensure()
      await k.download()
      expect(installs()).toBe(0)
      expect(states).toEqual([])
      expect(k.state()).toEqual({ state: 'idle' })
    }
  })

  it('downloads again only after a failure, when asked', async () => {
    const { k, installs } = keeper({ on: true, chrome: 'missing' }, [{ ok: false, output: 'no network' }, { ok: true, output: '' }])
    await k.ensure()
    await k.download()
    expect(k.state()).toEqual({ state: 'failed', output: 'no network' })
    await k.download()
    expect(installs()).toBe(2)
    expect(k.state()).toEqual({ state: 'ready' })
  })
})
