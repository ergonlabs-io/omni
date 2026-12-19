import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { gatewayFixtures } from '../../fixtures/settings'
import { chooseOpenRouterModel, Connected, keyTrouble, priceWords, QuickConnect, saveOpenRouterKey, stateName, type GatewayApi } from './Gateways'

const fake = ({ ok = true, models = ['a/b'] } = {}) => {
  const calls: string[] = []
  const api = {
    save: async (p: { name: string; url: string; authScheme?: string; model?: string; replace?: boolean }) => void calls.push(`save ${p.name} ${p.url} ${p.authScheme} ${p.model} ${p.replace}`),
    setKey: async (name: string) => void calls.push(`setKey ${name}`),
    refresh: async (name: string) => {
      calls.push(`refresh ${name}`)
      return models.length ? { ran: true, listed: true, models } : { ran: true, listed: false, models: [], problem: 'omni couldn’t reach openrouter.ai' }
    },
    test: async (name: string, model?: string) => {
      calls.push(`test ${name} ${model}`)
      return ok ? { ok: true } : { ok: false, problem: 'openrouter.ai refused the key' }
    },
    select: async (name: string, model?: string) => void calls.push(`select ${name} ${model}`),
  } as unknown as GatewayApi
  return { api, calls }
}

const page = (fixture: string) => renderToStaticMarkup(<QuickConnect api={fake().api} list={gatewayFixtures[fixture]} onChanged={() => {}} />)

describe('connecting OpenRouter from a key', () => {
  it('saves the key and lists the models, naming none and calling none', async () => {
    const { api, calls } = fake()
    expect(await saveOpenRouterKey(api, 'k')).toBeUndefined()
    expect(calls).toEqual(['save openrouter https://openrouter.ai/api bearer undefined false', 'setKey openrouter', 'refresh openrouter'])
  })

  it('says so when there is no list to choose from', async () => {
    expect(await saveOpenRouterKey(fake({ models: [] }).api, 'k')).toBe('omni couldn’t reach openrouter.ai')
  })

  it('tries the picked model, then makes it the default', async () => {
    const { api, calls } = fake()
    expect(await chooseOpenRouterModel(api, 'x/y')).toBeUndefined()
    expect(calls).toEqual(['test openrouter x/y', 'select openrouter x/y'])
  })

  it('leaves the default alone when the test call fails', async () => {
    const { api, calls } = fake({ ok: false })
    expect(await chooseOpenRouterModel(api, 'x/y')).toBe('openrouter.ai refused the key')
    expect(calls.some((c) => c.startsWith('select'))).toBe(false)
  })

  it('asks only for the key at first', () => {
    const html = page('none')
    expect(html).toContain('type="password"')
    expect(html).not.toContain('<select')
    expect(html).not.toContain('deepseek')
  })

  it('links to where a key is got, and says where it is kept', () => {
    const html = page('none')
    expect(html).toContain('href="https://openrouter.ai/keys"')
    expect(html).toContain('kept safely on this Mac')
    expect(html).not.toContain('.omni')
  })

  it('shows a saved key as saved when its list of models is still to come', () => {
    const html = page('openrouter-saved')
    expect(html).toContain('Your key is saved on this Mac')
    expect(html).toContain('Get the models')
    expect(html).not.toContain('type="password"')
  })

  it('offers the listed models once the key is saved, with none picked for the person', () => {
    const html = page('openrouter-choose')
    expect(html).toContain('Search 5 models')
    expect(html).not.toContain('checked=""')
    expect(html).toMatch(/type="submit" disabled="">Use this model/)
    expect(html).not.toContain('type="password"')
  })

  it('puts the cheap picks first, with their prices, and lists each model once', () => {
    const html = page('openrouter-choose')
    const [top, all] = html.split('All other models')
    expect(top).toContain('value="deepseek/deepseek-v4.1-flash"')
    expect(top).toContain('$0.05 in · $0.48 out')
    expect(top).toContain('value="qwen/qwen4-35b-a3b"')
    expect(top).not.toContain('value="openai/gpt-6.1"')
    expect(all).toContain('value="openai/gpt-6.1"')
    expect(all).not.toContain('value="qwen/qwen4-35b-a3b"')
  })

  it('says which models see pictures, and no others', () => {
    const rows = page('openrouter-choose').split('<label class="gw-model">').slice(1)
    const seeing = rows.filter((r) => r.split('</label>')[0]!.includes('sees pictures')).map((r) => r.match(/value="([^"]+)"/)![1])
    expect(seeing).toEqual(['anthropic/claude-sonnet-5', 'google/gemini-3.5-pro', 'openai/gpt-6.1'])
  })

  it('recommends nothing OpenRouter does not list', () => {
    const list = gatewayFixtures['openrouter-choose']!
    const other = { ...list, gateways: list.gateways!.map((g) => ({ ...g, listed: ['openai/gpt-6.1'] })) }
    const html = renderToStaticMarkup(<QuickConnect api={fake().api} list={other} onChanged={() => {}} />)
    expect(html).not.toContain('Recommended')
    expect(html).toContain('value="openai/gpt-6.1"')
  })

  it('says a price in words', () => {
    expect(priceWords({ input: 3, output: 15 })).toBe('$3.00 in · $15.00 out')
    expect(priceWords({ input: 0.024, output: 0.144 })).toBe('$0.024 in · $0.14 out')
    expect(priceWords({ input: 0, output: 0 })).toBe('free')
  })

  it('ends on a step that names the model and starts a session', () => {
    const html = renderToStaticMarkup(<Connected model="x/y" onStart={() => {}} />)
    expect(html).toContain('You’re set')
    expect(html).toContain('x/y')
    expect(html).toContain('Start your first session')
  })

  it('does not call a gateway ready before a test call has passed', () => {
    const g = gatewayFixtures.ready!.gateways![0]!
    expect(stateName(g)).toBe('Not tested')
    expect(stateName(g, { result: { ok: true, ran: true, models: [], listed: true } })).toBe('Ready')
    expect(stateName(g, { result: { ok: false, ran: true, models: [], listed: false } })).toBe('Test failed')
    expect(stateName({ ...g, selected: true })).toBe('')
  })

  it('never says ready, or shows green, over a key that was refused', () => {
    const g = { ...gatewayFixtures.ready!.gateways![0]!, selected: true }
    const refused = { result: { ok: false, ran: true, models: [], listed: false, reasonCode: 'bad_key' } }
    expect(stateName(g, refused)).toBe('Key refused')
    expect(keyTrouble({ refreshed: { ran: true, listed: false, models: [], reasonCode: 'bad_key' } })).toBe('bad_key')
    expect(stateName(g, { result: { ok: false, ran: true, models: [], listed: false, reasonCode: 'billing' } })).toBe('Out of credit')
    // A test that never reached the gateway says nothing about its key.
    expect(keyTrouble({ result: { ok: false, ran: false, models: [], listed: false, reasonCode: 'bad_key' } })).toBeUndefined()
  })
})
