import { describe, expect, it } from 'vitest'
import { readToml } from './toml'

describe('readToml', () => {
  it('reads what the daemon writes: top-level keys, tables, strings, numbers, bools and arrays', () => {
    const t = readToml(`bridge = true\nread_only = ["vendor", 'docs/generated']\n\n[native]\nmodel = "claude-sonnet-5"\nmax_steps = 50\n\n[budget]\nsession_max_dollars = 2.5\n`)
    expect(t.values.get('bridge')).toBe(true)
    expect(t.values.get('read_only')).toEqual(['vendor', 'docs/generated'])
    expect(t.values.get('native.model')).toBe('claude-sonnet-5')
    expect(t.values.get('native.max_steps')).toBe(50)
    expect(t.values.get('budget.session_max_dollars')).toBe(2.5)
    expect(t.unread.size).toBe(0)
  })

  it('reads dotted and quoted keys, comments, and arrays over several lines', () => {
    const t = readToml(`# mine\nsandbox.network = true # on\n[mcp."my.server"]\nenabled = false\ndisabled_tools = [\n  "a", # one\n  "b",\n]\n`)
    expect(t.values.get('sandbox.network')).toBe(true)
    expect(t.values.get('mcp.my.server.enabled')).toBe(false)
    expect(t.values.get('mcp.my.server.disabled_tools')).toEqual(['a', 'b'])
  })

  it('reads escapes in a string', () => {
    expect(readToml('policy = ["tool bash \\"x y\\" ask", "tab\\there", "\\u00e9"]').values.get('policy')).toEqual(['tool bash "x y" ask', 'tab\there', 'é'])
  })

  it('leaves out what it cannot read, and says so, instead of guessing', () => {
    const t = readToml(`[[route]]\nmatch = "x"\n\n[native]\nmodel = { a = 1 }\nmax_steps = 5\nwhen = 1979-05-27\n`)
    expect(t.unread.has('route')).toBe(true)
    expect(t.unread.has('native.model')).toBe(true)
    expect(t.unread.has('native.when')).toBe(true)
    expect(t.values.has('native.model')).toBe(false)
    expect(t.values.get('native.max_steps')).toBe(5)
    expect(t.values.has('route.match')).toBe(false)
  })

  it('does not stop on a broken line', () => {
    const t = readToml(`what is this\nbridge = true\n`)
    expect(t.values.get('bridge')).toBe(true)
    expect(t.unread.size).toBe(1)
  })

  it('reads empty text as nothing', () => {
    const t = readToml('')
    expect(t.values.size + t.unread.size).toBe(0)
  })
})
