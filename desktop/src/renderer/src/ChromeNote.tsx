import { useEffect, useState } from 'react'
import type { ChromeReady, ChromeWant } from '../../main/chromeReady'

const SIZE = 'about 200 MB, once'

export const CHROME_NOTE = {
  offer: {
    missing: {
      title: 'omni’s browser needs downloading',
      body: `Web pages open in a browser of omni’s own, kept apart from your Chrome: Chrome for Testing, Google’s build of Chrome for automated use (${SIZE}). Until it is downloaded, web pages won’t open in omni.`,
    },
    changed: {
      title: 'omni’s browser needs downloading again',
      body: `Its copy of Chrome for Testing isn’t what omni installed, so omni won’t run it, and web pages won’t open in omni until it is downloaded again (${SIZE}).`,
    },
  } satisfies Record<ChromeWant, { title: string; body: string }>,
  installing: 'Getting omni’s browser ready',
  installingBody: `omni is downloading Chrome for Testing (${SIZE}). Sessions can go on meanwhile; web pages open once this is done.`,
  ready: 'omni’s browser is ready',
  failed: 'omni’s browser couldn’t be set up',
  failedBody: 'Web pages won’t open in omni until it is. Check your internet connection and try again.',
}

const READY_MS = 6000

// ChromeNote is omni's browser being made ready (main/chromeReady.ts): an offer to
// download Chrome for Testing when real websites have no browser to run in, which
// does nothing until Download is pressed; the download's progress in omni's own
// words; a short "ready"; or what went wrong with a Try again. Nothing while there is
// nothing to do.
export function ChromeNote({ preview }: { preview?: ChromeReady }) {
  const bridge = window.omni?.chrome
  const [state, setState] = useState<ChromeReady>(preview ?? { state: 'idle' })
  const [hidden, setHidden] = useState(false)
  useEffect(() => {
    if (preview || !bridge?.ready || !bridge.onReady) return
    const stop = bridge.onReady((s) => {
      setHidden(false)
      setState(s)
    })
    void bridge.ready().then(setState, () => {})
    return stop
  }, [bridge, preview])
  useEffect(() => {
    if (preview || state.state !== 'ready') return
    const t = setTimeout(() => setHidden(true), READY_MS)
    return () => clearTimeout(t)
  }, [state, preview])
  if (state.state === 'idle' || hidden) return null
  const where = preview ? 'chrome-note preview' : 'chrome-note'
  const download = !!preview || !bridge?.download
  if (state.state === 'offer') {
    const words = CHROME_NOTE.offer[state.want]
    return (
      <aside className={where} role="dialog" aria-label="omni’s browser">
        <strong>{words.title}</strong>
        <p>{words.body}</p>
        <div className="chrome-note-actions">
          <button className="btn" disabled={download} onClick={() => void bridge?.download?.()}>
            Download
          </button>
          <button className="btn ghost" disabled={!!preview} onClick={() => setHidden(true)}>
            Not now
          </button>
        </div>
      </aside>
    )
  }
  if (state.state === 'installing') {
    return (
      <aside className={where} role="status" aria-label="omni’s browser">
        <strong>{CHROME_NOTE.installing}</strong>
        <p>{CHROME_NOTE.installingBody}</p>
        {state.line && <p className="image-how">{state.line}</p>}
      </aside>
    )
  }
  if (state.state === 'ready') {
    return (
      <aside className={where} role="status" aria-label="omni’s browser">
        <strong>{CHROME_NOTE.ready}</strong>
      </aside>
    )
  }
  return (
    <aside className={where} role="alert" aria-label="omni’s browser">
      <strong>{CHROME_NOTE.failed}</strong>
      <p>{CHROME_NOTE.failedBody}</p>
      <p className="image-how">{state.output}</p>
      <button className="btn" disabled={download} onClick={() => void bridge?.download?.()}>
        Try again
      </button>
    </aside>
  )
}
