package relay

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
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
// the directory:
//
//	<data>/queue/<recipient hex>/<relay id hex>.env   an envelope waiting
//	<data>/queue/<recipient hex>/<relay id hex>.ack   a tombstone for one delivered
//
// A .env file is envMagic, the sender's device id, when it arrived (unix nanos),
// its place in the relay's arrival order and the envelope as it came. A .ack file is ackMagic, the sender's id and when the
// tombstone can go: it stays until the envelope would have expired, so that a
// sender's retry after delivery is recognised and not delivered twice. Files are
// written whole beside their final name and renamed into place. Directories are
// 0700 and files 0600.
const (
	queueDir   = "queue"
	envSuffix  = ".env"
	ackSuffix  = ".ack"
	tmpPrefix  = ".tmp-"
	envMagic   = "OMNIRQ1\n"
	ackMagic   = "OMNIRA1\n"
	envMetaLen = len(envMagic) + 16 + 8 + 8
	ackLen     = len(ackMagic) + 16 + 8
)

var (
	errExpired   = errors.New("expired")
	errQueueFull = errors.New("recipient's queue is full")
	errStoreFull = errors.New("relay's store is full")
	errConflict  = errors.New("relay id already used by another sender")
)

type queueKey struct{ to, rid ID }

type item struct {
	rid      ID
	from     ID
	size     int
	received time.Time
	drop     time.Time
	seq      uint64
}

type tombstone struct {
	from ID
	drop time.Time
}

type queue struct {
	items map[ID]*item
	bytes int64
}

// Store is the relay's offline queue on disk. It holds ciphertext only, and keeps
// none of it in memory: the index is ids, sizes and times.
type Store struct {
	dir                string
	retention          time.Duration
	maxQueue, maxTotal int64

	mu     sync.Mutex
	queues map[ID]*queue
	tombs  map[queueKey]tombstone
	total  int64
	seq    uint64
}

// OpenStore opens, or makes, the queue under dataDir.
func OpenStore(dataDir string, retention time.Duration, maxQueue, maxTotal int64) (*Store, error) {
	if err := privateDir(dataDir); err != nil {
		return nil, err
	}
	dir := filepath.Join(dataDir, queueDir)
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	s := &Store{
		dir: dir, retention: retention, maxQueue: maxQueue, maxTotal: maxTotal,
		queues: map[ID]*queue{}, tombs: map[queueKey]tombstone{},
	}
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

type loaded struct {
	to ID
	it *item
}

func (s *Store) load() error {
	recipients, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	var all []loaded
	for _, r := range recipients {
		to, err := ParseID(r.Name())
		if err != nil || !r.IsDir() {
			continue
		}
		rdir := filepath.Join(s.dir, r.Name())
		if err := privateDir(rdir); err != nil {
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
			base, suffix, ok := strings.Cut(name, ".")
			rid, err := ParseID(base)
			if !ok || err != nil {
				continue
			}
			switch "." + suffix {
			case envSuffix:
				it, err := s.readMeta(path, rid)
				if err != nil {
					return err
				}
				all = append(all, loaded{to, it})
			case ackSuffix:
				t, err := readTomb(path)
				if err != nil {
					return err
				}
				s.tombs[queueKey{to, rid}] = t
			}
		}
	}
	// Envelopes go out in the order they came.
	slices.SortFunc(all, func(a, b loaded) int {
		if c := cmp.Compare(a.it.seq, b.it.seq); c != 0 {
			return c
		}
		return bytes.Compare(a.it.rid[:], b.it.rid[:])
	})
	for _, l := range all {
		s.seq = max(s.seq, l.it.seq)
		if _, acked := s.tombs[queueKey{l.to, l.it.rid}]; acked {
			// Acked, and the envelope's removal didn't happen before a crash.
			os.Remove(s.envPath(l.to, l.it.rid))
			continue
		}
		s.add(l.to, l.it)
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

func readTomb(path string) (tombstone, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return tombstone{}, err
	}
	if len(data) != ackLen || string(data[:len(ackMagic)]) != ackMagic {
		return tombstone{}, fmt.Errorf("%s isn't a delivery record", path)
	}
	var t tombstone
	copy(t.from[:], data[len(ackMagic):])
	t.drop = time.Unix(0, int64(binary.BigEndian.Uint64(data[len(ackMagic)+16:])))
	return t, nil
}

func (s *Store) dropTime(h Header, received time.Time) time.Time {
	drop := received.Add(s.retention)
	if exp := h.ExpiresAt(); exp.Before(drop) {
		drop = exp
	}
	return drop
}

func (s *Store) add(to ID, it *item) {
	q := s.queues[to]
	if q == nil {
		q = &queue{items: map[ID]*item{}}
		s.queues[to] = q
	}
	q.items[it.rid] = it
	q.bytes += int64(it.size)
	s.total += int64(it.size)
}

func (s *Store) remove(to ID, rid ID) {
	q := s.queues[to]
	if q == nil {
		return
	}
	if it := q.items[rid]; it != nil {
		delete(q.items, rid)
		q.bytes -= int64(it.size)
		s.total -= int64(it.size)
	}
	if len(q.items) == 0 {
		delete(s.queues, to)
	}
}

func (s *Store) recipientDir(to ID) string { return filepath.Join(s.dir, to.String()) }
func (s *Store) envPath(to, rid ID) string {
	return filepath.Join(s.recipientDir(to), rid.String()+envSuffix)
}
func (s *Store) ackPath(to, rid ID) string {
	return filepath.Join(s.recipientDir(to), rid.String()+ackSuffix)
}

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
	key := queueKey{h.To, h.RelayID}
	if t, ok := s.tombs[key]; ok {
		if t.from != from {
			return false, errConflict
		}
		return true, nil
	}
	if q := s.queues[h.To]; q != nil {
		if it := q.items[h.RelayID]; it != nil {
			if it.from != from {
				return false, errConflict
			}
			return true, nil
		}
		if q.bytes+int64(len(env)) > s.maxQueue {
			return false, errQueueFull
		}
	} else if int64(len(env)) > s.maxQueue {
		return false, errQueueFull
	}
	if s.total+int64(len(env)) > s.maxTotal {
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
	s.add(h.To, &item{rid: h.RelayID, from: from, size: len(env), received: now, drop: drop, seq: s.seq})
	return false, nil
}

// Pending returns up to limit relay ids waiting for to, oldest first, leaving out
// those skip says to.
func (s *Store) Pending(to ID, skip func(ID) bool, limit int) []ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queues[to]
	if q == nil || limit <= 0 {
		return nil
	}
	items := make([]*item, 0, len(q.items))
	for _, it := range q.items {
		if !skip(it.rid) {
			items = append(items, it)
		}
	}
	slices.SortFunc(items, func(a, b *item) int { return cmp.Compare(a.seq, b.seq) })
	if len(items) > limit {
		items = items[:limit]
	}
	out := make([]ID, len(items))
	for i, it := range items {
		out[i] = it.rid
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
	rec := make([]byte, 0, ackLen)
	rec = append(rec, ackMagic...)
	rec = append(rec, it.from[:]...)
	rec = binary.BigEndian.AppendUint64(rec, uint64(it.drop.UnixNano()))
	if err := writeFile(s.recipientDir(to), s.ackPath(to, rid), rec); err != nil {
		return false, err
	}
	s.tombs[queueKey{to, rid}] = tombstone{from: it.from, drop: it.drop}
	if err := os.Remove(s.envPath(to, rid)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	s.remove(to, rid)
	return true, nil
}

// Dropped is an envelope Sweep threw away.
type Dropped struct {
	To, RelayID ID
	Size        int
}

// Sweep drops envelopes past their expiry or the retention, and tombstones that
// are no longer needed. It returns the envelopes it dropped.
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
			s.remove(to, rid)
		}
	}
	for key, t := range s.tombs {
		if t.drop.After(now) {
			continue
		}
		if err := os.Remove(s.ackPath(key.to, key.rid)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		delete(s.tombs, key)
	}
	// Recipients with nothing left keep no directory.
	if entries, err := os.ReadDir(s.dir); err == nil {
		for _, e := range entries {
			os.Remove(filepath.Join(s.dir, e.Name())) // fails on any that aren't empty
		}
	}
	return dropped, errors.Join(errs...)
}

// QueueBytes is what waits for to.
func (s *Store) QueueBytes(to ID) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q := s.queues[to]; q != nil {
		return q.bytes
	}
	return 0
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
