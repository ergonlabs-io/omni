// A reader for the TOML a project's settings are kept as, just enough to show what the
// project itself holds. The daemon owns the file's meaning and checks every write, so this
// never decides anything: it only finds a key's current value so a field can start from
// it. Anything it doesn't read (an inline table, a date, an array of tables, text it can't
// make sense of) is left out, and the screen then offers that key read-only rather than
// guess at it.

export type TomlValue = string | number | boolean | (string | number | boolean)[]

export type Toml = {
  // Dotted key to value, such as 'native.model' or 'mcp.github.enabled'.
  values: Map<string, TomlValue>
  // Keys (or tables) present that were not read.
  unread: Set<string>
}

class Stop extends Error {}

const ESC: Record<string, string> = { b: '\b', t: '\t', n: '\n', f: '\f', r: '\r', '"': '"', '\\': '\\' }

export function readToml(text: string): Toml {
  const values = new Map<string, TomlValue>()
  const unread = new Set<string>()
  let i = 0
  let table: string[] = []
  let arrayTable = false

  const skipSpace = () => {
    while (i < text.length && (text[i] === ' ' || text[i] === '\t')) i++
  }
  const skipLine = () => {
    while (i < text.length && text[i] !== '\n') i++
  }
  const skipBlank = () => {
    for (;;) {
      skipSpace()
      if (text[i] === '#') skipLine()
      if (text[i] === '\n' || text[i] === '\r') i++
      else return
    }
  }

  const keyPart = (): string => {
    skipSpace()
    const c = text[i]
    if (c === '"') return basicString()
    if (c === "'") return literalString()
    const m = /^[A-Za-z0-9_-]+/.exec(text.slice(i))
    if (!m) throw new Stop()
    i += m[0].length
    return m[0]
  }
  const dottedKey = (): string[] => {
    const parts = [keyPart()]
    for (;;) {
      skipSpace()
      if (text[i] !== '.') return parts
      i++
      parts.push(keyPart())
    }
  }

  function basicString(): string {
    if (text.startsWith('"""', i)) throw new Stop()
    i++
    let out = ''
    while (i < text.length) {
      const c = text[i++]
      if (c === '"') return out
      if (c === '\n') throw new Stop()
      if (c !== '\\') {
        out += c
        continue
      }
      const e = text[i++] ?? ''
      if (e === 'u' || e === 'U') {
        const n = e === 'u' ? 4 : 8
        const hex = text.slice(i, i + n)
        if (!/^[0-9a-fA-F]+$/.test(hex) || hex.length !== n) throw new Stop()
        out += String.fromCodePoint(parseInt(hex, 16))
        i += n
      } else if (e in ESC) out += ESC[e] ?? ''
      else throw new Stop()
    }
    throw new Stop()
  }
  function literalString(): string {
    if (text.startsWith("'''", i)) throw new Stop()
    const end = text.indexOf("'", i + 1)
    const nl = text.indexOf('\n', i)
    if (end < 0 || (nl >= 0 && nl < end)) throw new Stop()
    const out = text.slice(i + 1, end)
    i = end + 1
    return out
  }

  function value(): TomlValue {
    skipSpace()
    const c = text[i]
    if (c === '"') return basicString()
    if (c === "'") return literalString()
    if (c === '[') {
      i++
      const out: (string | number | boolean)[] = []
      for (;;) {
        skipBlank()
        if (text[i] === ']') {
          i++
          return out
        }
        const v = value()
        if (Array.isArray(v)) throw new Stop() // nested arrays aren't read
        out.push(v)
        skipBlank()
        if (text[i] === ',') i++
        else if (text[i] !== ']') throw new Stop()
      }
    }
    const m = /^[^\s,\]#}]+/.exec(text.slice(i))
    if (!m) throw new Stop()
    const word = m[0]
    i += word.length
    if (word === 'true') return true
    if (word === 'false') return false
    if (/^[+-]?(0|[1-9][0-9_]*)$/.test(word)) return Number(word.replaceAll('_', ''))
    if (/^[+-]?(0|[1-9][0-9_]*)(\.[0-9_]+)?([eE][+-]?[0-9_]+)?$/.test(word)) return Number(word.replaceAll('_', ''))
    throw new Stop() // an inline table, a date, a hex number
  }

  while (i < text.length) {
    skipBlank()
    if (i >= text.length) break
    const lineStart = i
    try {
      if (text[i] === '[') {
        arrayTable = text[i + 1] === '['
        i += arrayTable ? 2 : 1
        table = dottedKey()
        skipSpace()
        const close = arrayTable ? ']]' : ']'
        if (!text.startsWith(close, i)) throw new Stop()
        i += close.length
        if (arrayTable) unread.add(table.join('.'))
      } else {
        const key = dottedKey()
        skipSpace()
        if (text[i] !== '=') throw new Stop()
        i++
        const full = [...table, ...key].join('.')
        try {
          const v = value()
          if (!arrayTable) values.set(full, v)
        } catch (e) {
          if (!(e instanceof Stop)) throw e
          unread.add(full)
          i = lineStart
          skipLine()
        }
      }
      skipSpace()
      if (text[i] === '#') skipLine()
    } catch (e) {
      if (!(e instanceof Stop)) throw e
      // A line this reader can't follow: say that something is unread, and go on.
      unread.add(text.slice(lineStart, Math.min(text.indexOf('\n', lineStart) < 0 ? text.length : text.indexOf('\n', lineStart), lineStart + 60)).trim())
      i = lineStart
      skipLine()
    }
  }
  return { values, unread }
}
