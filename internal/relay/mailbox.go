package relay

import (
	"errors"
	"sync"
	"time"
)

// A pairing mailbox lets two devices that don't know each other's keys yet swap
// opaque messages (the pairing exchange, C3-05), under a random id one of them
// chose and passed to the other out of band. The first two devices to use the id
// are its two sides; anyone else is refused. A mailbox lives in memory only, for
// MailboxTTL from when it was opened, and holds a bounded amount: a relay restart
// ends a pairing, which then starts again.

var (
	errMailboxFull   = errors.New("mailbox is full")
	errMailboxClosed = errors.New("mailbox belongs to two other devices, or has expired")
	errTooManyBoxes  = errors.New("too many open mailboxes")
)

// perDeviceMailboxes caps the mailboxes any one device has open.
const perDeviceMailboxes = 8

type mailboxMsg struct {
	seq  uint32
	from ID
	data []byte
}

type mailbox struct {
	sides   []ID // at most two
	msgs    []mailboxMsg
	bytes   int
	expires time.Time
}

func (m *mailbox) has(dev ID) bool {
	for _, d := range m.sides {
		if d == dev {
			return true
		}
	}
	return false
}

// other is the side that isn't dev, if there is one.
func (m *mailbox) other(dev ID) (ID, bool) {
	for _, d := range m.sides {
		if d != dev {
			return d, true
		}
	}
	return ID{}, false
}

type mailboxes struct {
	ttl         time.Duration
	maxBytes    int
	maxMessages int
	max         int

	mu    sync.Mutex
	boxes map[ID]*mailbox
	open  map[ID]int // per device
}

func newMailboxes(c Config) *mailboxes {
	return &mailboxes{
		ttl: c.MailboxTTL.D(), maxBytes: c.MailboxMaxBytes, maxMessages: c.MailboxMaxMessages, max: c.MaxMailboxes,
		boxes: map[ID]*mailbox{}, open: map[ID]int{},
	}
}

// join opens the mailbox, or joins it as its second side. Called with mu held.
func (b *mailboxes) join(id, dev ID, now time.Time) (*mailbox, error) {
	m := b.boxes[id]
	if m != nil && !m.expires.After(now) {
		b.closeLocked(id, m)
		m = nil
	}
	if m == nil {
		if len(b.boxes) >= b.max || b.open[dev] >= perDeviceMailboxes {
			return nil, errTooManyBoxes
		}
		m = &mailbox{expires: now.Add(b.ttl)}
		b.boxes[id] = m
	}
	if m.has(dev) {
		return m, nil
	}
	if len(m.sides) >= 2 {
		return nil, errMailboxClosed
	}
	if b.open[dev] >= perDeviceMailboxes {
		return nil, errTooManyBoxes
	}
	m.sides = append(m.sides, dev)
	b.open[dev]++
	return m, nil
}

func (b *mailboxes) closeLocked(id ID, m *mailbox) {
	for _, d := range m.sides {
		if b.open[d]--; b.open[d] <= 0 {
			delete(b.open, d)
		}
	}
	delete(b.boxes, id)
}

// put leaves a message from dev, and returns its sequence number and the other
// side, if there is one yet, to tell.
func (b *mailboxes) put(id, dev ID, data []byte, now time.Time) (seq uint32, other ID, hasOther bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, err := b.join(id, dev, now)
	if err != nil {
		return 0, ID{}, false, err
	}
	if len(m.msgs) >= b.maxMessages || m.bytes+len(data) > b.maxBytes {
		return 0, ID{}, false, errMailboxFull
	}
	seq = uint32(len(m.msgs) + 1)
	m.msgs = append(m.msgs, mailboxMsg{seq: seq, from: dev, data: append([]byte(nil), data...)})
	m.bytes += len(data)
	other, hasOther = m.other(dev)
	return seq, other, hasOther, nil
}

// get returns the other side's messages after seq.
func (b *mailboxes) get(id, dev ID, after uint32, now time.Time) ([]mailboxMsg, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, err := b.join(id, dev, now)
	if err != nil {
		return nil, err
	}
	var out []mailboxMsg
	for _, msg := range m.msgs {
		if msg.seq > after && msg.from != dev {
			out = append(out, msg)
		}
	}
	return out, nil
}

// sweep closes expired mailboxes and returns how many it closed.
func (b *mailboxes) sweep(now time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for id, m := range b.boxes {
		if !m.expires.After(now) {
			b.closeLocked(id, m)
			n++
		}
	}
	return n
}

// limiter is a token bucket per sending device. Devices are keyed by id, so a
// reconnect doesn't refill the bucket.
type limiter struct {
	rate  float64
	burst float64

	mu      sync.Mutex
	buckets map[ID]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(rate float64, burst int) *limiter {
	return &limiter{rate: rate, burst: float64(burst), buckets: map[ID]*bucket{}}
}

func (l *limiter) allow(dev ID, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[dev]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[dev] = b
	}
	if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = min(l.burst, b.tokens+el*l.rate)
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// sweep forgets buckets that have filled up again, which are the same as none.
func (l *limiter) sweep(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for dev, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.buckets, dev)
		}
	}
}
