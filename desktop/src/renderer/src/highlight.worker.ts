// The only place a file is scanned for tokens, so a large one can't hold up typing or
// scrolling on the page. It takes text and answers with positions, nothing more.
import { tokenize } from './tokenize'

export type Request = { id: number; language: string; lines: (string | null)[] }
export type Answer = { id: number; spans: number[][] } | { id: number; error: string }

self.onmessage = (e: MessageEvent<Request>) => {
  const { id, language, lines } = e.data
  try {
    ;(self as unknown as Worker).postMessage({ id, spans: tokenize(language, lines) } satisfies Answer)
  } catch (error) {
    ;(self as unknown as Worker).postMessage({ id, error: error instanceof Error ? error.message : String(error) } satisfies Answer)
  }
}
