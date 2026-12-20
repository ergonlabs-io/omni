// The daemon titles a request to leave the sandbox with the whole of what it opens, in one
// paragraph (internal/tools/bash.go in omni). The card says the same as a short list, and
// a line about an answered request needs only what was asked.

// What the daemon says network access reaches, word for word. A daemon that says anything
// else is shown in its own words, so the list can never claim what this one didn't.
const NETWORK =
  'Run with network access: network for this command, through omni\'s egress proxy, with the same folders: the package registries ' +
  'while the session isn\'t tainted, and github.com, which taints the session, and any other host only once a person opens it. '

const SOCKETS: Record<string, string> = {
  'Unix sockets stay closed. Protected paths stay closed.': 'Same folders. Unix sockets and protected paths stay closed.',
  'Unix sockets outside the session\'s folders stay closed. Protected paths stay closed.': 'Same folders. Protected paths, and Unix sockets outside them, stay closed.',
}

export type Reach = { title: string; can: string[]; rest: string }

export function networkReach(title: string): Reach | undefined {
  const rest = title.startsWith(NETWORK) ? SOCKETS[title.slice(NETWORK.length)] : undefined
  if (!rest) return undefined
  return {
    title: 'Run with network access',
    can: ['Package registries, until omni has read something from outside', 'github.com, after which omni checks with you as it does after a web page', 'Any other site only once you open it'],
    rest,
  }
}

// What the daemon says full access opens on a Mac, word for word, in both of its forms:
// with omni's own ports shut to the command, and without. internal/tools/bash.go in omni.
const FULL_FLOOR =
  'and write access to the whole machine. Unix sockets stay closed. Protected paths such as SSH keys, omni\'s own data and your shell startup files stay closed. ' +
  'Git hooks and folders such as .vscode and .claude are protected only in this session\'s folders, so the command can change them in other projects.'
const FULL = [
  'Run with full access: network to anything this computer can reach, including services running on it (such as databases and dev servers), your local network and cloud metadata addresses, ' +
    'but not omni\'s own services that are running when it starts, such as its model proxy, ' +
    FULL_FLOOR,
  'Run with full access: network to anything this computer can reach, including services running on it (such as omni\'s model proxy, databases and dev servers), your local network and cloud metadata addresses, ' +
    FULL_FLOOR,
]

// fullReach is full access in everyday words, for a daemon that says exactly what this
// one does on a Mac. Anything else is shown in the daemon's own words.
export function fullReach(title: string): Reach | undefined {
  if (!FULL.includes(title)) return undefined
  return {
    title: 'Run with full access to your Mac',
    can: [
      'Change or delete files anywhere on your Mac, not only in this session\'s folders',
      'Reach anything on the internet, on your home or office network, and other programs running on your Mac',
      // omni protects these only in this session's folders (FULL_FLOOR's last sentence).
      'Change files in your other projects that run programs by themselves, such as Git hooks and .vscode or .claude folders',
    ],
    rest: 'Some protected things, such as your SSH keys, omni\'s own data and your shell settings, stay locked.',
  }
}

const SHORT = [/^Run with (?:network|full) access(?=: )/, /^Let this session's commands (?:you allow )?connect to \S+ from now on(?=\. )/]

// askedFor is a request's title without the explanation after it.
export const askedFor = (title: string): string => SHORT.map((p) => p.exec(title)?.[0]).find(Boolean) ?? title

// A native call's command is its arguments as JSON, which the daemon keeps exactly as
// the model sent them. The card shows the command as itself and each other argument
// under its name, every value whole. Anything it can't read that way is shown as it
// came: duplicate keys (JSON.parse keeps the last), and keys Go's decoder would take
// for one another ("Command" for command, the last winning), so a key that isn't
// plain ASCII too, since Go folds "ſ" to "s".
export type CallArgs = { command: string; others: [string, string][] }

export function callArgs(text: string): CallArgs | undefined {
  if (!text.startsWith('{')) return undefined
  let args: unknown
  try {
    args = JSON.parse(text)
  } catch {
    return undefined
  }
  if (!args || typeof args !== 'object' || Array.isArray(args)) return undefined
  const keys = topKeys(text)
  if (!keys || keys.some((k) => !/^[\x20-\x7e]*$/.test(k)) || new Set(keys.map((k) => k.toLowerCase())).size !== keys.length) return undefined
  const record = args as Record<string, unknown>
  const command = record.command
  if (typeof command !== 'string') return undefined
  const others: [string, string][] = keys.filter((k) => k !== 'command').map((k) => [k, typeof record[k] === 'string' ? (record[k] as string) : JSON.stringify(record[k])])
  return { command, others }
}

// topKeys are a JSON object's own keys, in order, repeats kept. text has parsed.
function topKeys(text: string): string[] | undefined {
  const keys: string[] = []
  let depth = 0
  for (let i = 0; i < text.length; i++) {
    const c = text[i]
    if (c === '"') {
      let j = i + 1
      while (j < text.length && text[j] !== '"') j += text[j] === '\\' ? 2 : 1
      if (depth === 1) {
        let k = j + 1
        while (k < text.length && /\s/.test(text[k] as string)) k++
        if (text[k] === ':') keys.push(JSON.parse(text.slice(i, j + 1)) as string)
      }
      i = j
    } else if (c === '{' || c === '[') depth++
    else if (c === '}' || c === ']') depth--
  }
  return depth === 0 ? keys : undefined
}

// Why a tainted session's person is asked, in their words. What was taken in is named
// by the card, quoted, from the session's first taint mark, when the window has it:
// a file on this Mac is not a web page, and the person should be told which it was.
export const WHY_ASKED_LEAD = "Earlier in this task omni took in something from outside this task's folders"
export const WHY_ASKED_TAIL = 'so it checks with you before anything that could act on it.'

// sites are the host:port names a yes opens from now on, as a person reads them.
export const sites = (hosts: string[]): string[] => hosts.map((h) => h.replace(/:(443|80)$/, ''))

// unaskedWords is the daemon's count of files that steps nobody was asked about left
// in the session's own folder, in omni's words (as its dialog says it).
export const unaskedWords = (n: number): string =>
  n === 1 ? "1 file that steps you weren't asked about left in this session's own folder" : `${n} files that steps you weren't asked about left in this session's own folder`

// A Part is one exact piece of a call, under a label in words.
export type Part = { label: string; text: string }

// editParts are an Edit call's exact pieces, each under its name: the whole path, what
// it takes out and what it puts in, or the patch as written. Only for the forms drawn
// here, every key known and each once; any other form is shown as its JSON.
export function editParts(text: string): Part[] | undefined {
  let args: unknown
  try {
    args = JSON.parse(text)
  } catch {
    return undefined
  }
  if (!args || typeof args !== 'object' || Array.isArray(args)) return undefined
  const keys = topKeys(text)
  if (!keys || new Set(keys).size !== keys.length) return undefined
  const r = args as Record<string, unknown>
  const str = (k: string) => typeof r[k] === 'string'
  if (keys.includes('patch')) {
    if (!keys.every((k) => k === 'patch' || k === 'workdir') || !keys.every(str)) return undefined
    const parts: Part[] = []
    if (keys.includes('workdir')) parts.push({ label: 'In the folder', text: r.workdir as string })
    parts.push({ label: 'The change, exactly as written', text: r.patch as string })
    return parts
  }
  if (!keys.every((k) => ['path', 'old_str', 'new_str', 'replace_all'].includes(k))) return undefined
  if (!str('path') || !str('old_str') || !str('new_str')) return undefined
  if (keys.includes('replace_all') && typeof r.replace_all !== 'boolean') return undefined
  const every = r.replace_all === true
  return [
    { label: 'The file', text: r.path as string },
    { label: every ? 'Takes out, in every place it appears' : 'Takes out', text: r.old_str as string },
    { label: (r.new_str as string) === '' ? 'Puts in nothing' : 'Puts in', text: r.new_str as string },
  ]
}
