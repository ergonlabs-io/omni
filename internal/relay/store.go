package relay

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The offline queue keeps every envelope in a file of its own, so that a crash
// loses at most the one being written and a restart rebuilds the index by listing
// the directory. What has been delivered goes in one append-only log per
// recipient:
//
//	<data>/queue/<recipient hex>/<relay id hex>.env   an envelope waiting
//	<data>/queue/<recipient hex>/acks.log            delivery records (tombstones)
//
// A .env file is envMagic, the sender's device id, when it arrived (unix nanos),
// its place in the relay's arrival order and the envelope as it came. It is
// written whole beside its final name and renamed into place.
//
// acks.log is ackMagic and then fixed-size records: relay id, sender id, and when
// the record can go. A record stays until the envelope would have expired, so that
// a sender's retry after delivery is recognised and not delivered twice. Records
// are appended and synced one at a time; a record cut short by a crash is dropped
// on load. Sweep rewrites the log without the records that have expired.
//
// Delivery records aren't free: each one counts TombstoneCost bytes against its
// recipient's max_queue_bytes and the store's max_store_bytes, and a recipient
// holds at most MaxQueueEntries envelopes and records together. A device that
// sends itself envelopes and acks them fills its own quota, not the disk.
// Directories are 0700 and files 0600.
const (
	queueDir   = "queue"
	envSuffix  = ".env"
	ackLogName = "acks.log"
	tmpPrefix  = ".tmp-"
	envMagic   = "OMNIRQ1\n"
	ackMagic   = "OMNIRA2\n"
	envMetaLen = len(envMagic) + 16 + 8 + 8
	ackRecLen  = 16 + 16 + 8

	// TombstoneCost is what one delivery record counts against the byte quotas:
	// its record in the log, and the relay's memory for it, with room to spare.
	TombstoneCost = 128
)

var (
	errExpired   = errors.New("expired")
	errQueueFull = errors.New("recipient's queue is full")
	errStoreFull = errors.New("relay's store is full")
	errConflict  = errors.New("relay id already used by another sender")
)

// StoreLimits bound the offline queue.
type StoreLimits struct {
	// Retention is the longest an envelope or its delivery record is kept.
	Retention time.Duration
	// MaxQueueBytes caps one recipient's envelopes plus TombstoneCost for each of
	// its delivery records.
	MaxQueueBytes int64
	// MaxStoreBytes is the same, for everyone together.
	MaxStoreBytes int64
	// MaxQueueEntries caps one recipient's envelopes and delivery records,
	// counted together, so that an ack never takes it over.
	MaxQueueEntries int
}

type item struct {
	rid      ID
	from     ID
	size     int
	received time.Time
	drop     time.Time
	seq      uint64
	gone     bool // acked or dropped; still in queue.order until it is compacted
}

type tombstone struct {
	from ID
	drop time.Time
}

type queue struct {
	items   map[ID]*item
	order   []*item // by seq, the order envelopes go out in
	dead    int     // items in order that are gone
	tombs   map[ID]tombstone
	logRecs int // records in acks.log, expired ones included
	envs    int64
}

func (q *queue) charged() int64 { return q.envs + int64(len(q.tombs))*TombstoneCost }
func (q *queue) empty() bool    { return len(q.items) == 0 && len(q.tombs) == 0 }

// Store is the relay's offline queue on disk. It holds ciphertext only, and keeps
// none of it in memory: the index is ids, sizes and times.
type Store struct {
	dir    string
	limits StoreLimits

	mu     sync.Mutex
	queues map[ID]*queue
	total  int64 // charged, across all queues
	seq    uint64
}

// OpenStore opens, or makes, the queue under dataDir.
func OpenStore(dataDir string, limits StoreLimits) (*Store, error) {
	if err := privateDir(dataDir); err != nil {
		return nil, err
	}
	dir := filepath.Join(dataDir, queueDir)
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, limits: limits, queues: map[ID]*queue{}}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// privateDir makes dir 0700, or checks that it is a directory of this user's that
// nobody else can read.
func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s isn't a directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to user %d, not to the relay's user %d", dir, st.Uid, os.Getuid())
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s is %04o: the relay's data must be 0700. Fix it with: chmod 0700 %s", dir, perm, dir)
	}
	return nil
}

func (s *Store) queueFor(to ID) *queue {
	q := s.queues[to]
	if q == nil {
		q = &queue{items: map[ID]*item{}, tombs: map[ID]tombstone{}}
		s.queues[to] = q
	}
	return q
}

func (s *Store) load() error {
	recipients, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, r := range recipients {
		to, err := ParseID(r.Name())
		if err != nil || !r.IsDir() {
			continue
		}
		rdir := filepath.Join(s.dir, r.Name())
		if err := privateDir(rdir); err != nil {
			return err
		}
		q := s.queueFor(to)
		if err := s.loadAcks(to, q); err != nil {
			return err
		}
		files, err := os.ReadDir(rdir)
		if err != nil {
			return err
		}
		for _, f := range files {
			name := f.Name()
			path := filepath.Join(rdir, name)
			if strings.HasPrefix(name, tmpPrefix) {
				os.Remove(path) // a write that never finished
				continue
			}
			base, ok := strings.CutSuffix(name, envSuffix)
			if !ok {
				continue
			}
			rid, err := ParseID(base)
			if err != nil {
				continue
			}
			it, err := s.readMeta(path, rid)
			if err != nil {
				return err
			}
			s.seq = max(s.seq, it.seq)
			if _, acked := q.tombs[rid]; acked {
				// Acked, and the envelope's removal didn't happen before a crash.
				os.Remove(path)
				continue
			}
			q.items[rid] = it
			q.order = append(q.order, it)
			q.envs += int64(it.size)
		}
		// Envelopes go out in the order they came.
		slices.SortFunc(q.order, func(a, b *item) int {
			if c := cmp.Compare(a.seq, b.seq); c != 0 {
				return c
			}
			return bytes.Compare(a.rid[:], b.rid[:])
		})
		if q.empty() {
			delete(s.queues, to)
			continue
		}
		s.total += q.charged()
	}
	return nil
}

// loadAcks reads a recipient's delivery log, and cuts off a record a crash left
// half written so that the next one appended lines up.
func (s *Store) loadAcks(to ID, q *queue) error {
	path := s.ackPath(to)
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if len(data) < len(ackMagic) || string(data[:len(ackMagic)]) != ackMagic {
		return fmt.Errorf("%s isn't a delivery log", path)
	}
	recs := data[len(ackMagic):]
	whole := len(recs) / ackRecLen * ackRecLen
	if whole != len(recs) {
		if err := f.Truncate(int64(len(ackMagic) + whole)); err != nil {
			return err
		}
	}
	for off := 0; off < whole; off += ackRecLen {
		r := recs[off : off+ackRecLen]
		var t tombstone
		rid := ID(r[:16])
		copy(t.from[:], r[16:32])
		t.drop = time.Unix(0, int64(binary.BigEndian.Uint64(r[32:])))
		q.tombs[rid] = t
		q.logRecs++
	}
	return nil
}

func (s *Store) readMeta(path string, rid ID) (*item, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	meta := make([]byte, envMetaLen)
	if _, err := f.ReadAt(meta, 0); err != nil || string(meta[:len(envMagic)]) != envMagic {
		return nil, fmt.Errorf("%s isn't a queued envelope", path)
	}
	size := int(info.Size()) - envMetaLen
	// The header is as long as its suite says, so read as much as the longest
	// header and a tag, or the whole envelope if it is shorter.
	if size < 0 {
		return nil, fmt.Errorf("%s is truncated", path)
	}
	hdr := make([]byte, min(size, MaxHeaderLen+MinCiphertext))
	if _, err := f.ReadAt(hdr, int64(envMetaLen)); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	h, err := ParseHeader(hdr)
	if err != nil || h.RelayID != rid {
		return nil, fmt.Errorf("%s doesn't hold the envelope its name says", path)
	}
	it := &item{rid: rid, size: size}
	copy(it.from[:], meta[len(envMagic):])
	it.received = time.Unix(0, int64(binary.BigEndian.Uint64(meta[len(envMagic)+16:])))
	it.seq = binary.BigEndian.Uint64(meta[len(envMagic)+24:])
	it.drop = s.dropTime(h, it.received)
	return it, nil
}

func (s *Store) dropTime(h Header, received time.Time) time.Time {
	drop := received.Add(s.limits.Retention)
	if exp := h.ExpiresAt(); exp.Before(drop) {
		drop = exp
	}
	return drop
}

// removeItem takes an envelope out of the index. Its place in q.order is cleared
// lazily, so this is O(1) and Pending stays O(what it returns).
func (s *Store) removeItem(q *queue, it *item) {
	delete(q.items, it.rid)
	it.gone = true
	q.envs -= int64(it.size)
	s.total -= int64(it.size)
	q.dead++
	if q.dead > 32 && q.dead > len(q.order)/2 {
		live := q.order[:0]
		for _, o := range q.order {
			if !o.gone {
				live = append(live, o)
			}
		}
		clear(q.order[len(live):])
		q.order = live
		q.dead = 0
	}
}

func (s *Store) recipientDir(to ID) string { return filepath.Join(s.dir, to.String()) }
func (s *Store) envPath(to, rid ID) string {
	return filepath.Join(s.recipientDir(to), rid.String()+envSuffix)
}
func (s *Store) ackPath(to ID) string { return filepath.Join(s.recipientDir(to), ackLogName) }

// Put queues env from a sender. It reports dup when the envelope is one the
// relay already has or has already delivered, which is not an error: the sender
// is retrying. The caller has parsed h from env.
func (s *Store) Put(from ID, h Header, env []byte, now time.Time) (dup bool, err error) {
	drop := s.dropTime(h, now)
	if !drop.After(now) {
		return false, errExpired
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queues[h.To]
	if q != nil {
		if t, ok := q.tombs[h.RelayID]; ok {
			if t.from != from {
				return false, errConflict
			}
			return true, nil
		}
		if it := q.items[h.RelayID]; it != nil {
			if it.from != from {
				return false, errConflict
			}
			return true, nil
		}
	}
	size := int64(len(env))
	var charged int64
	entries := 0
	if q != nil {
		charged, entries = q.charged(), len(q.items)+len(q.tombs)
	}
	// An envelope can become a delivery record, which costs less than any
	// envelope, so an ack never takes a queue over what Put allowed.
	if charged+size > s.limits.MaxQueueBytes || entries+1 > s.limits.MaxQueueEntries {
		return false, errQueueFull
	}
	if s.total+size > s.limits.MaxStoreBytes {
		return false, errStoreFull
	}
	if err := privateDir(s.recipientDir(h.To)); err != nil {
		return false, err
	}
	rec := make([]byte, 0, envMetaLen+len(env))
	rec = append(rec, envMagic...)
	rec = append(rec, from[:]...)
	rec = binary.BigEndian.AppendUint64(rec, uint64(now.UnixNano()))
	rec = binary.BigEndian.AppendUint64(rec, s.seq+1)
	rec = append(rec, env...)
	if err := writeFile(s.recipientDir(h.To), s.envPath(h.To, h.RelayID), rec); err != nil {
		return false, err
	}
	s.seq++
	q = s.queueFor(h.To)
	it := &item{rid: h.RelayID, from: from, size: len(env), received: now, drop: drop, seq: s.seq}
	q.items[it.rid] = it
	q.order = append(q.order, it)
	q.envs += size
	s.total += size
	return false, nil
}

// Pending returns up to limit relay ids waiting for to, oldest first, leaving out
// those skip says to. It walks the queue in order and stops at limit, so it costs
// what it returns plus what it skips, not the length of the queue.
func (s *Store) Pending(to ID, skip func(ID) bool, limit int) []ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queues[to]
	if q == nil || limit <= 0 {
		return nil
	}
	var out []ID
	for _, it := range q.order {
		if it.gone || skip(it.rid) {
			continue
		}
		out = append(out, it.rid)
		if len(out) == limit {
			break
		}
	}
	return out
}

// Get reads a waiting envelope. It reports false if the envelope isn't waiting,
// as when it has been acked or dropped since Pending listed it.
func (s *Store) Get(to, rid ID) ([]byte, bool, error) {
	s.mu.Lock()
	q := s.queues[to]
	ok := q != nil && q.items[rid] != nil
	s.mu.Unlock()
	if !ok {
		return nil, false, nil
	}
	data, err := os.ReadFile(s.envPath(to, rid))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(data) < envMetaLen {
		return nil, false, fmt.Errorf("%s is truncated", s.envPath(to, rid))
	}
	return data[envMetaLen:], true, nil
}

// Ack marks an envelope for to delivered and removes it. Only the recipient's own
// queue is looked in, so a device can't ack anyone else's envelopes. It reports
// false for one that isn't waiting.
func (s *Store) Ack(to, rid ID) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queues[to]
	if q == nil || q.items[rid] == nil {
		return false, nil
	}
	it := q.items[rid]
	rec := make([]byte, 0, ackRecLen)
	rec = append(rec, rid[:]...)
	rec = append(rec, it.from[:]...)
	rec = binary.BigEndian.AppendUint64(rec, uint64(it.drop.UnixNano()))
	if err := appendAck(s.ackPath(to), rec); err != nil {
		return false, err
	}
	q.logRecs++
	q.tombs[rid] = tombstone{from: it.from, drop: it.drop}
	s.total += TombstoneCost
	if err := os.Remove(s.envPath(to, rid)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	s.removeItem(q, it)
	return true, nil
}

// appendAck appends one record to a delivery log, starting the log if there is
// none, and syncs it.
func appendAck(path string, rec []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && info.Size() == 0 {
		_, err = f.Write([]byte(ackMagic))
	}
	if err == nil {
		_, err = f.Write(rec)
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Dropped is an envelope Sweep threw away.
type Dropped struct {
	To, RelayID ID
	Size        int
}

// Sweep drops envelopes past their expiry or the retention, and delivery records
// that are no longer needed. It returns the envelopes it dropped.
func (s *Store) Sweep(now time.Time) ([]Dropped, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var dropped []Dropped
	var errs []error
	for to, q := range s.queues {
		for rid, it := range q.items {
			if it.drop.After(now) {
				continue
			}
			if err := os.Remove(s.envPath(to, rid)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
				continue
			}
			dropped = append(dropped, Dropped{To: to, RelayID: rid, Size: it.size})
			s.removeItem(q, it)
		}
		expired := 0
		for rid, t := range q.tombs {
			if !t.drop.After(now) {
				delete(q.tombs, rid)
				expired++
			}
		}
		s.total -= int64(expired) * TombstoneCost
		if expired > 0 || q.logRecs > len(q.tombs) {
			if err := s.rewriteAcks(to, q); err != nil {
				errs = append(errs, err)
			}
		}
		if q.empty() {
			delete(s.queues, to)
		}
	}
	// Recipients with nothing left keep no directory.
	if entries, err := os.ReadDir(s.dir); err == nil {
		for _, e := range entries {
			os.Remove(filepath.Join(s.dir, e.Name())) // fails on any that aren't empty
		}
	}
	return dropped, errors.Join(errs...)
}

// rewriteAcks replaces a recipient's delivery log with its live records, whole.
func (s *Store) rewriteAcks(to ID, q *queue) error {
	path := s.ackPath(to)
	if len(q.tombs) == 0 {
		q.logRecs = 0
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	buf := make([]byte, 0, len(ackMagic)+len(q.tombs)*ackRecLen)
	buf = append(buf, ackMagic...)
	for rid, t := range q.tombs {
		buf = append(buf, rid[:]...)
		buf = append(buf, t.from[:]...)
		buf = binary.BigEndian.AppendUint64(buf, uint64(t.drop.UnixNano()))
	}
	if err := writeFile(s.recipientDir(to), path, buf); err != nil {
		return err
	}
	q.logRecs = len(q.tombs)
	return nil
}

// WaitingBytes is the size of the envelopes waiting for to.
func (s *Store) WaitingBytes(to ID) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q := s.queues[to]; q != nil {
		return q.envs
	}
	return 0
}

// QueueBytes is what counts against to's max_queue_bytes: its waiting envelopes,
// and TombstoneCost for each delivery record.
func (s *Store) QueueBytes(to ID) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q := s.queues[to]; q != nil {
		return q.charged()
	}
	return 0
}

// Tombstones is how many delivery records to has.
func (s *Store) Tombstones(to ID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q := s.queues[to]; q != nil {
		return len(q.tombs)
	}
	return 0
}

// TotalBytes is what counts against max_store_bytes.
func (s *Store) TotalBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total
}

// writeFile writes data whole to path, through a temporary file in dir.
func writeFile(dir, path string, data []byte) error {
	f, err := os.CreateTemp(dir, tmpPrefix+"*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
