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
    can: ['Package registries, unless the session is tainted', 'github.com, which taints the session', 'Any other site only once you open it'],
    rest,
  }
}

const SHORT = [/^Run with (?:network|full) access(?=: )/, /^Let this session's commands connect to \S+ from now on(?=\. )/]

// askedFor is a request's title without the explanation after it.
export const askedFor = (title: string): string => SHORT.map((p) => p.exec(title)?.[0]).find(Boolean) ?? title
