import { useEffect, useState } from 'react'
import type { KeyListResult } from '@ergonlabs/omni-client'
import { fixNow, type KeyFix, providerName } from './keys'
import { message } from './McpSignIn'

// What a session refused for a missing key can do about it. The add itself happens in
// Settings, where the key's field is: this never takes one.
export type KeyFixApi = {
  list: () => Promise<KeyListResult>
  enable: (provider: string) => Promise<void> // in this session's project
  add: (provider: string) => void // opens API providers on it, for this session's project
  replace?: (where: { gateway?: string; provider?: string }) => void // opens the form that holds a refused key
  project?: string
  projectName?: string
}

export function KeyFixRow({ fix, api }: { fix: KeyFix; api: KeyFixApi | undefined }) {
  const [keys, setKeys] = useState<KeyListResult>()
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string>()
  useEffect(() => {
    if (!api) return
    let gone = false
    const check = () => void api.list().then((k) => !gone && setKeys(k), () => {})
    check()
    window.addEventListener('focus', check)
    return () => {
      gone = true
      window.removeEventListener('focus', check)
    }
  }, [api])
  if (!api) return null

  const now = fixNow(fix, keys, api.project) ?? fix.action
  const label = providerName(fix.provider)
  const where = api.projectName ?? 'this project'
  const a = /^[AEIOU]/.test(label) ? 'an' : 'a'
  const enable = async () => {
    setBusy(true)
    setProblem(undefined)
    try {
      await api.enable(fix.provider)
      setKeys(await api.list())
    } catch (e) {
      setProblem(message(e))
    }
    setBusy(false)
  }

  return (
    <div className="key-fix" role="group" aria-label={`A ${label} key for ${where}`}>
      {now === 'done' ? (
        <span>Your {label} key covers {where} now. Send a message to carry on.</span>
      ) : now === 'enable' ? (
        <>
          <span>You have {a} {label} key, and it isn’t enabled in {where}.</span>
          <button className="btn small primary" disabled={busy || !api.project} onClick={() => void enable()}>
            Enable in {where}
          </button>
        </>
      ) : (
        <>
          <span>Add {a} {label} key for {where}, and send a message to carry on.</span>
          <button className="btn small primary" onClick={() => api.add(fix.provider)}>
            Add {a} {label} key
          </button>
        </>
      )}
      {problem && <span className="key-fix-bad">{problem}</span>}
    </div>
  )
}
