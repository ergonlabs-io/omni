import type { OmniClient } from '@ergonlabs/omni-client'
import type { DocumentApi } from './document'

export type Opener = (sessionId: string, path: string) => Promise<string | undefined>

// documentApi is a session's documents over the daemon's own method, and the main
// process's opener. Pages come back in the reply to this connection only, and are drawn
// and dropped: nothing keeps them.
export function documentApi(client: OmniClient, sessionId: string, opener: Opener | undefined): DocumentApi {
  return {
    pages: (turn, path, side, pages) => client.call('document.pages', pages?.length ? { sessionId, turnId: turn, path, side, pages } : { sessionId, turnId: turn, path, side }),
    open: async (path) => {
      if (!opener) throw new Error('Opening files works in the app, not in a browser.')
      const refused = await opener(sessionId, path)
      if (refused) throw new Error(refused)
    },
  }
}
