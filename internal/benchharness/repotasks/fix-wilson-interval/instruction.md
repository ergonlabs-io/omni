`Wilson(passed, n)` in /app/wilson.go is meant to give the 95% Wilson score
interval for a proportion of `passed` successes in `n` trials. It collapses to a
zero-width interval when every trial passed or none did, and it should not: it
has to stay sensible at 0 of n and n of n.

Fix it. It must return the Wilson score interval (z = 1.959964), keep both ends
within [0, 1], and return [0, 1] when n is 0. Do not change the type or the
function's signature.
