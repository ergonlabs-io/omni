import { createRef } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { scenarios } from '../../fixtures'
import { canStop, Composer } from './Composer'
import type { Actions } from './SessionView'
import type { Attachments } from './useAttachments'

const attachments = { ids: [], chips: [], busy: false, refused: false } as unknown as Attachments

const draw = (id: string) => {
  const fixture = scenarios.find((s) => s.id === id)
  if (!fixture) throw new Error(`no fixture ${id}`)
  return renderToStaticMarkup(<Composer ref={createRef()} session={fixture.session} actions={{} as Actions} attachments={attachments} />)
}

describe('Composer', () => {
  it.each([
    ['terminal', 'This session runs in a terminal'],
    ['wrapped', 'No process is answering'],
  ])('%s gives the daemon’s reason and takes nothing', (id, reason) => {
    const html = draw(id)
    expect(html).toContain(reason)
    expect(html).not.toContain('<textarea')
    expect(html).not.toContain('aria-label="Send"')
    expect(html).not.toContain('aria-label="Stop"')
  })

  it('keeps Force stop for a writer that stopped answering, and names the process', () => {
    const html = draw('stuck')
    expect(html).toContain('Force stop')
    expect(html).toContain('48213')
  })

  it('takes a message on a session with no refusal', () => {
    const html = draw('everyday')
    expect(html).toContain('<textarea')
    expect(html).toContain('aria-label="Send"')
  })

  it('offers ⌘. only where the daemon would take a stop', () => {
    const { session } = scenarios.find((s) => s.id === 'terminal')!
    expect(canStop({ ...session, state: 'running' })).toBe(false)
    expect(canStop({ ...session, state: 'running', inputRefused: undefined })).toBe(true)
    expect(canStop({ ...session, state: 'idle', inputRefused: undefined })).toBe(false)
  })

  it('goes by what the daemon said, not by the kind', () => {
    const fixture = scenarios.find((s) => s.id === 'terminal')!
    const session = { ...fixture.session, inputRefused: undefined }
    expect(renderToStaticMarkup(<Composer ref={createRef()} session={session} actions={{} as Actions} attachments={attachments} />)).toContain('<textarea')
  })
})
