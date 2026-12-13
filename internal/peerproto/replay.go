package peerproto

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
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
	// Check is what Accept would return for a now, and records nothing.
	Check(p Pair, a Arrival, now time.Time) error
	// Quarantined reports whether the identity key with IdentityHash fp was caught
	// cloned.
	Quarantined(fp [32]byte) (bool, error)
}

// dedupFor is how long a message id is remembered: while an envelope carrying it
// could still pass the send-time check.
const dedupFor = retention + 2*skew

// DedupSpan bounds how many seqs back a message id is remembered, so a busy pair's
// state stays a few megabytes whatever its rate. The seq window, not this table, is
// what refuses a replayed envelope; the table catches a retry, a message sealed again
// under a new seq. So a sender must retry a message within DedupSpan messages to the
// same peer of the first attempt, or it may be delivered twice. That is a day at one
// message a second.
const DedupSpan = 1 << 16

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
	dedup  map[MsgID]dedupEntry
	epochs map[Epoch]*span
	n      int // arrivals since the last sweep
}

// dedupEntry is a message id remembered: until when, and the latest seq it came with.
type dedupEntry struct {
	until time.Time
	seq   uint64
}

func newPairState() *pairState {
	return &pairState{dedup: map[MsgID]dedupEntry{}, epochs: map[Epoch]*span{}}
}

// remembered reports whether e is still within keeping, by time and by seq.
func (s *pairState) remembered(e dedupEntry, now time.Time) bool {
	return now.Before(e.until) && s.win.high-e.seq < DedupSpan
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
	if e, ok := s.dedup[a.MsgID]; ok && s.remembered(e, now) {
		return true, fmt.Errorf("%w: %s", ErrDuplicate, a.MsgID)
	}
	return true, nil
}

func (s *pairState) apply(a Arrival, now time.Time) {
	s.win.mark(a.Seq, a.MsgID)
	e := s.dedup[a.MsgID]
	e.until = later(e.until, a.SentAt.Add(dedupFor))
	e.seq = max(e.seq, a.Seq)
	s.dedup[a.MsgID] = e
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
	for id, e := range s.dedup {
		if !s.remembered(e, now) {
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

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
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

// Check implements ReplayState.
func (m *MemoryReplay) Check(p Pair, a Arrival, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cloned[p.From] {
		return ErrClonedIdentity
	}
	s := m.pairs[p]
	if s == nil {
		return nil
	}
	_, err := s.verdict(a, now)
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
	mu    sync.Mutex
	dir   identity.PrivateDir
	pairs map[Pair]*journal
	quar  map[[32]byte]quarantine // what quarantined has found out, either way
}

// journal is one pair's file and what it rebuilds to. records mirrors the file
// exactly, so len(records)*recordLen is always its length.
type journal struct {
	state   *pairState
	records []Arrival
	f       *os.File
	// nextCompact is the record count at which compaction is next tried.
	nextCompact int
}

const (
	peersDirName = "peers"
	recordLen    = 16 + 8 + 16 + 8 + 4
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
	return &FileReplay{dir: d, pairs: map[Pair]*journal{}, quar: map[[32]byte]quarantine{}}, nil
}

// syncJournal makes an appended record last, and writeJournal appends it. Tests that
// push thousands of envelopes through stand in a no-op for the sync; one stands in a
// failing write.
var (
	syncJournal  = (*os.File).Sync
	writeJournal = (*os.File).Write
)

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
	j := &journal{state: newPairState(), nextCompact: compactAt}
	whole, err := fr.read(name, j, now)
	if err != nil {
		return nil, err
	}
	if j.f, err = fr.dir.OpenAppend(name); err != nil {
		return nil, err
	}
	if info, err := j.f.Stat(); err != nil || info.Size() != whole {
		// Drop the torn tail, so new records start on a boundary.
		if err == nil {
			err = j.f.Truncate(whole)
		}
		if err == nil {
			err = j.f.Sync()
		}
		if err != nil {
			j.f.Close()
			return nil, fmt.Errorf("%s/%s: drop a torn record: %w", fr.dir.Path(), name, err)
		}
	}
	// A journal still over its compaction point is compacted on the next arrival.
	fr.pairs[p] = j
	return j, nil
}

// read streams a journal into j, however long it has grown, and returns the length of
// its whole records.
func (fr *FileReplay) read(name string, j *journal, now time.Time) (int64, error) {
	f, err := fr.dir.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	buf := make([]byte, recordLen)
	var whole int64
	for {
		n, err := io.ReadFull(r, buf)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return whole, nil // a short tail is a torn write; load drops it
		}
		if err != nil {
			return 0, fmt.Errorf("read %s/%s: %w", fr.dir.Path(), name, err)
		}
		a, ok := decodeRecord(buf[:n])
		if !ok {
			// Only the last record can be torn by a crash, and it was never
			// acknowledged; one before it that doesn't check is damage, and taking
			// what's left could let a replay through.
			if _, err := r.Peek(1); err != io.EOF {
				return 0, fmt.Errorf("%s/%s: record %d is damaged; move the file aside to start this peer's window afresh", fr.dir.Path(), name, whole/recordLen)
			}
			return whole, nil
		}
		j.records = append(j.records, a)
		j.state.apply(a, now)
		whole += recordLen
	}
}

// Accept implements ReplayState.
func (fr *FileReplay) Accept(p Pair, a Arrival, now time.Time) error {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if err := fr.quarantineRefuses(p, a); err != nil {
		return err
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
		fr.quar[p.From] = quarantine{cloned: true}
	}
	if !record {
		return verdict
	}
	if err := fr.append(p, j, a); err != nil {
		return err
	}
	j.state.apply(a, now)
	j.records = append(j.records, a)
	if len(j.records) >= j.nextCompact {
		// The arrival is recorded already. A compaction that fails leaves the old
		// file whole, with that record in it, and drops the journal from memory to be
		// read again, so it costs nothing but another try.
		_ = fr.compact(p, j, now)
	}
	return verdict
}

// Check implements ReplayState.
func (fr *FileReplay) Check(p Pair, a Arrival, now time.Time) error {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if err := fr.quarantineRefuses(p, a); err != nil {
		return err
	}
	j, err := fr.load(p, now)
	if err != nil {
		return err
	}
	_, verdict := j.state.verdict(a, now)
	return verdict
}

// quarantineRefuses is what a clone, or a pairing since, refuses a with. mu is held.
func (fr *FileReplay) quarantineRefuses(p Pair, a Arrival) error {
	q, err := fr.quarantined(p.From)
	switch {
	case err != nil:
		return err
	case q.cloned:
		return ErrClonedIdentity
	case !q.since.IsZero() && a.SentAt.Before(q.since.Add(-skew)):
		// The stream started afresh when the key was paired again, and this is from
		// the one before: refused, as the journal it was in would have refused it.
		return fmt.Errorf("%w: sent before the device was paired again", ErrReplay)
	}
	return nil
}

// append writes a's record and syncs it. If either fails, as a full disk makes them,
// the file is cut back to its last whole record, so what follows still lines up, and
// the journal is dropped from memory to be read again on the next arrival.
func (fr *FileReplay) append(p Pair, j *journal, a Arrival) error {
	_, err := writeJournal(j.f, encodeRecord(a))
	if err == nil {
		err = syncJournal(j.f)
	}
	if err == nil {
		return nil
	}
	cut := j.f.Truncate(int64(len(j.records)) * recordLen)
	if cut == nil {
		cut = j.f.Sync()
	}
	j.f.Close()
	delete(fr.pairs, p)
	if cut != nil {
		// load drops a torn tail too, when it next reads the file.
		return fmt.Errorf("record an envelope: %w (and cut the torn record: %v)", err, cut)
	}
	return fmt.Errorf("record an envelope: %w", err)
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
		d, ok := j.state.dedup[a.MsgID]
		live := ok && j.state.remembered(d, now)
		inWindow := j.state.win.high-a.Seq < WindowSize
		e, epochLive := byEpoch[a.Epoch], j.state.epochs[a.Epoch] != nil
		if live || inWindow || epochLive && (i == e.lo || i == e.hi) {
			keep = append(keep, a)
		}
	}
	// Next time, once the journal is twice what is kept now: rewriting is then never
	// more than about one record's worth of writing per arrival.
	j.nextCompact = max(compactAt, 2*len(keep))
	if 2*len(keep) > len(j.records) {
		// Too little to drop yet: it is all still needed.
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
	q, err := fr.quarantined(fp)
	return q.cloned, err
}

// A key's quarantine file, cloned-<fp>, holds one line:
//
//	<time>          caught cloned then: nothing from the key is taken
//	cleared <time>  paired again then (clearQuarantine), and its journals not yet started afresh
//	reset <time>    paired again then, and its journals started afresh: nothing sent before
//	                then, less ClockSkew, is taken
//
// Pairing runs in the CLI and only writes "cleared"; the receiver, which owns the
// journals, starts them afresh when it next reads the file, so no process but it
// ever writes a journal.
type quarantine struct {
	cloned bool
	since  time.Time // when it was paired again
	reset  bool
}

const (
	quarantineCleared = "cleared "
	quarantineReset   = "reset "
)

func parseQuarantine(data []byte) quarantine {
	line := strings.TrimSpace(string(data))
	for _, prefix := range []string{quarantineCleared, quarantineReset} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			if t, err := time.Parse(time.RFC3339Nano, rest); err == nil {
				return quarantine{since: t, reset: prefix == quarantineReset}
			}
		}
	}
	// A time, or anything else: refused, as damage to the file mustn't let a clone in.
	return quarantine{cloned: true}
}

// quarantined reads the key's quarantine, starting its journals afresh if it was
// paired again since. A quarantine is read from the file again each time, since
// pairing in another process may have lifted it; anything else is cached.
func (fr *FileReplay) quarantined(fp [32]byte) (quarantine, error) {
	if q, ok := fr.quar[fp]; ok && !q.cloned {
		return q, nil
	}
	data, err := fr.dir.ReadFile(clonedName(fp), 128)
	if errors.Is(err, fs.ErrNotExist) {
		fr.quar[fp] = quarantine{}
		return quarantine{}, nil
	}
	if err != nil {
		return quarantine{cloned: true}, err
	}
	q := parseQuarantine(data)
	if !q.cloned && !q.reset {
		if err := fr.startAfresh(fp); err != nil {
			return quarantine{cloned: true}, err
		}
		if err := fr.dir.WriteFile(clonedName(fp), []byte(quarantineReset+q.since.UTC().Format(time.RFC3339Nano)+"\n")); err != nil {
			return quarantine{cloned: true}, err
		}
		q.reset = true
	}
	fr.quar[fp] = q
	return q, nil
}

// startAfresh drops every journal of envelopes from the key fp, open or not. A crash
// part way leaves the file saying "cleared", so it is done again.
func (fr *FileReplay) startAfresh(fp [32]byte) error {
	for p, j := range fr.pairs {
		if p.From == fp {
			j.f.Close()
			delete(fr.pairs, p)
		}
	}
	names, err := fr.dir.List()
	if err != nil {
		return err
	}
	prefix := "replay-" + hex.EncodeToString(fp[:]) + "-"
	for _, name := range names {
		if strings.HasPrefix(name, prefix) {
			if err := fr.dir.Remove(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// clearQuarantine lifts the quarantine on the key whose IdentityHash is fp, if it has
// one, because this device's person paired it again at now: they have settled which
// device holds the key. The receiver starts the key's sequence stream afresh, as a
// new pairing does, and takes nothing it sent before now. dir is the peers
// directory; pairing calls this through PinnedPeers.
func clearQuarantine(dir identity.PrivateDir, fp [32]byte, now time.Time) (bool, error) {
	data, err := dir.ReadFile(clonedName(fp), 128)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !parseQuarantine(data).cloned {
		return false, nil
	}
	return true, dir.WriteFile(clonedName(fp), []byte(quarantineCleared+now.UTC().Format(time.RFC3339Nano)+"\n"))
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
