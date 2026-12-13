import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import type { SessionModelsResult } from '@ergonlabs/omni-client'
import { scenarios } from '../../fixtures'
import type { MenuEntry } from './Menu'
import { afterSwitch, menuEntries, ModelMenu, SWITCH_NOTE, Unread, type ModelApi } from './ModelMenu'

const menu: SessionModelsResult = {
  current: 'claude-b',
  switchable: true,
  backend: 'or',
  effort: 'high',
  models: [
    { model: 'anthropic/claude-haiku-5.5', provider: 'or', listed: true, default: false, state: 'ready' },
    { model: 'claude-b', provider: 'or', listed: false, default: true, state: 'ready' },
    { model: 'openai/gpt-6-mini', provider: 'gw', listed: true, default: false, state: 'ready' },
  ],
  providers: [
    { name: 'or', kind: 'backend', label: 'OpenRouter', state: 'ready', list: 'listed' },
    { name: 'gw', kind: 'gateway', label: 'Gateway', state: 'ready', list: 'config' },
  ],
}

const items = (entries: MenuEntry[]) => entries.filter((e) => e.type === 'item')
const headings = (entries: MenuEntry[]) => entries.flatMap((e) => (e.type === 'heading' ? [e.label] : []))

describe('model menu', () => {
  it('groups the models by provider, in the daemon’s order, and ticks the current one', () => {
    const entries = menuEntries(menu, () => {})
    expect(entries.map((e) => (e.type === 'item' ? e.label : e.type === 'heading' ? `# ${e.label}` : '--')).slice(0, 5)).toEqual([
      '# OpenRouter',
      'anthropic/claude-haiku-5.5',
      'claude-b',
      '# Gateway · from config',
      'openai/gpt-6-mini',
    ])
    const ticked = items(entries).filter((e) => e.checked)
    expect(ticked.map((e) => e.label)).toEqual(['claude-b'])
  })

  it('says the effort and what a switch does', () => {
    const said = headings(menuEntries(menu, () => {}))
    expect(said).toContain('Effort: high (from omni.conf)')
    expect(said).toContain(SWITCH_NOTE)
    expect(headings(menuEntries({ ...menu, effort: undefined }, () => {}))).toContain('Effort: the model’s default (from omni.conf)')
  })

  it('switches to another model, and not to the one it has', () => {
    const pick = vi.fn()
    const entries = items(menuEntries(menu, pick))
    entries.find((e) => e.label === 'claude-b')!.onSelect()
    expect(pick).not.toHaveBeenCalled()
    entries.find((e) => e.label === 'openai/gpt-6-mini')!.onSelect()
    expect(pick).toHaveBeenCalledWith('openai/gpt-6-mini')
  })

  it('offers nothing on a session that can’t switch, and says why', () => {
    const entries = menuEntries({ switchable: false, reason: 'wrapped:claude picks its own model', agent: 'wrapped:claude', models: [], providers: [] }, () => {})
    expect(items(entries)).toEqual([])
    expect(headings(entries)).toEqual(['wrapped:claude picks its own model'])
  })

  it('says when there is nothing else to switch to', () => {
    expect(headings(menuEntries({ ...menu, models: [], providers: [] }, () => {}))[0]).toBe('omni has no other model for this session.')
  })

  it('shows the model it ran on until the daemon answers', () => {
    const { session } = scenarios.find((s) => s.id === 'everyday')!
    const api: ModelApi = { list: () => new Promise(() => {}), set: async () => session }
    const html = renderToStaticMarkup(<ModelMenu session={session} shown="claude-a" api={api} />)
    expect(html).toContain('claude-a')
    expect(html).not.toContain('aria-haspopup')
    expect(renderToStaticMarkup(<ModelMenu session={session} shown={undefined} />)).toContain('No model')
  })

  it('goes by the model the switch returned, not the one picked', () => {
    const { session } = scenarios.find((s) => s.id === 'everyday')!
    const after = afterSwitch(menu, { ...session, model: 'openai/gpt-6-mini' })
    expect(after.current).toBe('openai/gpt-6-mini')
    expect(after.models?.filter((m) => m.default).map((m) => m.model)).toEqual(['openai/gpt-6-mini'])
    expect(afterSwitch(menu, { ...session, model: undefined }).current).toBe('claude-b')
  })

  it('says why the menu couldn’t be read, and offers to try again', () => {
    const retry = vi.fn()
    const el = Unread({ label: 'claude-a', problem: 'socket closed', retry })
    const html = renderToStaticMarkup(el)
    expect(html).toContain('claude-a')
    expect(html).toContain('socket closed')
    expect(html).toContain('Try again')
    const find = (n: unknown): { props: { onClick?: () => void } } | undefined => {
      if (!n || typeof n !== 'object' || !('props' in n)) return undefined
      const node = n as { type: unknown; props: { onClick?: () => void; children?: unknown } }
      if (node.type === 'button') return node
      const kids = node.props.children
      for (const k of Array.isArray(kids) ? kids : [kids]) {
        const got = find(k)
        if (got) return got
      }
      return undefined
    }
    find(el)?.props.onClick?.()
    expect(retry).toHaveBeenCalledOnce()
  })
})
