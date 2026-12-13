// A small tokenizer for diffs and code blocks. It runs in a worker (highlight.worker.ts)
// and never builds HTML: it answers with where tokens start and stop, and the page draws
// the text itself. Agent-written text is never interpreted as markup. Colour stays state
// (§8 of docs/design.md), so tokens are told apart by weight and tone, not by hue.
export const KINDS = ['k', 's', 'c', 'n'] as const // keyword, string, comment, number
export type Kind = (typeof KINDS)[number]
// Flat triples: start, end, kind index.
export type Spans = number[]

export const MAX_LINE = 2000 // characters tokenised: past this a line stays plain
export const MAX_LINES = 60_000 // past this the file is drawn plain

type Lang = { line: string[]; block?: [string, string]; quotes: string; keywords: Set<string>; hash?: boolean }

const words = (s: string) => new Set(s.split(' '))
const C_LIKE = 'if else for while do switch case break continue return function class new this typeof instanceof in of try catch finally throw const let var import export from default async await yield static extends super null true false void delete'
const LANGS: Record<string, Lang> = {
  js: { line: ['//'], block: ['/*', '*/'], quotes: '"\'`', keywords: words(`${C_LIKE} interface type enum implements public private protected readonly as namespace declare undefined`) },
  json: { line: [], quotes: '"', keywords: words('true false null') },
  py: { line: ['#'], quotes: '"\'', keywords: words('def class if elif else for while return import from as try except finally raise with lambda pass break continue in is not and or None True False yield async await global nonlocal del assert') },
  go: { line: ['//'], block: ['/*', '*/'], quotes: '"\'`', keywords: words('func package import var const type struct interface map chan go defer return if else for range switch case default break continue select fallthrough goto nil true false') },
  rs: { line: ['//'], block: ['/*', '*/'], quotes: '"\'', keywords: words('fn let mut const static struct enum impl trait pub use mod crate self super match if else for while loop return break continue as in ref move async await dyn where type unsafe true false') },
  c: { line: ['//'], block: ['/*', '*/'], quotes: '"\'', keywords: words('if else for while do switch case break continue return struct union enum typedef static const void int char long short unsigned signed float double class public private protected new delete this namespace using template typename include define sizeof null nullptr true false final override interface extends implements import package try catch throw throws') },
  sh: { line: ['#'], quotes: '"\'', keywords: words('if then else elif fi for while do done case esac in function return exit export local set unset source true false') },
  rb: { line: ['#'], quotes: '"\'', keywords: words('def end class module if elsif else unless while until for do return yield begin rescue ensure raise require include extend self nil true false and or not then case when') },
  css: { line: [], block: ['/*', '*/'], quotes: '"\'', keywords: words('important') },
  yaml: { line: ['#'], quotes: '"\'', keywords: words('true false null yes no') },
  sql: { line: ['--'], block: ['/*', '*/'], quotes: '"\'', keywords: words('select from where insert into update delete create table drop alter join left right inner outer on group by order having limit and or not null as values set primary key') },
}
const ALIASES: Record<string, string> = {
  js: 'js', jsx: 'js', mjs: 'js', cjs: 'js', ts: 'js', tsx: 'js', javascript: 'js', typescript: 'js', jsonc: 'json', json: 'json',
  py: 'py', python: 'py', go: 'go', golang: 'go', rs: 'rs', rust: 'rs',
  c: 'c', h: 'c', cc: 'c', cpp: 'c', hpp: 'c', cs: 'c', java: 'c', kt: 'c', swift: 'c', 'c++': 'c', csharp: 'c', kotlin: 'c',
  sh: 'sh', bash: 'sh', zsh: 'sh', shell: 'sh', rb: 'rb', ruby: 'rb', css: 'css', scss: 'css', yml: 'yaml', yaml: 'yaml', toml: 'yaml', sql: 'sql',
}

// languageOf takes a file path or a code fence's name. Unknown is undefined, and plain.
export function languageOf(hint: string | undefined): string | undefined {
  if (!hint) return undefined
  const base = hint.split('/').at(-1) ?? hint
  const ext = base.includes('.') ? base.split('.').at(-1) : base
  return ALIASES[(ext ?? '').toLowerCase()]
}

const IDENT = /[A-Za-z_$]/
const IDENT_CHAR = /[A-Za-z0-9_$]/
const DIGIT = /[0-9]/

// tokenize returns the spans of every line, in order, so a block comment can carry from
// one line to the next. A null line (a hunk header) is skipped and ends any comment.
export function tokenize(language: string, lines: (string | null)[]): Spans[] {
  const lang = LANGS[language]
  const out: Spans[] = []
  let inBlock = false
  for (const raw of lines) {
    const spans: Spans = []
    out.push(spans)
    if (raw === null || !lang) {
      inBlock = false
      continue
    }
    const text = raw.length > MAX_LINE ? raw.slice(0, MAX_LINE) : raw
    let i = 0
    if (inBlock && lang.block) {
      const end = text.indexOf(lang.block[1])
      if (end === -1) {
        spans.push(0, text.length, 2)
        continue
      }
      i = end + lang.block[1].length
      spans.push(0, i, 2)
      inBlock = false
    }
    while (i < text.length) {
      const c = text[i] as string
      const comment = lang.line.find((p) => text.startsWith(p, i))
      if (comment) {
        spans.push(i, text.length, 2)
        break
      }
      if (lang.block && text.startsWith(lang.block[0], i)) {
        const end = text.indexOf(lang.block[1], i + lang.block[0].length)
        if (end === -1) {
          spans.push(i, text.length, 2)
          inBlock = true
          break
        }
        spans.push(i, end + lang.block[1].length, 2)
        i = end + lang.block[1].length
      } else if (lang.quotes.includes(c)) {
        let j = i + 1
        while (j < text.length && text[j] !== c) j += text[j] === '\\' ? 2 : 1
        const stop = Math.min(text.length, j + 1)
        spans.push(i, stop, 1)
        i = stop
      } else if (DIGIT.test(c) && (i === 0 || !IDENT_CHAR.test(text[i - 1] as string))) {
        let j = i + 1
        while (j < text.length && /[0-9A-Za-z_.]/.test(text[j] as string)) j++
        spans.push(i, j, 3)
        i = j
      } else if (IDENT.test(c)) {
        let j = i + 1
        while (j < text.length && IDENT_CHAR.test(text[j] as string)) j++
        if (lang.keywords.has(text.slice(i, j))) spans.push(i, j, 0)
        i = j
      } else {
        i++
      }
    }
  }
  return out
}
