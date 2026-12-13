import type { OmniClient } from '@ergonlabs/omni-client'
import type { BrowserApi } from './browser'

// browserApi is a session's browser over the daemon's own methods. Frames come as
// notifications to this connection only, and are drawn and dropped.
export function browserApi(client: OmniClient, sessionId: string, projectId?: string): BrowserApi {
  const chrome = typeof window === 'undefined' ? undefined : window.omni?.chrome
  return {
    watch: async ({ onState, onFrame }) => {
      const w = await client.browserWatch({ sessionId, frames: true }, { onState, onFrame })
      return { state: w.result.state, stop: () => void w.unwatch().catch(() => {}) }
    },
    open: (url) => client.call('browser.open', url ? { sessionId, url } : { sessionId }),
    navigate: (url) => client.call('browser.navigate', { sessionId, url }),
    back: () => client.call('browser.back', { sessionId }),
    forward: () => client.call('browser.forward', { sessionId }),
    reload: () => client.call('browser.reload', { sessionId }),
    selectTab: (tab) => client.call('browser.selectTab', { sessionId, tab }),
    closeTab: (tab) => client.call('browser.closeTab', { sessionId, tab }),
    takeover: () => client.call('browser.takeover', { sessionId }),
    handBack: () => client.call('browser.handBack', { sessionId }),
    input: async (events) => void (await client.call('browser.input', { sessionId, events })),
    popOut: async () => void (await client.call('browser.popOut', { sessionId })),
    resize: async (width, height) => void (await client.call('browser.resize', { sessionId, width, height })),
    signIns: () => client.call('browser.signIns', { sessionId }),
    signOut: (site) => client.call('browser.signOut', { sessionId, site }),
    clearBrowser: async () => {
      if (!projectId) throw new Error('This session has no project browser to clear.')
      await client.call('project.clearBrowser', { projectId })
    },
    installChrome: chrome?.available ? async (onLine) => {
      const stop = chrome.onOutput(onLine)
      try {
        return await chrome.install()
      } finally {
        stop()
      }
    } : undefined,
  }
}
