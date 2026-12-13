import { Fragment, useMemo } from 'react'
import { type CommandLine, formatCommand } from '@ergonlabs/omni-client'

// Agent text on an approval, drawn so that what a person reads is all there is: anything
// hidden or direction-changing (zero-width characters, bidi overrides, controls, tag
// characters...) is spelled out in a mark, the way the command is. formatCommand is the
// one place that decides what counts.

// Marked draws a field inline. A line break shows as a mark too, so a title can't push
// its second half out of sight.
export function Marked({ text }: { text: string }) {
  const lines = useMemo(() => formatCommand(text).lines, [text])
  return lines.map((line, i) => (
    <Fragment key={i}>
      {i > 0 && <span className="hidden-char">↵</span>}
      <Parts line={line} />
    </Fragment>
  ))
}

// MarkedLines draws a field of several lines, one block a line.
export function MarkedLines({ text }: { text: string }) {
  const lines = useMemo(() => formatCommand(text).lines, [text])
  return <CommandLines lines={lines} />
}

function Parts({ line }: { line: CommandLine }) {
  if (line.type === 'blank') return <span className="blanks">⋯ {line.count} blank lines</span>
  return line.parts.map((p, j) =>
    p.hidden ? (
      <span key={j} className="hidden-char">
        {p.text}
      </span>
    ) : (
      <Fragment key={j}>{p.text}</Fragment>
    ),
  )
}

// What the text holds and a person wouldn't see is drawn, never obeyed.
export function CommandLines({ lines }: { lines: CommandLine[] }) {
  return lines.map((line, i) =>
    line.type === 'blank' ? (
      <div key={i} className="blanks">
        ⋯ {line.count} blank lines
      </div>
    ) : (
      <div key={i}>{line.parts.length === 0 ? ' ' : <Parts line={line} />}</div>
    ),
  )
}

// spelled is the same marking as plain text, for where no element can go (a <select>'s
// options): each hidden character becomes [U+XXXX], and a line break [↵].
export function spelled(text: string): string {
  return formatCommand(text)
    .lines.map((line) => (line.type === 'blank' ? `[${line.count} blank lines]` : line.parts.map((p) => (p.hidden ? `[${p.text}]` : p.text)).join('')))
    .join('[↵]')
}
