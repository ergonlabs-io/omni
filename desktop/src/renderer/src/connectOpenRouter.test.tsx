import { describe, expect, it } from 'vitest'
import { connectOpenRouter, type GatewayApi } from './Gateways'

const fake = (ok: boolean) => {
  const calls: string[] = []
  const api = {
    save: async (p: { name: string; url: string; authScheme?: string; replace?: boolean }) => void calls.push(`save ${p.name} ${p.url} ${p.authScheme} ${p.replace}`),
    setKey: async (name: string) => void calls.push(`setKey ${name}`),
    test: async (name: string, model?: string) => {
      calls.push(`test ${name} ${model}`)
      return ok ? { ok: true } : { ok: false, problem: 'openrouter.ai refused the key' }
    },
    select: async (name: string, model?: string) => void calls.push(`select ${name} ${model}`),
  } as unknown as GatewayApi
  return { api, calls }
}

describe('connecting OpenRouter from a key', () => {
  it('saves, tries one call, then sends prompts there', async () => {
    const { api, calls } = fake(true)
    expect(await connectOpenRouter(api, 'k', 'a/b')).toBeUndefined()
    expect(calls).toEqual(['save openrouter https://openrouter.ai/api bearer false', 'setKey openrouter', 'test openrouter a/b', 'select openrouter a/b'])
  })

  it('sends nothing there when the test call fails', async () => {
    const { api, calls } = fake(false)
    expect(await connectOpenRouter(api, 'bad', 'a/b')).toBe('openrouter.ai refused the key')
    expect(calls.some((c) => c.startsWith('select'))).toBe(false)
  })
})
