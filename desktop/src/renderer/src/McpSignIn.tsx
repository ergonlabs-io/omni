import { useCallback, useEffect, useState } from 'react'
import { type BoundServer, type Item, isKind, type LogState, type SignInOpened, type SignInProgress, type SignInPrompt } from '@ergonlabs/omni-client'
import { useCliPath, withCli } from './cliCommand'
import { Copy } from './Copy'
import { Icon } from './Icon'

export type McpApi = {
  list: () => Promise<BoundServer[]>
  begin: (url: string) => Promise<SignInPrompt>
  open: (signIn: string) => Promise<SignInOpened>
  progress: (signIn: string) => Promise<SignInProgress>
  cancel: (signIn: string) => Promise<void>
  signOut: (url: string) => Promise<void>
  browse: (url: string) => Promise<void>
}

type Offer = Extract<Item, { kind: 'mcp_sign_in' }>

const POLL_MS = 1000

export const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

export const typeset = (text: string) => text.replaceAll("'", '’')

// authorizeHost is where a sign-in would really send someone, and nothing if that isn't
// https. It's compared with what the person agreed to before anything opens.
export function authorizeHost(url: string): string | undefined {
  try {
    const parsed = new URL(url)
    return parsed.protocol === 'https:' ? parsed.host : undefined
  } catch {
    return undefined
  }
}

// shellArg makes a URL safe to paste. It came from a configuration file, which a
// repository can hold, so it's a command nobody has read yet.
export const shellArg = (text: string) => (/^[\w@%+=:,./-]+$/.test(text) ? text : `'${text.replaceAll("'", `'\\''`)}'`)

// latestOffer says whether a log's newest word on a server is this one. Each step-up
// writes another, and only the last says what's true.
export function latestOffer(log: LogState, item: Offer): boolean {
  return log.rows.findLast((r) => isKind(r.item, 'mcp_sign_in') && r.item.url === item.url)?.item.id === item.id
}

// openAgreed is the only way to a browser. Asking comes first and the browser after, and
// only to the host the person agreed to.
export async function openAgreed(mcp: McpApi, asked: SignInPrompt) {
  const opened = await mcp.open(asked.signIn)
  if (authorizeHost(opened.authorizeUrl) !== asked.authorizationHost) {
    await mcp.cancel(asked.signIn)
    throw new Error(`This sign-in wanted to go to a different host than ${asked.authorizationHost}, so it was stopped.`)
  }
  await mcp.browse(opened.authorizeUrl)
}

export type SignInFlow = ReturnType<typeof useSignIn>

// useSignIn is the one sign-in, wherever it starts. Nothing here runs by itself: begin
// comes from a person's click, and the browser only from a second one on proceed.
export function useSignIn(mcp: McpApi | undefined, onEnd?: (signedIn: boolean) => void) {
  const [prompt, setPrompt] = useState<SignInPrompt>()
  const [waiting, setWaiting] = useState(false)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string>()
  const signIn = prompt?.signIn

  // The listener closes by itself after five minutes, and the daemon says so here.
  useEffect(() => {
    if (!mcp || !waiting || !signIn) return
    const timer = setInterval(() => {
      mcp.progress(signIn).then(
        (p) => {
          if (p.state !== 'done' && p.state !== 'failed') return
          setWaiting(false)
          setPrompt(undefined)
          setProblem(p.state === 'failed' ? (p.problem ?? 'The sign-in failed.') : undefined)
          onEnd?.(p.state === 'done')
        },
        (e: unknown) => {
          setWaiting(false)
          setPrompt(undefined)
          setProblem(message(e))
        },
      )
    }, POLL_MS)
    return () => clearInterval(timer)
  }, [mcp, waiting, signIn, onEnd])

  const act = async (run: () => Promise<void>) => {
    setBusy(true)
    setProblem(undefined)
    try {
      await run()
    } catch (e) {
      setProblem(message(e))
    }
    setBusy(false)
  }
  const begin = (target: string, then?: () => void) =>
    act(async () => {
      if (!mcp) return
      setPrompt(await mcp.begin(target))
      then?.()
    })
  const proceed = (asked: SignInPrompt) =>
    act(async () => {
      if (!mcp) return
      try {
        await openAgreed(mcp, asked)
      } catch (e) {
        setPrompt(undefined)
        throw e
      }
      setWaiting(true)
    })
  const cancel = (asked: SignInPrompt) =>
    act(async () => {
      setWaiting(false)
      setPrompt(undefined)
      await mcp?.cancel(asked.signIn)
    })
  return { prompt, waiting, busy, problem, act, begin, proceed, cancel }
}

// SignInAsk is the yes a person gives before a browser opens. The scopes are a server's
// words, so they're drawn as what they are.
export function SignInAsk({ flow, prompt }: { flow: SignInFlow; prompt: SignInPrompt }) {
  const { waiting, busy, proceed, cancel } = flow
  return (
    <section className="agent-card mcp-ask" aria-label="Sign in">
      <strong>{waiting ? 'Finish signing in in your browser' : `Sign in at ${prompt.authorizationHost}?`}</strong>
      <p className="agent-note">
        {waiting ? 'This moves on by itself when you’re done.' : `Your browser opens ${prompt.authorizationHost}, for ${prompt.server}.`}
        {!waiting && prompt.scopes && prompt.scopes.length > 0 && (
          <>
            {' '}
            It asks for:{' '}
            {prompt.scopes.map((s, i) => (
              <span key={s}>
                {i > 0 && ', '}
                <code>{s}</code>
              </span>
            ))}
            .
          </>
        )}
      </p>
      <div className="agent-foot">
        {!waiting && (
          <button className="btn primary" disabled={busy} onClick={() => void proceed(prompt)}>
            Continue in browser
          </button>
        )}
        <button className="btn ghost" disabled={busy} onClick={() => void cancel(prompt)}>
          Cancel
        </button>
      </div>
    </section>
  )
}

// McpSignInRow offers what would mend a server the session can't use. Only the daemon
// writes the item, and the row sends its URL back unchanged. It stays mounted once a
// newer one replaces it, so a sign-in in a person's hands doesn't vanish, and it says
// nothing further once that's over.
export function McpSignInRow({ item, log, mcp }: { item: Offer; log: LogState; mcp: McpApi | undefined }) {
  const [signedIn, setSignedIn] = useState(false)
  const cli = useCliPath()
  const flow = useSignIn(mcp, useCallback((done: boolean) => setSignedIn(done), []))
  const { url, stepUp } = item
  const latest = latestOffer(log, item)

  // The log says what was true then. A step-up can't be read from the list, as a sign-in
  // that gave too little looks like any other.
  useEffect(() => {
    if (stepUp || !latest || !mcp) return
    let gone = false
    void mcp.list().then(
      (bound) => {
        if (!gone && bound.some((b) => b.url === url && b.state === 'ready')) setSignedIn(true)
      },
      () => {},
    )
    return () => {
      gone = true
    }
  }, [mcp, url, stepUp, latest])

  if (signedIn) {
    return (
      <div className="line">
        <Icon name="check" size={14} />
        <span>
          <code>{item.server}</code> is signed in. Ask the session to try again.
        </span>
      </div>
    )
  }
  if (!latest && !flow.prompt) return null
  const canSignIn = item.remedy === 'sign-in'
  const canToken = item.remedy === 'token'
  const command = withCli(`omni mcp token ${shellArg(url)}`, cli)
  return (
    <div className="mcp-offer">
      <div className={canSignIn || canToken ? 'line amber' : 'line'}>
        <Icon name="plug" size={14} />
        <span>
          <code>{item.server}</code> {typeset(item.text)}.<span className="mcp-offer-url">{url}</span>
        </span>
        {canSignIn && !flow.prompt && (
          <button className="btn small" disabled={!mcp || flow.busy} onClick={() => void flow.begin(url)}>
            {stepUp ? 'Sign in again' : 'Sign in'}
          </button>
        )}
      </div>
      {canToken && (
        <div className="agent-cmd">
          <code title={command}>{command}</code>
          <Copy text={command} label="Copy the command" />
        </div>
      )}
      {flow.prompt && <SignInAsk flow={flow} prompt={flow.prompt} />}
      {flow.problem && (
        <div className="line bad">
          <Icon name="alert" size={14} />
          <span>{flow.problem}</span>
        </div>
      )}
    </div>
  )
}
