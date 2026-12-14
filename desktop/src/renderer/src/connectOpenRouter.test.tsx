import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { gatewayFixtures } from '../../fixtures/settings'
import { chooseOpenRouterModel, QuickConnect, saveOpenRouterKey, type GatewayApi } from './Gateways'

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

  it('offers the listed models once the key is saved, with none picked for the person', () => {
    const html = page('openrouter-choose')
    expect(html).toContain('Search 5 models')
    expect(html).toContain('<option value="qwen/qwen4-35b-a3b">')
    // The only selected row is the hidden empty one, so no model looks chosen.
    expect(html.match(/<option[^>]*selected=""/g)).toEqual(['<option value="" disabled="" hidden="" selected=""'])
    expect(html).toMatch(/type="submit" disabled="">Use this model/)
    expect(html).not.toContain('type="password"')
  })
})
