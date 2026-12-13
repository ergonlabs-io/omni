import { KINDS } from './tokenize'

// Tokens draws text with the spans a worker found in it. Every piece is a text node, so
// nothing in the text is ever read as markup.
export function Tokens({ text, spans }: { text: string; spans?: number[] }) {
  if (!spans || spans.length === 0) return <>{text}</>
  const parts: React.ReactNode[] = []
  let at = 0
  for (let i = 0; i < spans.length; i += 3) {
    const start = Math.max(at, spans[i] as number)
    const end = Math.min(text.length, spans[i + 1] as number)
    if (end <= start) continue
    if (start > at) parts.push(text.slice(at, start))
    parts.push(
      <span key={start} className={`tok-${KINDS[spans[i + 2] as number]}`}>
        {text.slice(start, end)}
      </span>,
    )
    at = end
  }
  if (at < text.length) parts.push(text.slice(at))
  return <>{parts}</>
}
