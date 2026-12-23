import { describe, expect, it, vi } from 'vitest'
import { useOnReturn } from './ui'

const effects: (() => void | (() => void))[] = []
vi.mock('react', async (actual) => ({ ...(await actual<typeof import('react')>()), useEffect: (run: () => void | (() => void)) => void effects.push(run) }))

describe('a list read from the daemon', () => {
  it('is read again when the window comes back, and not once it has gone', () => {
    const window = new EventTarget()
    vi.stubGlobal('window', window)
    const reload = vi.fn()
    useOnReturn(reload)
    const gone = effects[0]!()
    window.dispatchEvent(new Event('focus'))
    expect(reload).toHaveBeenCalledOnce()
    ;(gone as () => void)()
    window.dispatchEvent(new Event('focus'))
    expect(reload).toHaveBeenCalledOnce()
    vi.unstubAllGlobals()
  })
})
