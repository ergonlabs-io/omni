import { createContext, useContext, useEffect, useState } from 'react'

// After a no in omni's dialog the daemon won't ask the person for a while, and says how
// long (its asks_paused refusals). AsksPaused is when that ends for the session shown,
// as Date.now() counts, taken once the daemon's answer was here, so never earlier than
// its own end. A card whose Allow would go to that dialog keeps it off until then and
// says why. Nothing presses it when the time is up, and no press is kept for later: the
// daemon alone decides whether to ask, whatever this says.
export const AsksPaused = createContext<number | undefined>(undefined)

// usePausedFor is how many whole seconds are left of the pause, rounded up, or 0 once
// there is none. It counts down while there is one.
export function usePausedFor(): number {
  const until = useContext(AsksPaused)
  const [now, setNow] = useState(() => Date.now())
  const left = until === undefined ? 0 : until - now
  useEffect(() => {
    if (left <= 0) return
    const tick = setTimeout(() => setNow(Date.now()), Math.min(1000, left))
    return () => clearTimeout(tick)
  }, [left])
  return left > 0 ? Math.ceil(left / 1000) : 0
}

// pauseWords says why Allow is off, and for how long.
export function pauseWords(seconds: number): string {
  const wait = seconds >= 120 ? `${Math.ceil(seconds / 60)} minutes` : seconds === 1 ? '1 second' : `${seconds} seconds`
  return `After a no, omni waits before it asks you again, so Allow won’t count for ${wait}. It turns back on then; reject still works now.`
}
