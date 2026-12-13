import type { OmniClient } from '@ergonlabs/omni-client'
import type { UnlockAnswer, UnlockInput } from '../../main/documentPassword'
import type { DocumentAsk, PasswordApi } from './passwords'

type Unlock = (input: UnlockInput) => Promise<UnlockAnswer>

// passwordApi lists a session's waiting asks over the app's connection, and sends a
// password only through the main process's own call (documents:unlock), never over this
// connection. Nothing here keeps a password.
export function passwordApi(client: OmniClient, sessionId: string, bridge: { unlock: Unlock } | undefined): PasswordApi {
  return {
    asks: async (): Promise<DocumentAsk[]> => ((await client.call('document.passwordAsks', { sessionId })).asks ?? []).map((a) => ({ ...a, wrong: a.wrong ?? undefined })),
    send: async (hash, password) => {
      if (!bridge) return { ok: false, problem: 'This app can only unlock a file in its own window.' }
      return bridge.unlock({ sessionId, hash, password })
    },
  }
}
