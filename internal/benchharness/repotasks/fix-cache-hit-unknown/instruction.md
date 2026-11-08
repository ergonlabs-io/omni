`CacheHit` in /app/cachehit.go returns the share of a call's input tokens that
were served from the prompt cache, as a pointer. A backend that doesn't report
cache reads or cache writes has an unknown rate, not a rate of zero, and
`CacheHit` gets that wrong: given only uncached input, it returns a pointer to 0
where it should return nil.

Fix it so it returns nil when neither the cache read nor the cache write count was
reported, and also when the total input is zero. When at least one of them was
reported, a class that is nil counts as 0 tokens. The rate is cache reads over
reads plus writes plus uncached input. Do not change the types or the function's
signature.
