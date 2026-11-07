package peerproto

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// CounterBlock is how many sequence numbers a FileCounter reserves at a time. Each
// reservation is one synced write, and a crash loses what is left of a block.
const CounterBlock = 1000

// MemoryCounter counts in memory only. Tests use it.
type MemoryCounter struct {
	mu    sync.Mutex
	next  map[Pair]uint64
	epoch Epoch
}

// NewMemoryCounter starts every pair at 1.
func NewMemoryCounter() *MemoryCounter {
	return &MemoryCounter{next: map[Pair]uint64{}, epoch: NewEpoch()}
}

// Epoch implements Counter.
func (c *MemoryCounter) Epoch() Epoch { return c.epoch }

// Next implements Counter.
func (c *MemoryCounter) Next(p Pair) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next[p]++
	return c.next[p], nil
}

// FileCounter keeps each pair's counter in the identity directory by reserving
// blocks: before handing out a number past what is on disk, it writes the end of the
// next block and syncs, so a restart starts above anything handed out before and a
// number is never used twice. A restored backup takes numbers its original already
// used; see ErrClonedIdentity.
type FileCounter struct {
	mu    sync.Mutex
	dir   identity.PrivateDir
	block uint64
	pairs map[Pair]*reservation
	epoch Epoch
	// release gives up the lock held on the counters for the FileCounter's life, so
	// no second one, in this process or another, hands out the same numbers.
	release func() error
}

// counterLock is held by the one FileCounter open on a home's counters.
const counterLock = "send.lock"

// Epoch implements Counter.
func (c *FileCounter) Epoch() Epoch { return c.epoch }

type reservation struct{ next, limit uint64 }

// OpenFileCounter opens the counters under home and holds their lock until Close.
// While one is open, another, in this process or any other, gets identity.ErrInUse:
// two at once would hand out the same numbers, and peers would take this device for
// a clone.
func OpenFileCounter(home string) (*FileCounter, error) {
	d, err := identity.OpenPrivateDir(home, peersDirName)
	if err != nil {
		return nil, err
	}
	release, err := d.HoldLock(counterLock)
	if err != nil {
		return nil, fmt.Errorf("open the send counters: %w", err)
	}
	return &FileCounter{dir: d, block: CounterBlock, pairs: map[Pair]*reservation{}, epoch: NewEpoch(), release: release}, nil
}

// Close gives up the lock. The FileCounter hands out nothing after.
func (c *FileCounter) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pairs = nil
	return c.release()
}

func counterName(p Pair) string {
	return "send-" + hex.EncodeToString(p.From[:]) + "-" + hex.EncodeToString(p.To[:])
}

// Next implements Counter.
func (c *FileCounter) Next(p Pair) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pairs == nil {
		return 0, errors.New("the send counters are closed")
	}
	r := c.pairs[p]
	if r == nil {
		limit, err := c.read(p)
		if err != nil {
			return 0, err
		}
		r = &reservation{next: limit + 1, limit: limit}
		c.pairs[p] = r
	}
	if r.next > r.limit {
		limit := r.next - 1 + c.block
		if err := c.dir.WriteFile(counterName(p), binary.BigEndian.AppendUint64(nil, limit)); err != nil {
			return 0, fmt.Errorf("reserve sequence numbers: %w", err)
		}
		r.limit = limit
	}
	n := r.next
	r.next++
	return n, nil
}

// read is the highest number reserved for p, 0 for none.
func (c *FileCounter) read(p Pair) (uint64, error) {
	data, err := c.dir.ReadFile(counterName(p), 8)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if len(data) != 8 {
		return 0, fmt.Errorf("%s/%s isn't a counter omni wrote; it can't be trusted not to repeat a number", c.dir.Path(), counterName(p))
	}
	return binary.BigEndian.Uint64(data), nil
}
