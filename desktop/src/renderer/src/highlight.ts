import { useEffect, useState } from 'react'
import type { Answer, Request } from './highlight.worker'
import { MAX_LINES } from './tokenize'

// Highlighting happens in a worker and arrives late. Until it does, and for good if it
// is slow or fails, the text is drawn plain, which is always right.
export const SLOW_MS = 3000

export type WorkerLike = {
  postMessage(message: Request): void
  terminate(): void
  onmessage: ((e: { data: Answer }) => void) | null
  onerror: ((e: unknown) => void) | null
}

export type Highlighter = { run(language: string, lines: (string | null)[]): Promise<number[][] | undefined> }

// A worker that hangs is thrown away, so the next file gets a fresh one and doesn't
// queue behind it. A worker that can't start gives plain text every time.
export function makeHighlighter(spawn: () => WorkerLike, slowMs = SLOW_MS): Highlighter {
  let worker: WorkerLike | undefined
  let next = 1
  const waiting = new Map<number, (spans: number[][] | undefined) => void>()

  const drop = () => {
    worker?.terminate()
    worker = undefined
    for (const done of waiting.values()) done(undefined)
    waiting.clear()
  }
  const start = (): WorkerLike | undefined => {
    if (worker) return worker
    try {
      const w = spawn()
      w.onmessage = (e) => {
        const done = waiting.get(e.data.id)
        waiting.delete(e.data.id)
        done?.('spans' in e.data ? e.data.spans : undefined)
      }
      w.onerror = drop
      return (worker = w)
    } catch {
      return undefined
    }
  }

  return {
    run(language, lines) {
      if (lines.length > MAX_LINES) return Promise.resolve(undefined)
      const w = start()
      if (!w) return Promise.resolve(undefined)
      const id = next++
      return new Promise((resolve) => {
        const timer = setTimeout(() => {
          if (waiting.has(id)) drop()
        }, slowMs)
        waiting.set(id, (spans) => {
          clearTimeout(timer)
          resolve(spans)
        })
        try {
          w.postMessage({ id, language, lines })
        } catch {
          drop()
        }
      })
    },
  }
}

let shared: Highlighter | undefined
const page = (): Highlighter =>
  (shared ??= makeHighlighter(() => new Worker(new URL('./highlight.worker.ts', import.meta.url), { type: 'module' }) as unknown as WorkerLike))

// useSpans is undefined until the worker answers, and stays undefined if it can't.
export function useSpans(language: string | undefined, lines: (string | null)[]): number[][] | undefined {
  const [got, setGot] = useState<{ lines: (string | null)[]; spans: number[][] }>()
  useEffect(() => {
    if (!language || lines.length === 0) return
    let live = true
    void page()
      .run(language, lines)
      .then((spans) => {
        if (live && spans) setGot({ lines, spans })
      })
    return () => {
      live = false
    }
  }, [language, lines])
  return got?.lines === lines ? got.spans : undefined
}
