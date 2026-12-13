import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { ForceStop } from './ForceStop'
import { describeStop, FORCE_STOP_WARNING, toOutcome } from './stopOutcome'

const run = async () => toOutcome({ interrupted: ['s1'], browser: 'stopped' })

describe('force stop', () => {
  it('says what it will do before it does it, and asks first', () => {
    const html = renderToStaticMarkup(<ForceStop run={run} onClose={() => {}} preview="confirm" />)
    expect(html).toContain('alertdialog')
    expect(html).toContain('without asking the model')
    expect(html).toContain('answered no')
    expect(html).toContain('The session stays')
    expect(html).toContain('Cancel')
    expect(html).toContain('>Force stop<')
    expect(FORCE_STOP_WARNING).toContain('you can talk to it again')
  })

  it('is held back while the connection is down', () => {
    expect(renderToStaticMarkup(<ForceStop run={run} offline onClose={() => {}} preview="confirm" />)).toMatch(/disabled=""[^>]*>Force stop</)
  })

  it('shows what happened, from what the daemon said', () => {
    const one = describeStop(toOutcome({ interrupted: ['s1'], browser: 'stopped' })).join(' ')
    expect(one).toContain('The turn was cut off.')
    expect(one).toContain('The browser stopped loading.')
    const many = describeStop(toOutcome({ interrupted: ['s1', 's2', 's3'], browser: 'not_running' })).join(' ')
    expect(many).toContain('2 sessions it started')
    expect(many).toContain('The browser wasn’t running.')
    const none = describeStop(toOutcome({ interrupted: null, browser: 'whatever' })).join(' ')
    expect(none).toContain('had already ended')
    expect(none).not.toContain('cut off')
    expect(none).not.toContain('browser')
  })

  it('shows a result, a failure and a wait', () => {
    expect(renderToStaticMarkup(<ForceStop run={run} onClose={() => {}} preview={toOutcome({ interrupted: ['s1'], browser: 'stopped' })} />)).toContain('Force stop result')
    expect(renderToStaticMarkup(<ForceStop run={run} onClose={() => {}} preview="failed" />)).toContain('may still be running')
    expect(renderToStaticMarkup(<ForceStop run={run} onClose={() => {}} preview="working" />)).toContain('Stopping…')
  })
})
