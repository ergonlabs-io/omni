import { renderToStaticMarkup } from 'react-dom/server'
import { initial, replay } from '@ergonlabs/omni-client'
import { describe, expect, it } from 'vitest'
import { scenarios } from '../../fixtures'
import { noteText, SandboxNote } from './SandboxNote'

const fixture = scenarios.find((s) => s.id === 'wrapped-notes')!
const log = replay(initial(fixture.session), fixture.entries)
const draw = (id: string, open = false) => renderToStaticMarkup(<SandboxNote id={id} log={log} kind={fixture.session.kind} mac open={open} />)

describe('SandboxNote', () => {
  it('is one line for however many notes there are', () => {
    const html = draw('sb1')
    expect(html).toContain('Runs under Claude Code’s own permissions; omni can’t fully contain it.')
    expect(html).toContain('Details')
    expect(html).not.toContain('disableAllHooks')
    expect(draw('sb2')).toBe('')
  })

  it('keeps every note behind Details, without the Linux one on a Mac', () => {
    const html = draw('sb1', true)
    expect(html).toContain('disableAllHooks')
    expect(html).toContain('EnterWorktree')
    expect(html).not.toContain('Linux')
    expect(html).toContain('beside the way down from a session folder above this one. To close that')
  })

  it('says it all anywhere else, and ends it with a full stop', () => {
    expect(noteText('a; on Linux nothing stops it. b', false)).toBe('a; on Linux nothing stops it. b.')
  })
})
