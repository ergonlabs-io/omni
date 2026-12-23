import { describe, expect, it, vi } from 'vitest'
import { runAgain } from './runAgain'

const press = (over: Partial<Parameters<typeof runAgain>[0]> = {}) => {
  const t = { native: true, open: true, last: 'how many files?', retry: vi.fn(async () => {}), resend: vi.fn(async () => {}), follow: vi.fn(), put: vi.fn(), ...over }
  runAgain(t)
  return t
}

describe('Try again', () => {
  it('runs omni’s own turn again without sending the question a second time', () => {
    const t = press()
    expect(t.retry).toHaveBeenCalledOnce()
    expect(t.resend).not.toHaveBeenCalled()
  })

  it('sends a wrapped agent the question again', () => {
    const t = press({ native: false })
    expect(t.resend).toHaveBeenCalledWith('how many files?')
    expect(t.retry).not.toHaveBeenCalled()
  })

  it('gives the words back where nothing can be run', async () => {
    expect(press({ open: false }).put).toHaveBeenCalledOnce()
    const t = press({ retry: async () => Promise.reject(new Error('there is nothing to try again')) })
    await vi.waitFor(() => expect(t.put).toHaveBeenCalledOnce())
  })
})
