import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { checked, scrub, unlock } from '../../main/documentPassword'
import { screen } from '../../main/frames'
import { PasswordAsks } from './PasswordAsk'
import { fileName, FIXTURE_PASSWORD, noticeAsks, opensAgain, takePassword, tryPassword, type PasswordApi } from './passwords'
import { fixturePasswords } from './useScenarioLog'

// A made-up password, for tests only.
const PW = 'fixture-pw-0000'
const hash = `sha256:${'ab'.repeat(32)}`
const ask = { path: '/work/contracts/supplier.pdf', hash }
const notice = (over: object = {}) => ({ kind: 'notice', code: 'document_password', documentAsk: ask, ...over })

describe('asks from the log', () => {
  it('reads document_password notices, once per file', () => {
    const items = [notice(), { kind: 'notice', code: 'turn_started' }, { kind: 'user_message' }, notice({ documentAsk: { ...ask, wrong: true } })]
    expect(noticeAsks(items)).toEqual([{ ...ask, wrong: true }])
    expect(noticeAsks([notice({ documentAsk: { path: 1 } }), notice({ documentAsk: undefined })])).toEqual([])
  })
  it('names the file by its last part', () => {
    expect(fileName('/a/b/supplier.pdf')).toBe('supplier.pdf')
    expect(opensAgain(ask.path)).toBe('supplier.pdf is open. Ask the agent to read it again.')
  })
})

describe('the field', () => {
  it('is emptied the moment it is read', () => {
    const field = { value: PW }
    expect(takePassword(field)).toBe(PW)
    expect(field.value).toBe('')
  })
  it('sends the password to send() only, and keeps words', async () => {
    const sent: unknown[] = []
    const api: PasswordApi = { asks: async () => [], send: async (h, p) => (sent.push([h, p]), { ok: true }) }
    const field = { value: PW }
    const attempt = await tryPassword(api, hash, field)
    expect(attempt).toEqual({ opened: true })
    expect(sent).toEqual([[hash, PW]])
    expect(field.value).toBe('')
    expect(JSON.stringify(attempt)).not.toContain(PW)
  })
  it('keeps the daemon’s sentence for a wrong password, and lets it be tried again', async () => {
    const api = fixturePasswords([ask])
    const wrong = await tryPassword(api, hash, { value: PW })
    expect(wrong).toEqual({ opened: false, problem: expect.stringContaining('didn’t open'), wrong: true })
    expect(JSON.stringify(wrong)).not.toContain(PW)
    expect(await api.asks()).toEqual([ask])
    expect(await tryPassword(api, hash, { value: FIXTURE_PASSWORD })).toEqual({ opened: true })
    expect(await api.asks()).toEqual([])
  })
  it('sends nothing for an empty field', async () => {
    const api: PasswordApi = { asks: async () => [], send: async () => ({ ok: true }) }
    expect((await tryPassword(api, hash, { value: '' })).opened).toBe(false)
  })
})

describe('the form', () => {
  const api: PasswordApi = { asks: async () => [ask], send: async () => ({ ok: true }) }
  it('is a masked field that browsers and password managers leave alone, naming the file', () => {
    // Server rendering runs no effects, so the ask comes from the log.
    const html = renderToStaticMarkup(<PasswordAsks rows={[{ item: notice() }]} api={api} />)
    expect(html).toContain('supplier.pdf')
    expect(html).toContain('type="password"')
    expect(html).toContain('autoComplete="off"')
    expect(html).toContain('data-1p-ignore')
    expect(html).toContain('data-lpignore')
    expect(html).not.toMatch(/value=/)
  })
  it('shows nothing without an ask or without a way to send', () => {
    expect(renderToStaticMarkup(<PasswordAsks rows={[]} api={api} />)).toBe('')
    expect(renderToStaticMarkup(<PasswordAsks rows={[{ item: notice() }]} api={undefined} />)).toBe('')
  })
})

describe('the main process', () => {
  it('checks the shape and never quotes the password', () => {
    expect(checked({ sessionId: 's', hash, password: PW })).toEqual({ sessionId: 's', hash, password: PW })
    for (const bad of [null, { sessionId: '', hash, password: PW }, { sessionId: 's', hash: 'x', password: PW }, { sessionId: 's', hash, password: '' }, { sessionId: 's', hash, password: 'x'.repeat(2000) }]) {
      const why = checked(bad)
      expect(typeof why).toBe('string')
      expect(why).not.toContain(PW)
    }
    expect(scrub(`bad ${PW} here`, PW)).toBe('bad [password] here')
  })
  it('keeps document.password off the shared connection', () => {
    expect(screen(JSON.stringify({ jsonrpc: '2.0', id: 4, method: 'document.password', params: { password: PW } }))).toMatchObject({ refuse: 4 })
    expect(screen(JSON.stringify([{ jsonrpc: '2.0', method: 'document.password' }]))).toMatchObject({ refuse: null })
    expect(screen(JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'document.passwordAsks' }))).toHaveProperty('pass')
  })
  it('turns a failed connection into words without the password', async () => {
    const answer = await unlock(() => Promise.reject(new Error(`could not connect with ${PW}`)), { sessionId: 's', hash, password: PW })
    expect(answer.ok).toBe(false)
    expect(JSON.stringify(answer)).not.toContain(PW)
  })
})
