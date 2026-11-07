package peerproto

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// WindowSize is how far behind the highest sequence number seen a message may arrive
// and still be taken, IPsec-style.
const WindowSize = 1024

// window is a sliding replay window: the highest seq taken and a bit for each of the
// WindowSize seqs ending at it. Bit s%WindowSize stands for seq s.
type window struct {
	high uint64 // 0: nothing taken yet
	bits [WindowSize / 64]uint64
	ids  [WindowSize]MsgID // the message each set bit's seq carried
}

type windowVerdict int

const (
	fresh windowVerdict = iota
	seen
	below
)

func (w *window) check(seq uint64) windowVerdict {
	switch {
	case seq > w.high:
		return fresh
	case w.high-seq >= WindowSize:
		return below
	case w.bits[seq%WindowSize/64]&(1<<(seq%64)) != 0:
		return seen
	}
	return fresh
}

// mark sets seq, sliding the window up to it if it is the highest. Marks commute, so
// replaying a journal in any order rebuilds the same window.
func (w *window) mark(seq uint64, id MsgID) {
	if seq > w.high {
		if seq-w.high >= WindowSize {
			w.bits = [WindowSize / 64]uint64{}
		} else {
			for s := w.high + 1; s <= seq; s++ {
				w.bits[s%WindowSize/64] &^= 1 << (s % 64)
			}
		}
		w.high = seq
	} else if w.high-seq >= WindowSize {
		return
	}
	w.bits[seq%WindowSize/64] |= 1 << (seq % 64)
	w.ids[seq%WindowSize] = id
}

// Arrival is what the replay state is told of an authentic envelope.
type Arrival struct {
	Epoch  Epoch
	Seq    uint64
	MsgID  MsgID
	SentAt time.Time
}

// ReplayState decides whether an authentic envelope is new, and remembers it. Accept
// returns nil only once the arrival is recorded durably; otherwise ErrReplay,
// ErrDuplicate, ErrClonedIdentity or the failure to record.
type ReplayState interface {
	Accept(p Pair, a Arrival, now time.Time) error
	// Quarantined reports whether the identity key with IdentityHash fp was caught
	// cloned.
	Quarantined(fp [32]byte) (bool, error)
}

// dedupFor is how long a message id is remembered: while an envelope carrying it
// could still pass the send-time check.
const dedupFor = retention + 2*skew

// maxEpochs bounds the epochs remembered per pair; each is a run of the sender's
// process, so a week holds a handful.
const maxEpochs = 4096

type span struct {
	min, max uint64
	last     time.Time // latest send time seen
}

// pairState is what a pair's journal rebuilds to.
type pairState struct {
	win    window
	dedup  map[MsgID]time.Time // forget after
	epochs map[Epoch]*span
	n      int // arrivals since the last sweep
}

func newPairState() *pairState {
	return &pairState{dedup: map[MsgID]time.Time{}, epochs: map[Epoch]*span{}}
}

// verdict decides on a, changing nothing. A duplicate is still recorded, so its seq
// can't be taken again.
func (s *pairState) verdict(a Arrival, now time.Time) (record bool, err error) {
	lo, hi := a.Seq, a.Seq
	if sp, ok := s.epochs[a.Epoch]; ok {
		lo, hi = min(lo, sp.min), max(hi, sp.max)
	}
	for e, sp := range s.epochs {
		if e != a.Epoch && lo <= sp.max && sp.min <= hi {
			return false, fmt.Errorf("%w: seq %d from one run overlaps seqs %d to %d from another", ErrClonedIdentity, a.Seq, sp.min, sp.max)
		}
	}
	switch s.win.check(a.Seq) {
	case seen:
		if s.win.ids[a.Seq%WindowSize] != a.MsgID {
			return false, fmt.Errorf("%w: seq %d carried two messages", ErrClonedIdentity, a.Seq)
		}
		return false, fmt.Errorf("%w: seq %d", ErrReplay, a.Seq)
	case below:
		return false, fmt.Errorf("%w: seq %d is below the window ending at %d", ErrReplay, a.Seq, s.win.high)
	}
	if until, ok := s.dedup[a.MsgID]; ok && now.Before(until) {
		return true, fmt.Errorf("%w: %s", ErrDuplicate, a.MsgID)
	}
	return true, nil
}

func (s *pairState) apply(a Arrival, now time.Time) {
	s.win.mark(a.Seq, a.MsgID)
	until := a.SentAt.Add(dedupFor)
	if until.After(s.dedup[a.MsgID]) {
		s.dedup[a.MsgID] = until
	}
	sp, ok := s.epochs[a.Epoch]
	if !ok {
		sp = &span{min: a.Seq, max: a.Seq, last: a.SentAt}
		s.epochs[a.Epoch] = sp
	}
	sp.min, sp.max = min(sp.min, a.Seq), max(sp.max, a.Seq)
	if a.SentAt.After(sp.last) {
		sp.last = a.SentAt
	}
	if s.n++; s.n >= WindowSize {
		s.sweep(now)
	}
}

// sweep forgets message ids and epochs past keeping.
func (s *pairState) sweep(now time.Time) {
	s.n = 0
	for id, until := range s.dedup {
		if !now.Before(until) {
			delete(s.dedup, id)
		}
	}
	for e, sp := range s.epochs {
		if now.After(sp.last.Add(dedupFor)) {
			delete(s.epochs, e)
		}
	}
	if len(s.epochs) > maxEpochs {
		type kv struct {
			e  Epoch
			at time.Time
		}
		var all []kv
		for e, sp := range s.epochs {
			all = append(all, kv{e, sp.last})
		}
		slices.SortFunc(all, func(a, b kv) int { return a.at.Compare(b.at) })
		for _, x := range all[:len(all)-maxEpochs] {
			delete(s.epochs, x.e)
		}
	}
}

// MemoryReplay is a ReplayState that lasts as long as the process. Tests use it; a
// daemon uses FileReplay.
type MemoryReplay struct {
	mu     sync.Mutex
	pairs  map[Pair]*pairState
	cloned map[[32]byte]bool
}

// NewMemoryReplay is an empty MemoryReplay.
func NewMemoryReplay() *MemoryReplay {
	return &MemoryReplay{pairs: map[Pair]*pairState{}, cloned: map[[32]byte]bool{}}
}

// Accept implements ReplayState.
func (m *MemoryReplay) Accept(p Pair, a Arrival, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cloned[p.From] {
		return ErrClonedIdentity
	}
	s := m.pairs[p]
	if s == nil {
		s = newPairState()
		m.pairs[p] = s
	}
	record, err := s.verdict(a, now)
	if errors.Is(err, ErrClonedIdentity) {
		m.cloned[p.From] = true
	}
	if record {
		s.apply(a, now)
	}
	return err
}

// Quarantined implements ReplayState.
func (m *MemoryReplay) Quarantined(fp [32]byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cloned[fp], nil
}

// FileReplay is a ReplayState kept in the identity directory: per pair, a journal of
// fixed-size records, appended and synced before Accept returns, and rewritten
// smaller now and then. One process uses it at a time; the daemon's lease sees to
// that.
type FileReplay struct {
	mu     sync.Mutex
	dir    identity.PrivateDir
	pairs  map[Pair]*journal
	cloned map[[32]byte]bool // what quarantined has found out, either way
}

type journal struct {
	state   *pairState
	records []Arrival
	f       *os.File
}

const (
	peersDirName = "peers"
	recordLen    = 16 + 8 + 16 + 8 + 4
	maxJournal   = 64 << 20
)

// compactAt is how many records a journal holds before it is rewritten with only what
// is still needed. A test lowers it.
var compactAt = 4 * WindowSize

// OpenFileReplay opens the replay state under home.
func OpenFileReplay(home string) (*FileReplay, error) {
	d, err := identity.OpenPrivateDir(home, peersDirName)
	if err != nil {
		return nil, err
	}
	return &FileReplay{dir: d, pairs: map[Pair]*journal{}, cloned: map[[32]byte]bool{}}, nil
}

// syncJournal makes an appended record last. Tests that push thousands of envelopes
// through stand in a no-op for it; the rest keep it.
var syncJournal = (*os.File).Sync

func journalName(p Pair) string {
	return "replay-" + hex.EncodeToString(p.From[:]) + "-" + hex.EncodeToString(p.To[:])
}

func clonedName(fp [32]byte) string { return "cloned-" + hex.EncodeToString(fp[:]) }

func encodeRecord(a Arrival) []byte {
	b := make([]byte, 0, recordLen)
	b = append(b, a.Epoch[:]...)
	b = binary.BigEndian.AppendUint64(b, a.Seq)
	b = append(b, a.MsgID[:]...)
	b = binary.BigEndian.AppendUint64(b, uint64(a.SentAt.UnixMilli()))
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
}

func decodeRecord(b []byte) (Arrival, bool) {
	if crc32.ChecksumIEEE(b[:recordLen-4]) != binary.BigEndian.Uint32(b[recordLen-4:]) {
		return Arrival{}, false
	}
	var a Arrival
	copy(a.Epoch[:], b[:16])
	a.Seq = binary.BigEndian.Uint64(b[16:24])
	copy(a.MsgID[:], b[24:40])
	a.SentAt = time.UnixMilli(int64(binary.BigEndian.Uint64(b[40:48]))).UTC()
	return a, true
}

func (fr *FileReplay) load(p Pair, now time.Time) (*journal, error) {
	if j := fr.pairs[p]; j != nil {
		return j, nil
	}
	name := journalName(p)
	data, err := fr.dir.ReadFile(name, maxJournal)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	j := &journal{state: newPairState()}
	whole := len(data) / recordLen * recordLen
	for off := 0; off < whole; off += recordLen {
		a, ok := decodeRecord(data[off : off+recordLen])
		if !ok {
			// Only the last record can be torn by a crash, and it was never
			// acknowledged; one before it that doesn't check is damage, and taking
			// what's left could let a replay through.
			if off+recordLen < whole {
				return nil, fmt.Errorf("%s/%s: record %d is damaged; move the file aside to start this peer's window afresh", fr.dir.Path(), name, off/recordLen)
			}
			whole = off
			break
		}
		j.records = append(j.records, a)
		j.state.apply(a, now)
	}
	if whole != len(data) {
		// Drop the torn tail, so new records start on a boundary.
		if err := fr.dir.WriteFile(name, data[:whole]); err != nil {
			return nil, err
		}
	}
	if j.f, err = fr.dir.OpenAppend(name); err != nil {
		return nil, err
	}
	fr.pairs[p] = j
	return j, nil
}

// Accept implements ReplayState.
func (fr *FileReplay) Accept(p Pair, a Arrival, now time.Time) error {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if cloned, err := fr.quarantined(p.From); err != nil {
		return err
	} else if cloned {
		return ErrClonedIdentity
	}
	j, err := fr.load(p, now)
	if err != nil {
		return err
	}
	record, verdict := j.state.verdict(a, now)
	if errors.Is(verdict, ErrClonedIdentity) {
		if err := fr.dir.WriteFile(clonedName(p.From), []byte(now.UTC().Format(time.RFC3339)+"\n")); err != nil {
			return errors.Join(verdict, err)
		}
		fr.cloned[p.From] = true
	}
	if !record {
		return verdict
	}
	if _, err := j.f.Write(encodeRecord(a)); err != nil {
		return fmt.Errorf("record an envelope: %w", err)
	}
	if err := syncJournal(j.f); err != nil {
		return fmt.Errorf("record an envelope: %w", err)
	}
	j.state.apply(a, now)
	j.records = append(j.records, a)
	if len(j.records) >= compactAt {
		if err := fr.compact(p, j, now); err != nil {
			return err
		}
	}
	return verdict
}

// compact rewrites a journal with only the records the state still needs: message
// ids not yet forgotten, seqs in the window, and each epoch's lowest and highest.
func (fr *FileReplay) compact(p Pair, j *journal, now time.Time) error {
	j.state.sweep(now)
	type ends struct{ lo, hi int }
	byEpoch := map[Epoch]*ends{}
	for i, a := range j.records {
		e := byEpoch[a.Epoch]
		if e == nil {
			byEpoch[a.Epoch] = &ends{i, i}
			continue
		}
		if a.Seq < j.records[e.lo].Seq {
			e.lo = i
		}
		if a.Seq > j.records[e.hi].Seq {
			e.hi = i
		}
	}
	var keep []Arrival
	for i, a := range j.records {
		_, live := j.state.dedup[a.MsgID]
		inWindow := j.state.win.high-a.Seq < WindowSize
		e, epochLive := byEpoch[a.Epoch], j.state.epochs[a.Epoch] != nil
		if live || inWindow || epochLive && (i == e.lo || i == e.hi) {
			keep = append(keep, a)
		}
	}
	if 2*len(keep) > len(j.records) {
		// Too little to drop yet: a week of queued traffic is all still needed.
		// Try again once the journal has grown.
		return nil
	}
	var data []byte
	for _, a := range keep {
		data = append(data, encodeRecord(a)...)
	}
	name := journalName(p)
	j.f.Close()
	if err := fr.dir.WriteFile(name, data); err != nil {
		delete(fr.pairs, p)
		return err
	}
	f, err := fr.dir.OpenAppend(name)
	if err != nil {
		delete(fr.pairs, p)
		return err
	}
	j.f, j.records = f, keep
	return nil
}

// Quarantined implements ReplayState.
func (fr *FileReplay) Quarantined(fp [32]byte) (bool, error) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	return fr.quarantined(fp)
}

func (fr *FileReplay) quarantined(fp [32]byte) (bool, error) {
	if cloned, ok := fr.cloned[fp]; ok {
		return cloned, nil
	}
	_, err := fr.dir.ReadFile(clonedName(fp), 64)
	if errors.Is(err, fs.ErrNotExist) {
		fr.cloned[fp] = false
		return false, nil
	}
	if err != nil {
		return false, err
	}
	fr.cloned[fp] = true
	return true, nil
}

// Close closes the journals.
func (fr *FileReplay) Close() error {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	var errs []error
	for p, j := range fr.pairs {
		errs = append(errs, j.f.Close())
		delete(fr.pairs, p)
	}
	return errors.Join(errs...)
}
