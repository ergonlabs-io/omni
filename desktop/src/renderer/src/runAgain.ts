// runAgain is what one press of Try again does. omni's own loop runs the failed turn over
// what it already holds, so the question isn't asked twice; only a wrapped agent has to be
// sent it again. Where that can't happen just now, put gives the words back to the box.
export function runAgain(t: {
  native: boolean
  open: boolean // the session takes a message just now
  last: string | undefined
  retry: () => Promise<void>
  resend: (text: string) => Promise<void>
  follow: () => void
  put: () => void
}): void {
  if (!t.open) return t.put()
  if (t.native) return void t.retry().then(t.follow, t.put)
  if (!t.last) return t.put()
  void t.resend(t.last).catch(t.put)
}
