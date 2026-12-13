// One connection, kept: when it fails or is lost it is tried again, once. A connection
// can fail in two ways at the same moment (its close, and the call that was waiting on
// it), and each used to start its own loop; here each try can schedule one next try.
//
// run opens the connection and returns once it is up. It calls lost() when the
// connection ends later; a failure while opening is the same as lost().
export function reconnecting(run: (lost: () => void) => Promise<void>, later: (again: () => void) => void): void {
  const attempt = () => {
    let spent = false
    const again = () => {
      if (spent) return
      spent = true
      later(attempt)
    }
    run(again).catch(again)
  }
  attempt()
}
