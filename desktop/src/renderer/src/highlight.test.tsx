import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { makeHighlighter, type WorkerLike } from './highlight'
import { Tokens } from './Tokens'
import { languageOf, MAX_LINE, tokenize } from './tokenize'

const colours = (lang: string, line: string) => {
  const spans = (tokenize(lang, [line])[0] ?? []) as number[]
  const out: string[] = []
  for (let i = 0; i < spans.length; i += 3) out.push(`${'kscn'[spans[i + 2] as number]}:${line.slice(spans[i], spans[i + 1])}`)
  return out
}

describe('tokenize', () => {
  it('finds keywords, strings, numbers and comments', () => {
    expect(colours('go', 'if r.Method != "GET" { // old 7')).toEqual(['k:if', 's:"GET"', 'c:// old 7'])
    expect(colours('js', 'const n = 0x1f + `a${b}`')).toEqual(['k:const', 'n:0x1f', 's:`a${b}`'])
    expect(colours('py', 'def f(x): return None  # nothing')).toEqual(['k:def', 'k:return', 'k:None', 'c:# nothing'])
  })

  it('does not read a keyword inside a longer word, or a number inside a name', () => {
    expect(colours('js', 'ifx = a1 + iffy')).toEqual([])
  })

  it('carries a block comment over lines, and a hunk header ends it', () => {
    const got = tokenize('go', ['a /* start', 'middle', 'end */ b', '/* open', null, 'func'])
    expect(got[0]).toEqual([2, 10, 2])
    expect(got[1]).toEqual([0, 6, 2])
    expect(got[2]).toEqual([0, 6, 2])
    expect(got[5]).toEqual([0, 4, 0]) // not a comment: the header ended it
  })

  it('handles an unterminated string and an escaped quote', () => {
    expect(colours('js', 'x = "open')).toEqual(['s:"open'])
    expect(colours('js', 'x = "a\\"b" y')).toEqual(['s:"a\\"b"'])
  })

  it('leaves a very long line alone past the limit', () => {
    const line = `"${'a'.repeat(MAX_LINE * 2)}"`
    const spans = tokenize('js', [line])[0] as number[]
    expect(Math.max(...spans.filter((_, i) => i % 3 === 1))).toBeLessThanOrEqual(MAX_LINE)
  })

  it('names a language by file or by fence, and not at all when it does not know', () => {
    expect(languageOf('api/orders.go')).toBe('go')
    expect(languageOf('src/App.tsx')).toBe('js')
    expect(languageOf('typescript')).toBe('js')
    expect(languageOf('Dockerfile')).toBeUndefined()
    expect(languageOf(undefined)).toBeUndefined()
  })
})

describe('Tokens', () => {
  it('draws the text it was given, and nothing in it is markup', () => {
    const text = '<img src=x onerror=alert(1)> "<b>" // <script>'
    const html = renderToStaticMarkup(<Tokens text={text} spans={tokenize('js', [text])[0]} />)
    expect(html).not.toContain('<img')
    expect(html).not.toContain('<b>')
    expect(html).not.toContain('<script>')
    expect(html.replace(/<[^>]+>/g, '')).toBe(text.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'))
  })

  it('is the plain text with no spans, and survives spans past the end', () => {
    expect(renderToStaticMarkup(<Tokens text="abc" />)).toBe('abc')
    expect(renderToStaticMarkup(<Tokens text="abc" spans={[1, 99, 0, 50, 60, 1]} />).replace(/<[^>]+>/g, '')).toBe('abc')
  })
})

// A worker that does what the test says.
function fake(behaviour: 'answers' | 'silent' | 'fails' | 'throws') {
  const made: Array<WorkerLike & { terminated: boolean }> = []
  const spawn = () => {
    const w: WorkerLike & { terminated: boolean } = {
      terminated: false,
      onmessage: null,
      onerror: null,
      terminate() {
        this.terminated = true
      },
      postMessage(m) {
        if (behaviour === 'answers') queueMicrotask(() => w.onmessage?.({ data: { id: m.id, spans: tokenize(m.language, m.lines) } }))
        else if (behaviour === 'fails') queueMicrotask(() => w.onmessage?.({ data: { id: m.id, error: 'boom' } }))
        else if (behaviour === 'throws') throw new Error('cannot clone')
      },
    }
    made.push(w)
    return w
  }
  return { spawn, made }
}

describe('the highlighter', () => {
  it('answers with spans from the worker', async () => {
    const { spawn } = fake('answers')
    const h = makeHighlighter(spawn)
    expect(await h.run('go', ['func', null])).toEqual([[0, 4, 0], []])
  })

  it('falls back to plain text when the worker reports a failure', async () => {
    expect(await makeHighlighter(fake('fails').spawn).run('go', ['x'])).toBeUndefined()
  })

  it('falls back when a worker cannot start, or cannot be sent to', async () => {
    expect(await makeHighlighter(() => { throw new Error('no workers') }).run('go', ['x'])).toBeUndefined()
    expect(await makeHighlighter(fake('throws').spawn).run('go', ['x'])).toBeUndefined()
  })

  it('gives up on a slow worker, throws it away, and the next file gets a new one', async () => {
    vi.useFakeTimers()
    try {
      const silent = fake('silent')
      const h = makeHighlighter(silent.spawn, 1000)
      const first = h.run('go', ['x'])
      vi.advanceTimersByTime(1001)
      expect(await first).toBeUndefined()
      expect(silent.made[0]?.terminated).toBe(true)
      void h.run('go', ['y'])
      expect(silent.made).toHaveLength(2)
    } finally {
      vi.useRealTimers()
    }
  })

  it('draws a file too long to read as plain text without asking the worker', async () => {
    const { spawn, made } = fake('answers')
    expect(await makeHighlighter(spawn).run('go', new Array(60_001).fill('x'))).toBeUndefined()
    expect(made).toHaveLength(0)
  })
})
