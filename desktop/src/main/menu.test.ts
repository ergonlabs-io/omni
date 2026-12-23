import { describe, expect, it, vi } from 'vitest'
import { menuTemplate } from './menu'

describe('the app menu', () => {
  const first = (open = () => {}) => menuTemplate('omni', open)[0]!.submenu as { label?: string; role?: string; accelerator?: string; click?: () => void }[]

  it('has Settings… on ⌘, after About, and it opens them', () => {
    const open = vi.fn()
    const items = first(open)
    const at = items.findIndex((i) => i.label === 'Settings…')
    expect(at).toBeGreaterThan(0)
    expect(items[0]!.role).toBe('about')
    expect(items[at]!.accelerator).toBe('CmdOrCtrl+,')
    items[at]!.click!()
    expect(open).toHaveBeenCalledOnce()
  })

  it('keeps quitting, and the File, Edit, View and Window menus', () => {
    expect(first().at(-1)!.role).toBe('quit')
    expect(menuTemplate('omni', () => {}).slice(1).map((m) => m.role)).toEqual(['fileMenu', 'editMenu', 'viewMenu', 'windowMenu'])
  })
})
