package daemon

import (
	"sync"
	"time"
)

// The per-peer receive limit (security model, layer 2: "per-peer rate and size
// limits"). Each paired device may have only so many session messages delivered
// here in a while, counted by the key policy goes by. One past the limit is refused
// for good, as any other refusal is: logged by ids, counted in status as
// rate_limited, and removed from the inbox. It never reaches a session.
//
// The limit is a token bucket in delivery time. A device that comes back after a
// long time away has its peers' backlog delivered at once, so the burst is
// generous; past it, a peer gets peerRecvPerSecond.

// remoteRateLimited is a session message refused for its sender's rate.
const remoteRateLimited = "rate_limited"

// What one paired device may have delivered. A test lowers them.
var (
	peerRecvBurst     = 120
	peerRecvPerSecond = 0.5
)

// peerRates are the paired devices' buckets, by the key policy goes by. The zero
// value is ready.
type peerRates struct {
	mu      sync.Mutex
	buckets map[string]*peerBucket
}

type peerBucket struct {
	tokens float64
	last   time.Time
}

// allow takes one message from key at now, and reports whether its rate allows it.
func (r *peerRates) allow(key string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.buckets == nil {
		r.buckets = map[string]*peerBucket{}
	}
	burst := float64(peerRecvBurst)
	b := r.buckets[key]
	if b == nil {
		b = &peerBucket{tokens: burst, last: now}
		r.buckets[key] = b
	}
	if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = min(burst, b.tokens+el*peerRecvPerSecond)
		b.last = now
	}
	// Forget buckets that have filled again; they are the same as none.
	for k, o := range r.buckets {
		if o != b && o.tokens+now.Sub(o.last).Seconds()*peerRecvPerSecond >= burst {
			delete(r.buckets, k)
		}
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
