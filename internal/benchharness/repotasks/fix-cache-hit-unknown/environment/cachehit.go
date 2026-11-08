// Package cachehit works out how much of a call's input the prompt cache served.
package cachehit

// Tokens are a call's input tokens by class. A nil class was not reported, which
// is not the same as zero.
type Tokens struct {
	Uncached   *int64
	CacheWrite *int64
	CacheRead  *int64
}

// CacheHit is the share of input served from the cache. A backend that reports no
// cache classes has an unknown rate, not a rate of zero.
func CacheHit(t Tokens) *float64 {
	var read, write, fresh int64
	if t.CacheRead != nil {
		read = *t.CacheRead
	}
	if t.CacheWrite != nil {
		write = *t.CacheWrite
	}
	if t.Uncached != nil {
		fresh = *t.Uncached
	}
	total := read + write + fresh
	if total == 0 {
		return nil
	}
	rate := float64(read) / float64(total)
	return &rate
}
