import { afterEach, describe, expect, it, vi } from 'vitest'
import { RpcError, type OmniClient } from '@ergonlabs/omni-client'
import { browserAgeNotice, chromeNotInstalled } from './browser'
import { browserApi } from './browserApi'

afterEach(() => vi.unstubAllGlobals())

describe('Chrome for Testing notices', () => {
  it('recognizes only the daemon’s missing Chrome error code', () => {
    expect(chromeNotInstalled(new RpcError(-32000, 'Install Chrome.', { code: 'chrome_not_installed' }))).toBe(true)
    expect(chromeNotInstalled(new RpcError(-32000, 'chrome_not_installed', { code: 'browser_refused' }))).toBe(false)
    expect(chromeNotInstalled(new RpcError(-32000, 'No Chrome.', undefined))).toBe(false)
    expect(chromeNotInstalled(new Error('chrome_not_installed'))).toBe(false)
    expect(chromeNotInstalled(null)).toBe(false)
  })

  it('keeps old daemons and a recent browser quiet', () => {
    expect(browserAgeNotice(undefined)).toBeUndefined()
    expect(browserAgeNotice(null)).toBeUndefined()
    expect(browserAgeNotice({ days: 3, warn: false, stop: false })).toBeUndefined()
  })

  it('warns with the age and security fixes, without saying sign-ins go', () => {
    const notice = browserAgeNotice({ days: 65, warn: true, stop: false })!
    expect(notice).toContain('65 days old')
    expect(notice).toContain('A newer omni carries security fixes.')
    expect(notice).not.toContain('Sign-ins')
  })

  it('gives the stop notice priority, even if warn is false', () => {
    for (const warn of [false, true]) {
      const notice = browserAgeNotice({ days: 100, warn, stop: true })!
      expect(notice).toContain('100 days old')
      expect(notice).toContain('Sign-ins are no longer kept and go when the browser next starts.')
    }
  })
})

describe('the browser’s project calls', () => {
  it('clears the session’s project using ProjectRef, then can reload sign-ins by session', async () => {
    const call = vi.fn().mockResolvedValue({})
    const api = browserApi({ call } as unknown as OmniClient, 'session', 'project')
    expect(call).not.toHaveBeenCalled()
    await api.clearBrowser()
    await api.signIns()
    expect(call.mock.calls).toEqual([
      ['project.clearBrowser', { projectId: 'project' }],
      ['browser.signIns', { sessionId: 'session' }],
    ])
  })

  it('sends nothing if there is no project', async () => {
    const call = vi.fn()
    await expect(browserApi({ call } as unknown as OmniClient, 'session').clearBrowser()).rejects.toThrow('no project browser')
    expect(call).not.toHaveBeenCalled()
  })

  it('offers no install outside the macOS bridge', () => {
    expect(browserApi({} as OmniClient, 'session').installChrome).toBeUndefined()
    vi.stubGlobal('window', { omni: { chrome: { available: false } } })
    expect(browserApi({} as OmniClient, 'session').installChrome).toBeUndefined()
  })
})

describe('the browser’s install bridge', () => {
  it.each([false, true])('subscribes only when asked and removes the output listener after a rejection: %s', async (reject) => {
    const stop = vi.fn()
    let output!: (line: string) => void
    const install = vi.fn(async () => {
      output('Downloading 50%')
      if (reject) throw new Error('The window closed.')
      return { ok: true, output: 'Installed.' }
    })
    const onOutput = vi.fn((listener: (line: string) => void) => { output = listener; return stop })
    vi.stubGlobal('window', { omni: { chrome: { available: true, install, onOutput } } })
    const api = browserApi({} as OmniClient, 'session')
    expect(install).not.toHaveBeenCalled()
    expect(onOutput).not.toHaveBeenCalled()
    const lines = vi.fn()
    const pending = api.installChrome!(lines)
    if (reject) await expect(pending).rejects.toThrow('The window closed.')
    else expect(await pending).toEqual({ ok: true, output: 'Installed.' })
    expect(lines).toHaveBeenCalledWith('Downloading 50%')
    expect(stop).toHaveBeenCalledOnce()
  })
})
