import { useEffect, useMemo, useRef, useState } from 'react'
import { Icon } from './Icon'
import { type Attempt, type DocumentAsk, fileName, noticeAsks, opensAgain, type PasswordApi, tryPassword } from './passwords'
import { sentence } from './sentence'

type Row = { item: { kind: string; code?: unknown; documentAsk?: unknown } }

// PasswordAsks sits beside the chat while a PDF waits for its password. What waits comes
// from the daemon (document.passwordAsks), asked again whenever the log says a file
// asked, and when the connection comes back. The notice alone is only the cue.
export function PasswordAsks({ rows, api, offline }: { rows: Row[]; api: PasswordApi | undefined; offline?: boolean }) {
  const fromLog = useMemo(() => noticeAsks(rows.map((r) => r.item)), [rows])
  const cue = fromLog.map((a) => `${a.hash}:${a.wrong ? 1 : 0}`).join(',')
  const [waiting, setWaiting] = useState<DocumentAsk[]>()
  const [opened, setOpened] = useState<DocumentAsk[]>([])

  const refresh = useMemo(
    () => async () => {
      if (!api) return
      try {
        setWaiting(await api.asks())
      } catch {
        setWaiting((w) => w ?? undefined)
      }
    },
    [api],
  )
  useEffect(() => {
    void refresh()
  }, [refresh, cue, offline])

  // Until the daemon has answered, or if it can't, the log's own asks stand in.
  const shown = waiting ?? (api ? fromLog : [])
  if (!api || (!shown.length && !opened.length)) return null
  return (
    <div className="password-asks">
      {opened.map((a) => (
        <p key={a.hash} className="password-ask password-opened" role="status">
          <Icon name="check" size={14} />
          <span>{opensAgain(a.path)}</span>
          <button className="btn small ghost" onClick={() => setOpened((o) => o.filter((x) => x.hash !== a.hash))}>
            Dismiss
          </button>
        </p>
      ))}
      {shown.map((a) => (
        <PasswordAsk
          key={a.hash}
          ask={a}
          api={api}
          offline={offline}
          onOpened={() => {
            setOpened((o) => [...o.filter((x) => x.hash !== a.hash), a])
            setWaiting((w) => w?.filter((x) => x.hash !== a.hash))
            void refresh()
          }}
          onGone={() => void refresh()}
        />
      ))}
    </div>
  )
}

function PasswordAsk({ ask, api, offline, onOpened, onGone }: { ask: DocumentAsk; api: PasswordApi; offline?: boolean; onOpened: () => void; onGone: () => void }) {
  const field = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string>()
  const name = fileName(ask.path)

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setProblem(undefined)
    // The password is read from the field here, once, and the field is emptied.
    const attempt: Attempt = await tryPassword(api, ask.hash, field.current)
    setBusy(false)
    if (attempt.opened) return onOpened()
    setProblem(sentence(attempt.problem))
    if (!attempt.wrong) onGone()
    field.current?.focus()
  }

  return (
    <form className="password-ask" onSubmit={(e) => void submit(e)} aria-label={`Password for ${name}`} autoComplete="off">
      <label htmlFor={`pw-${ask.hash}`} title={ask.path}>
        <Icon name="shield" size={14} />
        <span>
          <b>{name}</b> needs a password to open. The agent isn’t told it.
        </span>
      </label>
      <div className="password-row">
        <input
          id={`pw-${ask.hash}`}
          ref={field}
          type="password"
          name={`pdf-unlock-${ask.hash.slice(7, 15)}`}
          autoComplete="off"
          autoCapitalize="off"
          autoCorrect="off"
          spellCheck={false}
          data-1p-ignore
          data-lpignore="true"
          data-form-type="other"
          placeholder="Password"
          aria-invalid={!!problem || ask.wrong || undefined}
          aria-describedby={problem ? `pw-bad-${ask.hash}` : undefined}
          disabled={busy || offline}
        />
        <button className="btn small primary" type="submit" disabled={busy || offline}>
          {busy ? 'Trying…' : 'Open'}
        </button>
      </div>
      {problem && (
        <span id={`pw-bad-${ask.hash}`} className="password-bad" role="alert">
          {problem}
        </span>
      )}
    </form>
  )
}
