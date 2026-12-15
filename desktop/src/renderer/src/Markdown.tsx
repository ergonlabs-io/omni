import { Children, isValidElement, memo, useMemo, type ReactNode } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { Copy } from './Copy'
import { useSpans } from './highlight'
import { linkTarget } from './link'
import { languageOf } from './tokenize'
import { Tokens } from './Tokens'

const ALLOWED = [
  'p', 'strong', 'em', 'del', 'code', 'pre', 'ul', 'ol', 'li', 'blockquote', 'a', 'img',
  'h1', 'h2', 'h3', 'h4', 'hr', 'br', 'table', 'thead', 'tbody', 'tr', 'th', 'td',
]

function text(node: ReactNode): string {
  if (typeof node === 'string') return node
  if (Array.isArray(node)) return node.map(text).join('')
  if (node && typeof node === 'object' && 'props' in node) return text((node.props as { children?: ReactNode }).children)
  return ''
}

// What a fenced block holds: its code, and the language its fence named.
function fenced(children: ReactNode): { code: string; language: string | undefined } | undefined {
  const only = Children.toArray(children)[0]
  if (!isValidElement(only)) return undefined
  const props = only.props as { className?: string; children?: ReactNode }
  if (typeof props.children !== 'string') return undefined
  return { code: props.children.replace(/\n$/, ''), language: languageOf(/language-(\S+)/.exec(props.className ?? '')?.[1]) }
}

// Code draws the block plain at once and in colour when the worker answers, and stays
// plain if it is slow or fails.
function Code({ code, language }: { code: string; language: string | undefined }) {
  const lines = useMemo(() => code.split('\n'), [code])
  const spans = useSpans(language, lines)
  return (
    <code>
      {lines.map((line, i) => (
        <span key={i}>
          <Tokens text={line} spans={spans?.[i]} />
          {i < lines.length - 1 ? '\n' : ''}
        </span>
      ))}
    </code>
  )
}

// A link opens through main, in the browser, and shows its host when its text doesn't
// already say where it goes. Anything but an https link is drawn as plain text.
function Link({ href, children }: { href: string | undefined; children: ReactNode }) {
  const target = linkTarget(href, text(children))
  if (!target) {
    return (
      <span className="link-off" title={href ? `Not opened: only https links open (${href})` : 'Not opened: only https links open'}>
        {children}
      </span>
    )
  }
  return (
    <a
      href={target.href}
      title={target.href}
      onClick={(e) => {
        e.preventDefault()
        void window.omni?.openExternal(target.href)
      }}
    >
      {children}
      {target.showHost && <> <span className="link-host">({target.host})</span></>}
    </a>
  )
}

// Markdown renders agent text, which may be hostile. Raw HTML stays text, because
// no rehype-raw is installed, and an image never loads: its URL could carry data
// out, so it shows as a note. Links open through main, showing where they go. Code
// gets Copy, and never Run.
// Memoised, since parsing is the dearest thing a row does and its text rarely changes.
export const Markdown = memo(function Markdown({ text: source }: { text: string }) {
  return (
    <ReactMarkdown
      remarkPlugins={[remarkGfm]}
      allowedElements={ALLOWED}
      unwrapDisallowed
      components={{
        img: ({ alt, src }) => <span className="image-note" title={src as string}>Image not loaded: {alt || 'no description'}</span>,
        a: ({ href, children }) => <Link href={href}>{children}</Link>,
        pre: ({ children }) => {
          const block = fenced(children)
          return (
          <div className="code">
            <Copy text={text(children).replace(/\n$/, '')} label="Copy code" />
            <pre>{block ? <Code code={block.code} language={block.language} /> : children}</pre>
          </div>
          )
        },
        td: ({ children }) => <td className={text(children).length <= 24 ? 'short' : undefined}>{children}</td>,
        th: ({ children }) => <th className={text(children).length <= 24 ? 'short' : undefined}>{children}</th>,
        table: ({ children }) => (
          <div className="table-box">
            <table>{children}</table>
          </div>
        ),
      }}
    >
      {source}
    </ReactMarkdown>
  )
})
