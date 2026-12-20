import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { fold, helperOf, METHODS, screen } from './frames'

const req = (method: string, params: object = {}, id = 3) => JSON.stringify({ jsonrpc: '2.0', id, method, params })

describe('the calls the window may make', () => {
  // The whole list, so a call added to it is added here too, on purpose.
  it('is exactly these', () => {
    expect([...METHODS].sort()).toEqual(
      [
        'agent.link', 'agent.status', 'approval.decide', 'artifact.begin', 'artifact.check', 'artifact.discard', 'artifact.finish', 'artifact.write',
        'browser.back', 'browser.closeTab', 'browser.forward', 'browser.handBack', 'browser.input', 'browser.navigate', 'browser.open', 'browser.popOut',
        'browser.reload', 'browser.resize', 'browser.selectTab', 'browser.signIns', 'browser.signOut', 'browser.takeover', 'browser.unwatch', 'browser.watch',
        'budget.setDayCap', 'daemon.hello', 'daemon.setModel', 'daemon.settings', 'daemon.status', 'daemon.unwatch', 'daemon.watch',
        'document.pages', 'document.passwordAsks', 'gateway.list', 'gateway.refresh', 'gateway.remove', 'gateway.save', 'gateway.select', 'gateway.test',
        'key.list', 'key.remove', 'key.scope', 'mcpAuth.begin', 'mcpAuth.cancel', 'mcpAuth.list', 'mcpAuth.open', 'mcpAuth.signOut', 'mcpAuth.status',
        'model.list', 'model.refresh', 'project.clearBrowser', 'project.config.get', 'project.config.history', 'project.config.replace', 'project.config.set',
        'project.config.unset', 'project.list', 'project.resolve', 'schedule.create', 'schedule.delete', 'schedule.list', 'schedule.update',
        'session.create', 'session.interrupt', 'session.killWriter', 'session.models', 'session.read', 'session.readCapture', 'session.resolve',
        'session.resume', 'session.revert', 'session.search', 'session.setModel', 'session.stop', 'session.submit', 'session.subscribe', 'session.unsubscribe',
      ].sort(),
    )
  })

  // Every call the renderer's code names is on the list, so none is dropped unseen.
  it('holds every call the renderer makes', () => {
    const root = join(__dirname, '../renderer/src')
    const files = readdirSync(root, { recursive: true, encoding: 'utf8' }).filter((f) => /\.tsx?$/.test(f) && !/\.test\./.test(f))
    const named = new Set<string>()
    for (const f of files) {
      for (const [, m] of readFileSync(join(root, f), 'utf8').matchAll(/\.call\(\s*['"]([a-zA-Z.]+)['"]/g)) named.add(m!)
    }
    expect(named.size).toBeGreaterThan(40)
    expect([...named].filter((m) => !METHODS.has(m))).toEqual([])
  })
})

describe('screen', () => {
  it('passes a listed call, written again as it was read', () => {
    const s = screen('{"jsonrpc":"2.0","id":3,"method":"session.\\u0073ubmit","params":{"text":"hi"}}')
    expect(s).toEqual({ pass: req('session.submit', { text: 'hi' }), call: { id: 3, method: 'session.submit', params: { text: 'hi' } } })
  })

  it('refuses what the window doesn’t call, answering so nothing hangs', () => {
    for (const m of ['key.add', 'gateway.setKey', 'document.password', 'approval.confirm', 'approval.authenticate', 'approval.challenge', 'gateway.setCerts', 'session.grantNetwork', 'mcpAuth.setEnv', 'client.register', 'Session.Submit']) {
      expect(screen(req(m)), m).toMatchObject({ refuse: 3 })
    }
    expect(screen(req('key.add'))).toMatchObject({ message: expect.stringMatching(/key call/) })
    expect(screen(req('approval.confirm'))).toMatchObject({ message: expect.stringMatching(/approval/) })
  })

  it('refuses a frame the daemon could read another way', () => {
    // Go's decoder takes keys without case: Method would be read as method.
    expect(screen('{"jsonrpc":"2.0","id":3,"method":"daemon.status","Method":"gateway.setKey"}')).toMatchObject({ refuse: 3 })
    expect(screen('{"jsonrpc":"2.0","id":3,"method":"daemon.status","paramſ":{}}')).toMatchObject({ refuse: 3 })
    expect(screen(req('gateway.save', { credential: 'key', Credential: 'helper' }))).toMatchObject({ refuse: 3 })
    expect(screen(req('project.config.replace', { settings: 'a', ſettings: 'b' }))).toMatchObject({ refuse: 3 })
    expect(screen('{"jsonrpc":"2.0","id":"3","method":"daemon.status"}')).toMatchObject({ refuse: null })
  })

  it('drops what it can’t read, and batches', () => {
    expect(screen('{"method":"daemon.status"')).toEqual({ refuse: null, message: expect.any(String) })
    expect(screen(`[${req('daemon.status')}]`)).toMatchObject({ refuse: null })
    expect(screen(req('daemon.status', [] as unknown as object))).toMatchObject({ refuse: 3 })
  })

  it('has every gateway save checked against the daemon’s list', () => {
    expect(screen(req('gateway.save', { name: 'g', helper: ['/bin/sh', '-c', 'x'] }))).toMatchObject({ ask: 'gateway' })
    expect(screen(req('gateway.save', { name: 'g', credential: 'key' }))).toMatchObject({ ask: 'gateway' })
  })

  // A yes goes on only after a press (daemon.ts); a plain no needs none.
  it('holds a yes to an approval for a press, and passes a plain no', () => {
    expect(screen(req('approval.decide', { approvalId: 'a', decision: 'allow_once' }))).toMatchObject({ ask: 'press' })
    expect(screen(req('approval.decide', { approvalId: 'a', Decision: 'allow_always' }))).toMatchObject({ ask: 'press' })
    expect(screen(req('approval.decide', { approvalId: 'a', decision: 'reject_once', response: { x: 1 } }))).toMatchObject({ ask: 'press' })
    expect(screen(req('approval.decide', { approvalId: 'a', decision: 'reject_always', amendPolicy: {} }))).toMatchObject({ ask: 'press' })
    expect(screen(req('approval.decide', { approvalId: 'a' }))).toMatchObject({ ask: 'press' })
    expect(screen(req('approval.decide', { approvalId: 'a', decision: 'reject_once', message: 'no' }))).toHaveProperty('pass')
  })

  it('asks before a settings change that says yes to loosening, however it is spelled', () => {
    for (const confirm of ['confirm', 'Confirm', 'CONFIRM']) {
      expect(screen(req('project.config.set', { key: 'k', value: 'v', ifRev: 1, [confirm]: true }))).toMatchObject({ ask: 'loosen' })
    }
    expect(screen(req('project.config.set', { key: 'k', value: 'v', ifRev: 1, confirm: false }))).toHaveProperty('pass')
    // The window never calls project.update, whose folders change had no ask.
    expect(screen(req('project.update', { projectId: 'p', folders: [{ path: '/', access: 'rw' }] }))).toMatchObject({ refuse: 3 })
  })
})

describe('fold and helperOf', () => {
  it('folds as Go does', () => {
    expect(fold('\u212aey')).toBe('key')
    expect(fold('ſettings')).toBe('settings')
  })
  it('reads the program', () => {
    expect(helperOf({ helper: ['/bin/sh', '-c', 'x'] })).toEqual(['/bin/sh', '-c', 'x'])
    expect(helperOf({ helper: null, credential: 'key' })).toBeUndefined()
    expect(helperOf({ helper: [] })).toBeUndefined()
  })
})
