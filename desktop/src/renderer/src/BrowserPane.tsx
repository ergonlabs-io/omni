import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { BrowserFrameParams, BrowserInput, BrowserSignIns, BrowserState, BrowserTab } from '@ergonlabs/omni-client'
import { RpcError } from '@ergonlabs/omni-client'
import { addressParts, originParts, type BrowserApi, type OtherSession, browserAgeNotice, buttonOf, chromeNotInstalled, clampWidth, fit, keptUntil, keyName, showStep, takeoverWords, toPage, typed } from './browser'
import { Icon, type IconName, Spinner } from './Icon'
import { sentence } from './sentence'

type Props = {
  api?: BrowserApi
  offline?: boolean
  over?: boolean // floats over the session, in a window too narrow for it beside
  width: number
  onWidth: (w: number) => void
  onClose: () => void
  // Stop is the session's own interrupt: it never goes through the model.
  onStop?: () => Promise<void>
  canStop?: boolean
  onShowApproval?: () => void
  // The session holding the browser, by the ID the daemon gives, named as the person
  // knows it. Never shown as an ID.
  holder?: (id: string) => OtherSession | undefined
}

const said = (e: unknown) => sentence(e instanceof RpcError || e instanceof Error ? e.message : String(e))

// BrowserPane shows the session's browser, which is the daemon's Chrome. It
// draws frames, sends input only while the person has taken over, and shows the
// daemon's state and sentences. Nothing here decides anything about the browser.
export function BrowserPane({ api, offline, over, width, onWidth, onClose, onStop, canStop, onShowApproval, holder }: Props) {
  const [state, setState] = useState<BrowserState>()
  const [note, setNote] = useState<string | undefined>(api?.shownNote) // the daemon's no to the last thing asked
  const [stepping, setBusy] = useState(false)
  const [fresh, setFresh] = useState(false) // the address opens a new tab
  const [asking, setAsking] = useState(false) // asking before Chrome restarts with a window
  // The project's sign-ins, while the list is open. Sites only, from the daemon.
  const [signIns, setSignIns] = useState<BrowserSignIns>()
  const [clearing, setClearing] = useState(false)
  const [retry, setRetry] = useState<() => Promise<void>>()
  const [installing, setInstalling] = useState(false)
  const [installLine, setInstallLine] = useState('')
  const busy = stepping || installing
  const installLock = useRef(false)
  const currentApi = useRef(api)
  currentApi.current = api
  const frames = useFrames()

  useEffect(() => {
    setRetry(undefined)
    setClearing(false)
    setSignIns(undefined)
    setNote(api?.shownNote)
  }, [api])

  // Keep the exact failed step, including its address. Installing only follows a click.
  const run = useCallback(async function attempt(step: () => Promise<BrowserState | void>) {
    setNote(undefined)
    setRetry(undefined)
    setBusy(true)
    try {
      const next = await step()
      if (next) setState(next)
    } catch (e) {
      setNote(said(e))
      if (chromeNotInstalled(e)) setRetry(() => () => attempt(step))
    } finally {
      setBusy(false)
    }
  }, [])

  const showSignIns = useCallback(async () => {
    if (api) await run(async () => { setSignIns(await api.signIns()) })
  }, [api, run])
  useEffect(() => {
    if (api?.showSignIns) void showSignIns()
  }, [api, showSignIns])

  useEffect(() => {
    if (!api || offline) return
    let stop: (() => void) | undefined
    let gone = false
    api.watch({ onState: setState, onFrame: frames.push }).then(
      (w) => {
        if (gone) w.stop()
        else {
          stop = w.stop
          setState(w.state)
        }
      },
      (e: unknown) => setNote(said(e)),
    )
    return () => {
      gone = true
      stop?.()
    }
  }, [api, offline, frames.push])

  const install = async () => {
    if (!api?.installChrome || !retry || installLock.current) return
    installLock.current = true
    setInstalling(true)
    setInstallLine('')
    try {
      const result = await api.installChrome(setInstallLine)
      if (currentApi.current !== api) return
      if (result.ok) await retry()
      else setNote(result.output)
    } catch (e) {
      setNote(said(e))
    } finally {
      installLock.current = false
      setInstalling(false)
    }
  }
  const ageNotice = browserAgeNotice(signIns?.browserAge)

  const status = offline ? 'offline' : (state?.status ?? 'loading')
  const open = status === 'open'
  const tabs = open ? (state?.tabs ?? []) : []
  const active = tabs.find((t) => t.active)
  const held = state?.takeover === 'you'
  // Held by another of the person's windows, or by one that has closed: either hands
  // back from here, and only a left one can be taken over here.
  const heldElsewhere = state?.takeover === 'other'
  const heldLeft = state?.takeover === 'left'
  const elsewhereWords = takeoverWords(state?.takeover ?? 'none')
  // The daemon says beforehand when a takeover would be refused, such as for a browser
  // that keeps no sign-ins. Handing back is never refused.
  const cantTake = !held ? state?.takeoverRefusal || undefined : undefined
  const [whyNot, setWhyNot] = useState(false)
  const [now, setNow] = useState(() => Date.now())
  const step = state?.step
  useEffect(() => {
    if (!step || step.phase === 'asking' || step.phase === 'running') return
    const t = setTimeout(() => setNow(Date.now()), Math.max(0, step.atMs + 4000 - Date.now()) + 50)
    setNow(Date.now())
    return () => clearTimeout(t)
  }, [step])
  const working = open && !held && showStep(step ?? undefined, now)

  return (
    <aside className={over ? 'browser over' : 'browser'} style={{ width }} aria-label="Browser">
      <Grip width={width} onWidth={onWidth} />
      <div className="browser-head">
        <div className="browser-tabs" role="tablist" aria-label="Tabs">
          {tabs.map((t) => (
            <Tab key={t.id} tab={t} disabled={busy || offline} onSelect={() => void run(() => api!.selectTab(t.id))} onClose={() => void run(() => api!.closeTab(t.id))} />
          ))}
          {!open && <span className="browser-name">Browser</span>}
          {open && (
            <button className="icon-btn small" aria-label="New tab" title="New tab" disabled={busy || offline || held} onClick={() => {
              setFresh(true)
              requestAnimationFrame(() => document.getElementById('browser-address')?.focus())
            }}>
              <Icon name="plus" size={14} />
            </button>
          )}
        </div>
        <div className="browser-head-acts">
          {status !== 'refused' && status !== 'none' && (
            <button
              className="icon-btn"
              aria-label="Sign-ins"
              title="Sites this project's browser is signed in to"
              aria-expanded={!!signIns}
              disabled={busy || offline || !api}
              onClick={() => (signIns ? setSignIns(undefined) : void showSignIns())}
            >
              <Icon name="shield" size={15} />
            </button>
          )}
          {open && (
            <button
              className="icon-btn"
              aria-label="Show in Chrome"
              title={state?.popOutRefusal || 'Show the real Chrome window'}
              aria-expanded={asking}
              disabled={busy || !!state?.popOutRefusal}
              onClick={() => (state?.headed ? void run(() => api!.popOut()) : setAsking(true))}
            >
              <Icon name="popOut" size={15} />
            </button>
          )}
          <button className="icon-btn" aria-label="Close the browser pane" title="Close  ⌘⇧B" onClick={onClose}>
            <Icon name="x" size={14} />
          </button>
        </div>
      </div>

      {status !== 'refused' && status !== 'none' && (
        <div className="browser-tools">
          <button className="icon-btn" aria-label="Back" title="Back" disabled={!open || !state?.back || busy || held} onClick={() => void run(() => api!.back())}>
            <Icon name="arrowLeft" size={15} />
          </button>
          <button className="icon-btn" aria-label="Forward" title="Forward" disabled={!open || !state?.forward || busy || held} onClick={() => void run(() => api!.forward())}>
            <Icon name="arrowRight" size={15} />
          </button>
          <button className="icon-btn" aria-label="Reload" title="Reload" disabled={!open || busy || held} onClick={() => void run(() => api!.reload())}>
            <Icon name="reload" size={15} />
          </button>
          <Address
            url={fresh ? '' : (active?.url ?? '')}
            disabled={!api || offline || status === 'loading' || held}
            onGo={(url) => void run(() => (open && !fresh ? api!.navigate(url) : api!.open(url)))}
            onDone={() => setFresh(false)}
          />
          {open && (
            <button
              className={held ? 'btn small primary take' : 'btn small take'}
              aria-pressed={held}
              disabled={busy || heldElsewhere || !!cantTake}
              aria-describedby={cantTake ? 'browser-take-refusal' : undefined}
              title={cantTake ? undefined : (heldElsewhere ? 'Another window has control' : held ? 'Hand the browser back to the agent' : heldLeft ? 'Take control here' : 'Take control of the browser. The agent waits.')}
              onClick={() => void run(() => (held ? api!.handBack() : api!.takeover()))}
            >
              <Icon name={held ? 'check' : 'hand'} size={13} />
              {held ? 'Done' : 'Take over'}
            </button>
          )}
        </div>
      )}
      {open && cantTake && (
        <p className="browser-refusal" id="browser-take-refusal">
          You can’t take over this browser.{' '}
          <button className="link" type="button" aria-expanded={whyNot} onClick={() => setWhyNot((on) => !on)}>
            {whyNot ? 'Hide why' : 'Why?'}
          </button>
          {whyNot && <span className="browser-refusal-why">{cantTake}</span>}
        </p>
      )}

      <div className="browser-body">
        {open && <Screen frames={frames} state={state!} held={held} api={api} step={working ? step : undefined} />}
        {!open && <Empty status={status} state={state} busy={busy} onOpen={(url) => void run(() => api!.open(url))} />}
        {/* Over the page, so a step coming and going never resizes it. */}
        <div className="browser-float">
          {(note || installing) && (
            <div className={retry && api?.installChrome ? 'browser-note browser-install' : 'browser-note'} role="status">
              <Icon name="info" size={14} />
              <span>{note}{installing && <span className="browser-install-output">Downloading Chrome for Testing…{installLine && <span>{installLine}</span>}</span>}</span>
              {retry && api?.installChrome && <button className="btn small" disabled={installing || busy || offline} onClick={() => void install()}>Install Chrome for Testing</button>}
              <button className="icon-btn small" aria-label="Dismiss" disabled={installing} onClick={() => { setNote(undefined); setRetry(undefined) }}>
                <Icon name="x" size={12} />
              </button>
            </div>
          )}
          {asking && !state?.headed && (
            <div className="browser-note" role="alertdialog" aria-label="Show in Chrome">
              <Icon name="info" size={14} />
              <span>Chrome restarts with a window. Your tabs come back and you stay signed in, but anything half-typed in a page is lost.</span>
              <button className="btn small ghost" onClick={() => setAsking(false)}>
                Cancel
              </button>
              <button
                className="btn small primary"
                autoFocus
                onClick={() => {
                  setAsking(false)
                  void run(() => api!.popOut())
                }}
              >
                Show Chrome
              </button>
            </div>
          )}
          {held && (
            <div className="browser-held" role="status">
              <span className="browser-held-dot" aria-hidden />
              <span>You have control. The agent waits, and sees nothing, until you hand it back.</span>
            </div>
          )}
          {elsewhereWords && (
            <div className="browser-strip" role="status">
              <Icon name="hand" size={14} />
              <span className="strip-text">{elsewhereWords}</span>
              <button className="btn small ghost" disabled={busy || offline} onClick={() => void run(() => api!.handBack())}>
                Hand back
              </button>
            </div>
          )}
          {signIns && (
            <div className="browser-signins" role="dialog" aria-label="Sign-ins">
              <div className="browser-signins-head">
                <span>Sign-ins in this project’s browser</span>
                <button className="icon-btn small" aria-label="Close sign-ins" onClick={() => { setSignIns(undefined); setClearing(false) }}>
                  <Icon name="x" size={12} />
                </button>
              </div>
              {(signIns.sites ?? []).length === 0 && <p className="browser-signins-none">It keeps nothing for any site.</p>}
              {(signIns.sites ?? []).length > 0 && (
                <ul>
                  {(signIns.sites ?? []).map((s) => (
                    <li key={s.site}>
                      <span className="mono">{s.site}</span>
                      <span className="browser-signins-meta">
                        {s.cookies === 1 ? '1 cookie' : `${s.cookies} cookies`}, {keptUntil(s.until)}
                      </span>
                      <button
                        className="btn small ghost"
                        disabled={busy || offline}
                        onClick={() =>
                          void run(async () => {
                            const out = await api!.signOut(s.site)
                            await showSignIns()
                            // Tabs sign-out closed, so the person knows where they went.
                            if (out.tabsClosed) setNote(out.tabsClosed === 1 ? `1 tab that had ${out.site} open was closed.` : `${out.tabsClosed} tabs that had ${out.site} open were closed.`)
                          })
                        }
                      >
                        Sign out
                      </button>
                    </li>
                  ))}
                </ul>
              )}
              {ageNotice && <p className={signIns.browserAge?.stop ? 'browser-signins-age stop' : 'browser-signins-age'} role={signIns.browserAge?.stop ? 'alert' : 'status'}>{ageNotice}</p>}
              {/* atRest already names keychainItem, so it needs no separate label. */}
              <p className="browser-signins-rest">{signIns.atRest}</p>
              {signIns.otherKey && !clearing && <button className="btn small danger" disabled={busy || offline} onClick={() => setClearing(true)}>Clear the project's browser</button>}
              {signIns.otherKey && clearing && (
                <div className="browser-signins-clear" role="alertdialog" aria-label="Clear the project's browser" aria-describedby="browser-clear-why">
                  <p id="browser-clear-why">This removes every sign-in in the project's browser.</p>
                  <div>
                    <button className="btn small ghost" autoFocus disabled={busy} onClick={() => setClearing(false)}>Cancel</button>
                    <button className="btn small danger" disabled={busy || offline} onClick={() => void run(async () => {
                      await api!.clearBrowser()
                      setClearing(false)
                      await showSignIns()
                    })}>Clear the project's browser</button>
                  </div>
                </div>
              )}
            </div>
          )}
          {open && state?.holder && !held && <HolderStrip other={holder?.(state.holder)} />}
          {working && step && (
            <div className={step.phase === 'asking' ? 'browser-step asking' : 'browser-step'} role="status">
              <StepMark phase={step.phase} />
              <span className="strip-text">{step.phase === 'asking' ? `Waiting for you: ${step.text}` : step.text}</span>
              {step.phase === 'asking' && onShowApproval && (
                <button className="btn small ghost" onClick={onShowApproval}>
                  Answer in chat
                </button>
              )}
              {canStop && onStop && (
                <button className="btn small ghost stop" aria-label="Stop the agent" title="Stop the agent  ⌘." onClick={() => void onStop().catch(() => {})}>
                  <Icon name="stop" size={12} />
                  Stop
                </button>
              )}
            </div>
          )}

        </div>
      </div>
    </aside>
  )
}

function StepMark({ phase }: { phase: string }) {
  if (phase === 'running') return <Spinner size={13} />
  if (phase === 'asking') return <span className="mark needs"><Icon name="hand" size={13} /></span>
  if (phase === 'failed') return <span className="mark"><Icon name="x" size={13} /></span>
  return <span className="mark run"><Icon name="check" size={13} /></span>
}

function Tab({ tab, disabled, onSelect, onClose }: { tab: BrowserTab; disabled?: boolean; onSelect: () => void; onClose: () => void }) {
  const { origin } = addressParts(tab.url)
  const label = tab.title || origin.replace(/^https?:\/\//, '') || 'New tab'
  return (
    <div className={tab.active ? 'browser-tab on' : 'browser-tab'} role="presentation">
      <button role="tab" aria-selected={tab.active} className="browser-tab-main" disabled={disabled} title={`${label}\n${tab.url}${tab.agent ? '\nOpened by the agent' : ''}`} onClick={onSelect}>
        <Icon name={tab.agent ? 'agent' : 'globe'} size={13} />
        <span className="browser-tab-title">{label}</span>
        {tab.agent && <span className="sr-only">, opened by the agent</span>}
      </button>
      <button className="browser-tab-x" aria-label={`Close ${label}`} disabled={disabled} onClick={onClose}>
        <Icon name="x" size={11} />
      </button>
    </div>
  )
}

// Address shows where the page is, the origin plainly and the rest quieter, and takes
// an address to go to. What a person types is the daemon's to judge.
function Address({ url, disabled, onGo, onDone }: { url: string; disabled?: boolean; onGo: (url: string) => void; onDone: () => void }) {
  const [editing, setEditing] = useState<string>()
  const { origin, rest } = addressParts(url)
  const input = useRef<HTMLInputElement>(null)
  // Focus selects the whole address, once the field holds it, so typing replaces it.
  const selectAll = useRef(false)
  useLayoutEffect(() => {
    if (editing !== undefined && selectAll.current) {
      selectAll.current = false
      input.current?.select()
    }
  }, [editing])
  return (
    <form
      className={editing === undefined ? 'browser-address' : 'browser-address editing'}
      onSubmit={(e) => {
        e.preventDefault()
        const next = typed(editing ?? '')
        if (!next) return
        setEditing(undefined)
        input.current?.blur()
        onGo(next)
      }}
    >
      <input
        id="browser-address"
        ref={input}
        aria-label="Address"
        spellCheck={false}
        autoComplete="off"
        placeholder="example.com"
        disabled={disabled}
        value={editing ?? url}
        onFocus={() => {
          setEditing(url === 'about:blank' ? '' : url)
          selectAll.current = true
        }}
        onBlur={() => {
          setEditing(undefined)
          onDone()
        }}
        onChange={(e) => setEditing(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            setEditing(undefined)
            e.currentTarget.blur()
          }
        }}
      />
      {editing === undefined && origin && (
        <span className="browser-address-shown" aria-hidden>
          <span className="origin">
            <span className="head">
              <bdi>{originParts(origin).head}</bdi>
            </span>
            <span className="site">{originParts(origin).site}</span>
          </span>
          <span className="rest">{rest}</span>
        </span>
      )}
    </form>
  )
}

const EMPTY: Record<string, { icon: IconName; title: string; body?: string }> = {
  off: { icon: 'globe', title: 'This session’s browser', body: 'The agent uses it to look at web pages for you. You can watch here, or take over when it needs you.' },
  stopped: { icon: 'alert', title: 'The browser stopped' },
  starting: { icon: 'globe', title: 'Starting the browser' },
  refused: { icon: 'shieldOff', title: 'The browser is off for this session' },
  none: { icon: 'shieldOff', title: 'No browser here' },
  offline: { icon: 'plug', title: 'Reconnecting to omni', body: 'The browser keeps running. It shows here again once omni answers.' },
  loading: { icon: 'globe', title: '' },
}

function Empty({ status, state, busy, onOpen }: { status: string; state?: BrowserState; busy: boolean; onOpen: (url?: string) => void }) {
  const shown = EMPTY[status] ?? EMPTY.off!
  if (status === 'loading') return <div className="browser-empty" />
  const servers = state?.devServers ?? []
  return (
    <div className={`browser-empty ${status}`}>
      <div className="browser-empty-icon">{status === 'starting' ? <Spinner size={18} /> : <Icon name={shown.icon} size={18} />}</div>
      <h2>{shown.title}</h2>
      {state?.text && (status === 'refused' || status === 'stopped' || status === 'none') ? <p>{sentence(state.text)}</p> : shown.body && <p>{shown.body}</p>}
      {status === 'off' && servers.length > 0 && (
        <div className="browser-preview">
          {servers.slice(0, 3).map((s, i) => (
            <button key={s.url} className={i === 0 ? 'btn primary' : 'btn'} disabled={busy} onClick={() => onOpen(s.url)}>
              <Icon name="globe" size={14} />
              Preview your app
              <span className="browser-preview-at">{s.url.replace(/^https?:\/\//, '')}</span>
            </button>
          ))}
        </div>
      )}
      {status === 'stopped' && (
        <button className="btn" disabled={busy} onClick={() => onOpen()}>
          Start it again
        </button>
      )}
      {status === 'off' && servers.length === 0 && <p className="browser-empty-hint">Type a web address above, such as example.com.</p>}
    </div>
  )
}

// ------------------------------------------------------------------ frames --

type Frames = {
  push: (f: BrowserFrameParams) => void
  subscribe: (draw: (b: ImageBitmap) => void) => () => void
  last: () => ImageBitmap | undefined
  rate: () => number
}

// useFrames decodes frames off the main thread, one at a time, always the newest: a
// frame that arrives while one decodes replaces any waiting, so a slow moment skips
// ahead instead of falling behind. Nothing is kept but the bitmap on screen.
function useFrames(): Frames {
  const ref = useRef<Frames>(undefined)
  if (!ref.current) {
    let decoding = false
    let waiting: BrowserFrameParams | undefined
    let last: ImageBitmap | undefined
    const listeners = new Set<(b: ImageBitmap) => void>()
    const times: number[] = []
    const decode = async (f: BrowserFrameParams) => {
      decoding = true
      try {
        const bytes = Uint8Array.from(atob(f.data), (c) => c.charCodeAt(0))
        const bitmap = await createImageBitmap(new Blob([bytes], { type: 'image/jpeg' }))
        last?.close()
        last = bitmap
        const t = performance.now()
        times.push(t)
        while (times.length && t - times[0]! > 1000) times.shift()
        for (const l of listeners) l(bitmap)
      } catch {
        // A frame that won't decode is skipped.
      } finally {
        decoding = false
        const next = waiting
        waiting = undefined
        if (next) void decode(next)
      }
    }
    ref.current = {
      push: (f) => {
        if (decoding) waiting = f
        else void decode(f)
      },
      subscribe: (draw) => {
        listeners.add(draw)
        return () => listeners.delete(draw)
      },
      last: () => last,
      rate: () => times.length,
    }
  }
  return ref.current
}

const MOVE_EVERY_MS = 33

// Screen draws the frames, scaled to fit, and while the person has control forwards
// their mouse, wheel and keys. Without control it sends nothing at all.
function Screen({ frames, state, held, api, step }: { frames: Frames; state: BrowserState; held: boolean; api?: BrowserApi; step?: BrowserState['step'] }) {
  const box = useRef<HTMLDivElement>(null)
  const canvas = useRef<HTMLCanvasElement>(null)
  const [size, setSize] = useState({ w: 0, h: 0 })
  const [drawn, setDrawn] = useState(false)
  const pageW = state.width || 1280
  const pageH = state.height || 800
  const placed = fit(pageW, pageH, size.w, size.h)

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const ro = new ResizeObserver(([e]) => e && setSize({ w: e.contentRect.width, h: e.contentRect.height }))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  // The page takes the pane's size, as a browser's would, once a drag has settled.
  useEffect(() => {
    if (!api || size.w < 1 || size.h < 1) return
    const w = Math.floor(size.w)
    const h = Math.floor(size.h)
    if (Math.abs(w - pageW) <= 1 && Math.abs(h - pageH) <= 1) return
    const t = setTimeout(() => void api.resize(w, h).catch(() => {}), 180)
    return () => clearTimeout(t)
  }, [api, size.w, size.h, pageW, pageH])

  useEffect(() => {
    const c = canvas.current
    if (!c) return
    const dpr = window.devicePixelRatio || 1
    c.width = Math.round(placed.w * dpr)
    c.height = Math.round(placed.h * dpr)
    const draw = (b: ImageBitmap) => {
      const g = c.getContext('2d')
      if (!g) return
      g.imageSmoothingQuality = 'high'
      // A frame from before a resize keeps its own shape until the next one comes.
      const f = fit(b.width, b.height, c.width, c.height)
      g.clearRect(0, 0, c.width, c.height)
      g.drawImage(b, f.x, f.y, f.w, f.h)
      // A count of frames drawn, which scripts/live-browser.mjs reads for frame rate.
      c.dataset.frames = String(Number(c.dataset.frames ?? 0) + 1)
      setDrawn(true)
    }
    const last = frames.last()
    if (last) draw(last)
    return frames.subscribe(draw)
  }, [frames, placed.w, placed.h])

  // Input, only while held. Moves are coalesced; everything else goes as it happens.
  const queue = useRef<BrowserInput[]>([])
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  const flush = useCallback(() => {
    timer.current = undefined
    const events = queue.current.splice(0, 64)
    if (events.length && api) void api.input(events).catch(() => {})
    if (queue.current.length) timer.current = setTimeout(flush, 0)
  }, [api])
  const send = useCallback(
    (e: BrowserInput, soon = false) => {
      if (!held) return
      const q = queue.current
      if (e.type === 'move' && q.at(-1)?.type === 'move') q[q.length - 1] = e
      else q.push(e)
      if (!timer.current) timer.current = setTimeout(flush, soon ? MOVE_EVERY_MS : 0)
    },
    [held, flush],
  )
  useEffect(() => () => clearTimeout(timer.current), [])

  const at = (e: React.MouseEvent | React.WheelEvent) => {
    const r = box.current!.getBoundingClientRect()
    return toPage(e.clientX - r.left, e.clientY - r.top, placed)
  }
  const mouse = (type: 'down' | 'up' | 'move') => (e: React.MouseEvent) => {
    if (!held) return
    const p = at(e)
    if (!p) return
    if (type === 'down') (e.currentTarget as HTMLElement).focus()
    send({ type, x: p.x, y: p.y, button: buttonOf(e.button), clicks: e.detail || 1 }, type === 'move')
  }
  const key = (type: 'keydown' | 'keyup') => (e: React.KeyboardEvent) => {
    if (!held) return
    if (e.key === 'F6') {
      // F6 leaves the page for the address, as it does in a browser.
      if (type === 'keydown') document.getElementById('browser-address')?.focus()
      e.preventDefault()
      return
    }
    if (e.nativeEvent.isComposing) return
    const name = keyName(e)
    if (!name) return
    e.preventDefault()
    e.stopPropagation()
    send({ type, key: name })
  }

  const point = step?.point && step.phase !== 'asking' ? { left: placed.x + step.point.x * placed.scale, top: placed.y + step.point.y * placed.scale } : undefined

  return (
    <div
      ref={box}
      className={held ? 'browser-screen held' : 'browser-screen'}
      tabIndex={held ? 0 : -1}
      aria-label={held ? 'The page. You have control: keys and clicks go to it. F6 goes back to the address.' : 'The page, as the agent sees it'}
      role="img"
      onMouseDown={mouse('down')}
      onMouseUp={mouse('up')}
      onMouseMove={mouse('move')}
      onContextMenu={(e) => held && e.preventDefault()}
      onWheel={(e) => {
        if (!held) return
        const p = at(e)
        if (p) send({ type: 'wheel', x: p.x, y: p.y, dx: Math.round(e.deltaX), dy: Math.round(e.deltaY) }, true)
      }}
      onKeyDown={key('keydown')}
      onKeyUp={key('keyup')}
      onCompositionEnd={(e) => held && e.data && send({ type: 'text', text: e.data })}
    >
      <canvas ref={canvas} className={drawn ? 'browser-frame shown' : 'browser-frame'} style={{ left: placed.x, top: placed.y, width: placed.w, height: placed.h }} />
      {!drawn && (
        <div className="browser-wait" style={{ left: placed.x, top: placed.y, width: placed.w, height: placed.h }}>
          <Spinner size={16} />
        </div>
      )}
      {point && <span key={`${step!.atMs}`} className="browser-click" style={point} aria-hidden />}
    </div>
  )
}

// Grip resizes a side pane, by mouse or with the arrow keys.
export function Grip({ width, onWidth, label = 'Resize the browser' }: { width: number; onWidth: (w: number) => void; label?: string }) {
  const start = useRef<{ x: number; w: number }>(undefined)
  return (
    <div
      className="browser-grip"
      role="separator"
      aria-orientation="vertical"
      aria-label={label}
      aria-valuenow={width}
      tabIndex={0}
      onPointerDown={(e) => {
        start.current = { x: e.clientX, w: width }
        e.currentTarget.setPointerCapture(e.pointerId)
      }}
      onPointerMove={(e) => {
        if (start.current) onWidth(clampWidth(start.current.w + start.current.x - e.clientX, window.innerWidth))
      }}
      onPointerUp={() => (start.current = undefined)}
      onKeyDown={(e) => {
        const step = e.shiftKey ? 64 : 16
        if (e.key === 'ArrowLeft') onWidth(clampWidth(width + step, window.innerWidth))
        else if (e.key === 'ArrowRight') onWidth(clampWidth(width - step, window.innerWidth))
        else return
        e.preventDefault()
      }}
    />
  )
}

// HolderStrip says another session in the project is using the browser: it is
// that session's until its turn ends, and the person can open it to stop it there.
function HolderStrip({ other }: { other: OtherSession | undefined }) {
  return (
    <div className="browser-strip" role="status">
      <Icon name="session" size={14} />
      <span className="strip-text">
        {other ? <>“{other.label}” is using this browser until its turn ends.</> : <>Another session in this project is using this browser until its turn ends.</>}
      </span>
      {other && (
        <button className="btn small ghost" onClick={other.open}>
          Open it
        </button>
      )}
    </div>
  )
}
