import { renderToStaticMarkup } from 'react-dom/server'
import type { KeyListResult, ModelListResult, ProviderKey } from '@ergonlabs/omni-client'
import { describe, expect, it } from 'vitest'
import { projects } from '../../fixtures/app'
import { fixtureKeys, keyFixtures } from '../../fixtures/settings'
import type { KeyAddAnswer, KeyAddInput } from '../../main/keyAdd'
import { covers, disableIn, dollars, enableIn, everyProject, fixNow, keyFix, onlyIn, providerRows, scopeWords, submitKey, takeKey, type KeysApi } from './keys'
import { KeyFixRow } from './KeyFix'
import { AddKey, CapOffer, ConfigRow, KeyRow } from './Providers'

// A fake key. Every test that types one checks it's gone from what the page keeps.
const KEY = 'sk-test-c519-1111111111111111111111111111'

const key = (over: Partial<ProviderKey> = {}): ProviderKey => ({ provider: 'anthropic', added: true, allProjects: false, projects: [{ id: 'prj_1', name: 'shop-api' }], ...over })
const nothing = async () => {}

describe('rows', () => {
  it('has one row per provider omni keeps keys for, then the catalog’s others, and no gateways', () => {
    const models = {
      providers: [
        { name: 'anthropic', kind: 'family', label: 'Anthropic', state: 'held', list: 'config' },
        { name: 'ollama', kind: 'backend', label: 'ollama', state: 'ready', list: 'listed' },
        { name: 'acme', kind: 'gateway', label: 'acme', state: 'ready', list: 'listed' },
      ],
    } as ModelListResult
    const rows = providerRows(keyFixtures.none, models)
    expect(rows.map((r) => [r.kind, r.label])).toEqual([
      ['key', 'Anthropic'],
      ['key', 'OpenAI'],
      ['config', 'ollama'],
    ])
  })

  it('says plainly what a key covers', () => {
    expect(scopeWords(key({ added: false }))).toBe('No key')
    expect(scopeWords(key({ allProjects: true }))).toBe('Every project')
    expect(scopeWords(key({ projects: [] }))).toBe('No project yet')
    expect(scopeWords(key({ projects: [{ id: 'prj_1' }, { id: 'prj_2' }] }), projects)).toBe('shop-api and website')
    expect(scopeWords(key({ projects: [{ id: 'a', name: 'a' }, { id: 'b', name: 'b' }, { id: 'c', name: 'c' }] }))).toBe('a, b and c')
  })
})

describe('enable and disable', () => {
  it('says the whole scope each time', () => {
    const k = key()
    expect(covers(k, 'prj_1')).toBe(true)
    expect(covers(k, 'prj_2')).toBe(false)
    expect(enableIn(k, 'prj_2')).toEqual({ provider: 'anthropic', projects: ['prj_1', 'prj_2'] })
    expect(enableIn(k, 'prj_1')).toEqual({ provider: 'anthropic', projects: ['prj_1'] })
    expect(disableIn(k, 'prj_1')).toEqual({ provider: 'anthropic', projects: [] })
    expect(everyProject(k)).toEqual({ provider: 'anthropic', allProjects: true })
    expect(onlyIn(key({ allProjects: true }), 'prj_2')).toEqual({ provider: 'anthropic', projects: ['prj_2'] })
    // With no project at hand, narrowing covers none rather than guessing one.
    expect(onlyIn(key({ allProjects: true }), undefined)).toEqual({ provider: 'anthropic', projects: [] })
  })

  it('goes through key.scope and remove through key.remove', async () => {
    const api = fixtureKeys('one')
    await api.scope(enableIn(key(), 'prj_2'))
    expect(scopeWords(((await api.list()).keys ?? [])[0] as ProviderKey)).toBe('shop-api and website')
    await api.scope(disableIn(((await api.list()).keys ?? [])[0] as ProviderKey, 'prj_1'))
    expect(scopeWords(((await api.list()).keys ?? [])[0] as ProviderKey)).toBe('website')
    await api.remove('anthropic')
    expect(((await api.list()).keys ?? [])[0]?.added).toBe(false)
  })
})

describe('adding a key', () => {
  const sending = () => {
    const got: KeyAddInput[] = []
    const add = async (input: KeyAddInput): Promise<KeyAddAnswer> => {
      got.push({ ...input })
      return { ok: true, result: { key: key({ provider: input.provider, allProjects: !!input.allProjects }), first: true, budget: { limits: {}, lines: [] } } }
    }
    return { add, got }
  }

  it('reads the field once, empties it, and keeps nothing of the key', async () => {
    const { add, got } = sending()
    const field = { value: KEY }
    const kept = await submitKey(add, { provider: 'anthropic', scope: 'project', project: 'prj_1' }, field)
    expect(field.value).toBe('')
    expect(got).toEqual([{ provider: 'anthropic', key: KEY, projects: ['prj_1'] }])
    expect(kept.result?.key.added).toBe(true)
    expect(JSON.stringify(kept)).not.toContain(KEY)
  })

  it('this project is the default, and every project is a choice', async () => {
    const { add, got } = sending()
    await submitKey(add, { provider: 'openai', scope: 'all', project: 'prj_1' }, { value: KEY })
    expect(got[0]).toEqual({ provider: 'openai', key: KEY, allProjects: true })
  })

  it('empties the field even when nothing is sent', async () => {
    const { add, got } = sending()
    const field = { value: KEY }
    expect(await submitKey(add, { provider: 'anthropic', scope: 'project' }, field)).toEqual({ problem: 'Choose a project, or every project.' })
    expect(field.value).toBe('')
    expect(got).toHaveLength(0)
  })

  it('keeps no key from a refusal that quotes it', async () => {
    const add = async (): Promise<KeyAddAnswer> => ({ ok: false, problem: `refused ${KEY}` })
    const kept = await submitKey(add, { provider: 'anthropic', scope: 'all' }, { value: KEY })
    expect(JSON.stringify(kept)).not.toContain(KEY)
    expect(kept.problem).toBeTruthy()
  })

  it('keeps no key when the bridge throws one back', async () => {
    const add = async (): Promise<KeyAddAnswer> => Promise.reject(new Error(KEY))
    expect(JSON.stringify(await submitKey(add, { provider: 'anthropic', scope: 'all' }, { value: KEY }))).not.toContain(KEY)
  })

  it('takeKey leaves the field empty', () => {
    const field = { value: KEY }
    expect(takeKey(field)).toBe(KEY)
    expect(field.value).toBe('')
    expect(takeKey(null)).toBe('')
  })

  it('leaves the fixture daemon’s list without the key', async () => {
    const api = fixtureKeys('none')
    const kept = await submitKey(api.add, { provider: 'anthropic', scope: 'project', project: 'prj_1' }, { value: KEY })
    expect(kept.result?.first).toBe(true)
    expect(JSON.stringify(await api.list())).not.toContain(KEY)
    expect(JSON.stringify(kept)).not.toContain(KEY)
  })

  it('draws a masked field with no value in it', () => {
    const html = renderToStaticMarkup(<AddKey api={fixtureKeys('none')} provider="anthropic" label="Anthropic" replacing={false} project="prj_1" projects={projects} onCancel={nothing} onAdded={nothing} />)
    expect(html).toContain('type="password"')
    expect(html).toContain('autoComplete="off"')
    expect(html).not.toMatch(/type="password"[^>]*value=/)
    expect(html).toContain('This project (shop-api)')
    expect(html).toContain('Every project')
  })

  it('asks for a project when none is open, rather than guessing', () => {
    const html = renderToStaticMarkup(<AddKey api={fixtureKeys('none')} provider="anthropic" label="Anthropic" replacing={false} projects={projects} onCancel={nothing} onAdded={nothing} />)
    expect(html).toContain('Choose one')
    expect(html).toMatch(/<button[^>]*type="submit"[^>]*disabled/)
  })
})

describe('a row', () => {
  const row = (k: ProviderKey) => ({ kind: 'key' as const, name: k.provider, label: 'Anthropic', key: k })
  const draw = (k: ProviderKey, project?: string) =>
    renderToStaticMarkup(<KeyRow row={row(k)} api={fixtureKeys('one')} project={project} projects={projects} adding={false} onAdd={nothing} onCancel={nothing} onAdded={nothing} onChange={nothing} />)

  it('shows its scope and what can change it', () => {
    const html = draw(key(), 'prj_1')
    expect(html).toContain('Key added')
    expect(html).toContain('shop-api')
    expect(html).toContain('Disable in shop-api')
    expect(html).toContain('Every project')
    expect(html).toContain('Remove')
    expect(draw(key(), 'prj_2')).toContain('Enable in website')
    expect(draw(key({ allProjects: true, projects: [] }), 'prj_2')).toContain('Only website')
  })

  it('defaults a new key to every project only when there are none', () => {
    const form = (noProjects: boolean, project?: string) =>
      renderToStaticMarkup(<AddKey api={fixtureKeys('one')} provider="anthropic" label="Anthropic" replacing={false} project={project} projects={[]} noProjects={noProjects} onCancel={nothing} onAdded={nothing} />)
    const checked = (html: string) => /<button[^>]*(?:aria-checked="true"|aria-pressed="true"|class="on")[^>]*>([^<]*)</.exec(html)?.[1]
    expect(checked(form(true))).toBe('Every project')
    expect(checked(form(false))).toBe('One project')
  })

  it('offers Add key, and nothing else, with no key', () => {
    const html = draw(key({ added: false, projects: [] }), 'prj_1')
    expect(html).toContain('No key')
    expect(html).toContain('Add key')
    expect(html).not.toContain('Remove')
  })

  it('shows a provider omni.conf sets up, with nothing to change', () => {
    const html = renderToStaticMarkup(<ConfigRow row={{ kind: 'config', name: 'ollama', label: 'ollama', provider: { name: 'ollama', kind: 'backend', label: 'ollama', state: 'ready', list: 'listed' } }} />)
    expect(html).toContain('Set up in your own settings file')
    expect(html).not.toContain('<button')
  })
})

describe('spend cap', () => {
  it('offers a cap after the first key, through budget.setDayCap', async () => {
    const html = renderToStaticMarkup(<CapOffer api={fixtureKeys('none')} budget={keyFixtures.none.budget} first onSaved={nothing} />)
    expect(html).toContain('Set a daily spend cap?')
    expect(html).toContain('Save cap')
    const api = fixtureKeys('one')
    expect((await api.setDayCap(dollars('$40') as number)).limits.dayMaxDollars).toBe(40)
  })

  it('is read-only, and says why, when omni.conf sets it', async () => {
    const locked = keyFixtures.locked as KeyListResult
    const html = renderToStaticMarkup(<CapOffer api={fixtureKeys('locked')} budget={locked.budget} first onSaved={nothing} />)
    expect(html).toContain('readOnly=""')
    expect(html).toContain('omni.conf:4')
    expect(html).not.toContain('Save cap')
    await expect(fixtureKeys('locked').setDayCap(5)).rejects.toThrow('omni.conf')
  })

  it('reads dollars', () => {
    expect(dollars('12.5')).toBe(12.5)
    expect(dollars('0')).toBe(0)
    expect(typeof dollars('-1')).toBe('string')
    expect(typeof dollars('ten')).toBe('string')
    expect(typeof dollars('')).toBe('string')
  })
})

describe('a session refused for a missing key', () => {
  const missing = 'native sessions call the anthropic API only on a key you added to omni, and there isn’t one. Add one with: omni key add anthropic, or in the app’s settings.'
  const notEnabled = 'your openai key isn’t enabled for this project, so nothing was sent. Enable it here with: omni key enable openai, or in the app’s settings'

  it('reads what would mend it from the daemon’s notice', () => {
    expect(keyFix({ code: 'session_cannot_run', text: missing })).toEqual({ provider: 'anthropic', action: 'add' })
    expect(keyFix({ code: 'no_credential', text: notEnabled })).toEqual({ provider: 'openai', action: 'enable' })
    expect(keyFix({ code: 'turn_failed', text: missing })).toBeUndefined()
    expect(keyFix({ code: 'session_cannot_run', text: 'no default model' })).toBeUndefined()
  })

  it('goes by key.list now, not by what the notice said then', () => {
    const fix = { provider: 'anthropic', action: 'add' as const }
    expect(fixNow(fix, keyFixtures.none, 'prj_1')).toBe('add')
    expect(fixNow(fix, keyFixtures.one, 'prj_2')).toBe('enable')
    expect(fixNow(fix, keyFixtures.one, 'prj_1')).toBe('done')
    expect(fixNow(fix, undefined, 'prj_1')).toBeUndefined()
  })

  it('offers to add a key for its project, or to enable one there', () => {
    const api = { list: async () => keyFixtures.none, enable: nothing, add: () => {}, project: 'prj_2', projectName: 'website' }
    expect(renderToStaticMarkup(<KeyFixRow fix={{ provider: 'anthropic', action: 'add' }} api={api} />)).toContain('Add an Anthropic key')
    expect(renderToStaticMarkup(<KeyFixRow fix={{ provider: 'openai', action: 'enable' }} api={api} />)).toContain('Enable in website')
    expect(renderToStaticMarkup(<KeyFixRow fix={{ provider: 'openai', action: 'enable' }} api={undefined} />)).toBe('')
  })

  it('enabling there goes through key.scope with the project added', async () => {
    const api: KeysApi = fixtureKeys('one')
    const k = ((await api.list()).keys ?? [])[0] as ProviderKey
    await api.scope(enableIn(k, 'prj_2'))
    expect(fixNow({ provider: 'anthropic', action: 'enable' }, await api.list(), 'prj_2')).toBe('done')
  })
})
