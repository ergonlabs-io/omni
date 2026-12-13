import type { UnlockAnswer } from '../../main/documentPassword'

// A PDF that needs a password from the person. The daemon writes a
// document_password notice with a documentAsk and keeps the asks that still wait. The
// password itself is typed in a field that React never holds, and goes to the main
// process in the one call that sends it.

export type DocumentAsk = { path: string; hash: string; wrong?: boolean }

export type PasswordApi = {
  asks: () => Promise<DocumentAsk[]>
  // Sends what the person typed. It resolves to words, never to the password.
  send: (hash: string, password: string) => Promise<UnlockAnswer>
}

// The notice's asks, newest last. They say a file once asked, not that it still does:
// document.passwordAsks is what waits.
export function noticeAsks(items: { kind: string; code?: unknown; documentAsk?: unknown }[]): DocumentAsk[] {
  const byHash = new Map<string, DocumentAsk>()
  for (const item of items) {
    if (item.kind !== 'notice' || item.code !== 'document_password') continue
    const ask = item.documentAsk as Partial<DocumentAsk> | undefined
    if (!ask || typeof ask.path !== 'string' || typeof ask.hash !== 'string') continue
    byHash.delete(ask.hash)
    byHash.set(ask.hash, { path: ask.path, hash: ask.hash, wrong: ask.wrong === true ? true : undefined })
  }
  return [...byHash.values()]
}

export const fileName = (path: string) => path.split(/[\\/]/).filter(Boolean).at(-1) ?? path

// The field a password is typed in. Never in React state: the page reads it once, at the
// moment it's sent, and empties it then.
export type PasswordField = { value: string }

export function takePassword(field: PasswordField | null | undefined): string {
  if (!field) return ''
  const password = field.value
  field.value = ''
  return password
}

// What the page keeps from an attempt: words only.
export type Attempt = { opened: true } | { opened: false; problem: string; wrong: boolean }

// tryPassword takes the password out of the field, sends it, and returns what to keep.
export async function tryPassword(api: PasswordApi | undefined, hash: string, field: PasswordField | null | undefined): Promise<Attempt> {
  const password = takePassword(field)
  if (!api) return { opened: false, problem: 'This app can only unlock a file in its own window.', wrong: false }
  if (!password) return { opened: false, problem: 'Type the password.', wrong: false }
  try {
    const answer = await api.send(hash, password)
    if (answer.ok) return { opened: true }
    return { opened: false, problem: answer.problem, wrong: !!answer.wrong }
  } catch {
    return { opened: false, problem: 'omni couldn’t try that password.', wrong: false }
  }
}

export const opensAgain = (path: string) => `${fileName(path)} is open. Ask the agent to read it again.`

// The fixture's api, for the gallery and the browser: one file that wants "swordfish"
// would be a real password in a test, so it accepts only the word below.
export const FIXTURE_PASSWORD = 'open-sesame-fixture'
