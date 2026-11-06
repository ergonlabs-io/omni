package sessionlog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Every request repeats the whole conversation, so storing each one whole grows
// with the square of the turn count. Requests hold deltas against an earlier
// request of the same thread instead, one append-only file per thread:
//
//	omni-req1 <n> <base> <keep> <end> <tail-len> <crc>\n<tail>\n
//
// Record n is the first keep bytes of record base, then tail, then the last end
// bytes of base. A record with base 0 is a snapshot, whose tail is the whole
// body. keep is the part an agent's prompt cache can reuse, so it doubles as the
// cache-miss signal. end is there because Claude Code sends system and tools
// after messages, which would otherwise repeat in every tail.
//
// The CRC covers the header fields and the tail. A reader skips a record that
// fails it, so damage costs only the records built on that one.
//
// A ref carries a CRC of the whole body it names, and a reader checks the body
// it rebuilds against it. A number can be issued again after a record is lost,
// and so can the records under it: a reissued top record can match the lost one
// byte for byte while its base differs. Either way the ref must fail rather than
// return the wrong body. Refs written before this carry the record's own CRC,
// which catches only the first case, or no CRC at all, and both still read.
const (
	requestsDir   = "requests"
	requestSuffix = ".delta"
	requestMagic  = "omni-req1"
	// maxRequestHeader is longer than any header can be: six numbers of at most
	// 20 digits, an 8-digit CRC, and the magic.
	maxRequestHeader = 256

	// requestWindow is how many recent records of a thread are tried as a base.
	// A retry or a parallel request means the best base isn't always the last.
	requestWindow = 4
	// maxOpenChains bounds the file handles and bodies held for long sessions
	// with many subagents. A thread pushed out starts again from a snapshot.
	maxOpenChains = 32
	// snapshotMinRecords is the shortest chain worth cutting. A snapshot on a
	// fixed schedule would cost the whole body each time and bring back the
	// quadratic growth, so a chain is cut only once its tails come to half the
	// body. Snapshots then total at most twice the tails, and rebuilding a record
	// reads at most about one and a half times its size.
	snapshotMinRecords = 64
	// maxChainDepth caps the records back to a snapshot, since a run of
	// identical requests adds no tail and would never cut the chain. Rebuilding
	// a record walks the chain, so its time grows with depth. A snapshot every
	// maxChainDepth records costs a run like that 1/maxChainDepth of a body per
	// request.
	maxChainDepth = 512

	maxBufferedTail = 64 << 10
	compareChunk    = 4 << 10
)

var requestCRC = crc32.MakeTable(crc32.Castagnoli)

// ErrRequestRemoved is what reading a stored request gives once a session's stored
// requests have been removed (RemoveRequests). Its message says why.
var ErrRequestRemoved = errors.New("sessionlog: this stored request was removed")

// requestsRemoved is the file beside requests/ that says its requests were removed,
// why, and where each thread's numbering got to, so that no number is issued twice.
const requestsRemoved = "requests.removed"

type removedRecord struct {
	AtMs   int64             `json:"atMs"`
	Why    string            `json:"why"`
	Floors map[string]uint64 `json:"floors"` // per chain, the highest number that could have been issued
}

// openStores is every request store in this process, by its directory, so that one
// session's stored requests can be removed under a writer that has them open.
var openStores = struct {
	sync.Mutex
	dirs map[string]map[*Requests]struct{}
}{dirs: map[string]map[*Requests]struct{}{}}

// Requests stores one session's request bodies as prefix deltas, per thread. It
// is safe for concurrent use.
type Requests struct {
	dir string

	sync func(*os.File) error
	warn func(format string, args ...any)

	mu      sync.Mutex
	chains  map[string]*requestChain
	durable map[string]*chainDurability
	clock   uint64
	closed  bool
	// removed is, per chain, the highest number a removal took: Sync has nothing
	// to make durable at or below it.
	removed map[string]uint64
}

// OpenRequests returns the request store of the session in sessionDir. Nothing
// is created until the first request.
func OpenRequests(sessionDir string) *Requests {
	s := &Requests{
		dir:     filepath.Clean(filepath.Join(sessionDir, requestsDir)),
		sync:    (*os.File).Sync,
		warn:    log.Printf,
		chains:  map[string]*requestChain{},
		durable: map[string]*chainDurability{},
		removed: map[string]uint64{},
	}
	openStores.Lock()
	defer openStores.Unlock()
	if openStores.dirs[s.dir] == nil {
		openStores.dirs[s.dir] = map[*Requests]struct{}{}
	}
	openStores.dirs[s.dir][s] = struct{}{}
	return s
}

// RemoveRequests removes the stored requests of the session in sessionDir, and says
// why to whoever reads one later. It works under a writer in this process that has
// them open, as a running or followed session's does: the writer lets go of its
// chains and of the bodies it kept to compare against, and the next request of each
// thread starts a new chain from a snapshot, numbered on from the last, so a ref to a
// removed record finds that it was removed rather than another body. A writer in
// another process isn't reached: what it adds to a chain it has open goes into a file
// that is no longer there.
func RemoveRequests(sessionDir, why string) error {
	dir := filepath.Clean(filepath.Join(sessionDir, requestsDir))
	openStores.Lock()
	defer openStores.Unlock()
	var stores []*Requests
	for s := range openStores.dirs[dir] {
		stores = append(stores, s)
	}
	for _, s := range stores {
		s.mu.Lock()
	}
	defer func() {
		for _, s := range stores {
			s.mu.Unlock()
		}
	}()

	rec, err := readRemoved(sessionDir)
	if err != nil {
		return err
	}
	floors := map[string]uint64{}
	for name, n := range rec.Floors {
		floors[name] = n
	}
	// An open chain knows its last number.
	var errs []error
	open := map[string]bool{}
	for _, s := range stores {
		for name, c := range s.chains {
			n, err := c.closeAt()
			errs = append(errs, err)
			floors[name] = max(floors[name], n)
			open[name] = true
			delete(s.chains, name)
		}
	}
	// Any other's numbers are at most its floor and the count of its records since,
	// and a record takes more than a byte, so the file's size bounds them without
	// reading it.
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), requestSuffix)
		if !ok || open[name] {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		floors[name] = max(floors[name], rec.Floors[name]+uint64(info.Size()))
	}
	for _, s := range stores {
		for name, n := range floors {
			s.removed[name] = max(s.removed[name], n)
			delete(s.durable, name)
		}
	}
	// The record goes first: a crash between the two leaves requests that say they
	// were removed, and the next removal finishes.
	rec = removedRecord{AtMs: time.Now().UnixMilli(), Why: why, Floors: floors}
	if err := writeRemoved(sessionDir, rec); err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := syncDir(sessionDir, (*os.File).Sync); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// RemoveAll is RemoveRequests for this store's session.
func (s *Requests) RemoveAll(why string) error {
	return RemoveRequests(filepath.Dir(s.dir), why)
}

// readRemoved is the record of a session's removed requests, empty if there is none.
func readRemoved(sessionDir string) (removedRecord, error) {
	data, err := os.ReadFile(filepath.Join(sessionDir, requestsRemoved))
	if errors.Is(err, fs.ErrNotExist) {
		return removedRecord{}, nil
	}
	if err != nil {
		return removedRecord{}, err
	}
	var rec removedRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		// Numbering on from nothing could issue a number twice. A body's CRC
		// still catches that in every ref written since refs carried one.
		return removedRecord{Why: "the record of why is damaged"}, nil
	}
	return rec, nil
}

func writeRemoved(sessionDir string, rec removedRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(sessionDir, ".requests-removed-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(sessionDir, requestsRemoved))
}

// PutRequest stores body in thread's chain and returns a reference to it. The
// base is whichever recent record shares the most with body, and a body that
// shares less than half with all of them is a snapshot. body is kept to compare
// later requests against, so it must not change afterwards.
func (s *Requests) PutRequest(thread event.ThreadID, body []byte) (event.BlobRef, error) {
	name := chainName(thread)
	for {
		c, err := s.chain(name)
		if err != nil {
			return "", err
		}
		c.mu.Lock()
		if c.f == nil { // pushed out since the lookup
			c.mu.Unlock()
			continue
		}
		ref, err := c.put(body)
		c.mu.Unlock()
		return ref, err
	}
}

// chainDurability is how much of a thread's file is known to be on disk. It
// outlives the chain, which eviction can close at any time, and has its own lock
// because PutRequest must never wait for an fsync.
type chainDurability struct {
	mu    sync.Mutex
	n     uint64 // last record fsynced
	named bool   // the file's directory entry is durable too
	err   error
}

// Sync makes the record ref names durable, and with it every record it is built
// on, which are earlier in the same file. An item that refers to a record must
// not reach the log before this returns. It can wait as long as the disk does,
// so it belongs on a background goroutine, where it holds up nothing in
// PutRequest. It still works after Close.
//
// It fsyncs through a handle of its own, since the chain's can be closed under
// it. A failure sticks to the thread: retrying an fsync can report success
// without the data having landed, so nothing later in that file can be vouched
// for.
func (s *Requests) Sync(ref event.BlobRef) error {
	id, err := parseRequestRef(ref)
	if err != nil {
		return err
	}
	name, n := id.name, id.n
	s.mu.Lock()
	if n <= s.removed[name] {
		s.mu.Unlock()
		return nil // removed: there is nothing left to keep
	}
	d := s.durable[name]
	if d == nil {
		d = &chainDurability{}
		s.durable[name] = d
	}
	s.mu.Unlock()

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	if n <= d.n {
		return nil
	}
	if err := s.syncChain(name, d.named); err != nil {
		s.mu.Lock()
		gone := n <= s.removed[name]
		s.mu.Unlock()
		if gone {
			return nil // removed while this was syncing it
		}
		d.err = fmt.Errorf("sessionlog: %s: %w", ref, err)
		return d.err
	}
	d.n, d.named = n, true
	return nil
}

// syncChain fsyncs a thread's file and, unless named, the directory entries that
// lead to it. The session's directory is already durable, but requests/ may be
// as new as the file is. Whether the file is new isn't checked: one reopened
// after a crash can have an entry that never landed either.
func (s *Requests) syncChain(name string, named bool) error {
	f, err := os.OpenFile(filepath.Join(s.dir, name+requestSuffix), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(s.sync(f), f.Close()); err != nil {
		return err
	}
	if named {
		return nil
	}
	if err := syncDir(s.dir, s.sync); err != nil {
		return err
	}
	return syncDir(filepath.Dir(s.dir), s.sync)
}

// Close closes every chain. A later PutRequest gets ErrClosed.
func (s *Requests) Close() error {
	openStores.Lock()
	if stores := openStores.dirs[s.dir]; stores != nil {
		delete(stores, s)
		if len(stores) == 0 {
			delete(openStores.dirs, s.dir)
		}
	}
	openStores.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	var errs []error
	for _, c := range s.chains {
		errs = append(errs, c.close())
	}
	s.chains = nil
	return errors.Join(errs...)
}

func (s *Requests) chain(name string) (*requestChain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	c := s.chains[name]
	if c == nil {
		if len(s.chains) >= maxOpenChains {
			if err := s.evict(); err != nil {
				return nil, err
			}
		}
		var err error
		if c, err = s.openChain(name); err != nil {
			return nil, err
		}
		s.chains[name] = c
	}
	s.clock++
	c.used = s.clock
	return c, nil
}

// evict closes the least recently used chain. s.mu is held.
func (s *Requests) evict() error {
	var oldest string
	for name, c := range s.chains {
		if oldest == "" || c.used < s.chains[oldest].used {
			oldest = name
		}
	}
	c := s.chains[oldest]
	delete(s.chains, oldest)
	return c.close()
}

// requestChain is the writing side of one thread's file. mu is held for each
// record, so requests in one thread take turns and other threads never wait.
type requestChain struct {
	name string
	used uint64 // guarded by Requests.mu

	mu     sync.Mutex
	f      *os.File // nil once closed
	size   int64    // end of the last good record
	n      uint64
	recent []recentRequest // oldest first
	buf    []byte
}

type recentRequest struct {
	n     uint64
	body  []byte
	depth int // records back to its snapshot
	tails int // bytes of tail back to its snapshot
}

// openChain opens a thread's file, setting aside anything after its last good
// record, which must not sit in front of new ones.
func (s *Requests) openChain(name string) (*requestChain, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(s.dir, name+requestSuffix)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		f.Close()
		return nil, err
	}
	c := &requestChain{name: name, f: f, n: s.removed[name]}
	if len(data) == 0 {
		// A chain whose requests were removed numbers on from them, whichever
		// process removed them.
		rec, err := readRemoved(filepath.Dir(s.dir))
		if err != nil {
			f.Close()
			return nil, err
		}
		c.n = max(c.n, rec.Floors[name])
	}
	good := scanRequests(data, func(r requestRecord) { c.n = max(c.n, r.n) })
	c.size = int64(good)
	if good < len(data) {
		if err := setAside(path, c.size, int64(len(data)), s.sync, s.warn); err != nil {
			f.Close()
			return nil, err
		}
	}
	return c, nil
}

func (c *requestChain) put(body []byte) (event.BlobRef, error) {
	rec := recentRequest{n: c.n + 1, body: body}
	var baseN uint64
	keep, end := 0, 0
	if base, k, e := c.pick(body); base != nil && base.depth < maxChainDepth && (base.depth < snapshotMinRecords || base.tails*2 < len(body)) {
		baseN, keep, end = base.n, k, e
		rec.depth = base.depth + 1
		rec.tails = base.tails + len(body) - k - e
	}
	tail := body[keep : len(body)-end]

	if err := c.write(rec.n, baseN, keep, end, tail); err != nil {
		c.recover()
		return "", err
	}
	c.n = rec.n

	if len(c.recent) == requestWindow {
		c.recent = append(c.recent[:0], c.recent[1:]...)
	}
	c.recent = append(c.recent, rec)
	return bodyRef(c.name, rec.n, crc32.Checksum(body, requestCRC)), nil
}

// write appends a record. A snapshot goes straight to the file rather than
// through buf, which would then keep a second copy of the body for no gain.
func (c *requestChain) write(n, base uint64, keep, end int, tail []byte) error {
	c.buf, _ = appendRequestHeader(c.buf[:0], n, base, keep, end, tail)
	size := len(c.buf) + len(tail) + 1
	if len(tail) < maxBufferedTail {
		c.buf = append(append(c.buf, tail...), '\n')
		tail = nil
	}
	if _, err := c.f.Write(c.buf); err != nil {
		return err
	}
	if tail != nil {
		if _, err := c.f.Write(tail); err != nil {
			return err
		}
		if _, err := c.f.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	c.size += int64(size)
	return nil
}

// pick finds the recent record that shares the most with body, or nil if none
// shares at least half.
func (c *requestChain) pick(body []byte) (base *recentRequest, keep, end int) {
	for i := len(c.recent) - 1; i >= 0; i-- {
		r := &c.recent[i]
		k := commonPrefix(r.body, body)
		e := commonSuffix(r.body[k:], body[k:])
		if k+e > keep+end {
			base, keep, end = r, k, e
		}
		if k+e == len(body) {
			break
		}
	}
	if (keep+end)*2 < len(body) {
		return nil, 0, 0
	}
	return base, keep, end
}

// recover gets past a failed write. Whatever landed is cut off, and if even that
// fails a reader skips it. Either way no base is trusted past this point.
func (c *requestChain) recover() {
	if c.f.Truncate(c.size) != nil {
		if fi, err := c.f.Stat(); err == nil {
			c.size = fi.Size()
		}
	}
	c.recent = c.recent[:0]
}

func (c *requestChain) close() error {
	_, err := c.closeAt()
	return err
}

// closeAt closes the chain and says the last number it issued.
func (c *requestChain) closeAt() (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.f
	c.f, c.recent, c.buf = nil, nil, nil
	if f == nil {
		return c.n, nil
	}
	return c.n, f.Close()
}

func appendRequestHeader(dst []byte, n, base uint64, keep, end int, tail []byte) ([]byte, uint32) {
	start := len(dst)
	dst = fmt.Appendf(dst, "%s %d %d %d %d %d ", requestMagic, n, base, keep, end, len(tail))
	crc := crc32.Update(crc32.Checksum(dst[start:], requestCRC), requestCRC, tail)
	return fmt.Appendf(dst, "%08x\n", crc), crc
}

type requestRecord struct {
	n, base   uint64
	keep, end int
	tail      []byte
	crc       uint32
}

func (r requestRecord) size() int { return r.keep + len(r.tail) + r.end }

// parseRequest reads the record at the start of data and returns its length, or
// 0 if there isn't a good one there.
func parseRequest(data []byte) (requestRecord, int) {
	var r requestRecord
	line := data[:min(len(data), maxRequestHeader)]
	nl := bytes.IndexByte(line, '\n')
	if nl < 0 {
		return r, 0
	}
	fields := strings.Fields(string(line[:nl]))
	if len(fields) != 7 || fields[0] != requestMagic {
		return r, 0
	}
	var nums [5]uint64
	for i := range nums {
		v, err := strconv.ParseUint(fields[i+1], 10, 63)
		if err != nil {
			return r, 0
		}
		nums[i] = v
	}
	crc, err := strconv.ParseUint(fields[6], 16, 32)
	if err != nil {
		return r, 0
	}

	tailLen := nums[4]
	total := uint64(nl) + 1 + tailLen + 1
	if tailLen > uint64(len(data)) || total > uint64(len(data)) || data[total-1] != '\n' {
		return r, 0
	}
	tail := data[nl+1 : total-1]
	header := data[:nl-len(fields[6])]
	if uint32(crc) != crc32.Update(crc32.Checksum(header, requestCRC), requestCRC, tail) {
		return r, 0
	}
	r = requestRecord{n: nums[0], base: nums[1], keep: int(nums[2]), end: int(nums[3]), tail: tail, crc: uint32(crc)}
	if r.n == 0 || r.base >= r.n || (r.base == 0 && (r.keep != 0 || r.end != 0)) {
		return requestRecord{}, 0
	}
	return r, int(total)
}

// scanRequests calls visit for every good record in data and returns the offset
// just past the last one. After a bad record it searches for the next good one.
// Text that looks like a record but is really a body's bytes fails the CRC.
func scanRequests(data []byte, visit func(requestRecord)) int {
	marker := []byte(requestMagic + " ")
	good := 0
	for pos := 0; pos < len(data); {
		r, n := parseRequest(data[pos:])
		if n > 0 {
			visit(r)
			pos += n
			good = pos
			continue
		}
		next := bytes.Index(data[pos+1:], marker)
		if next < 0 {
			break
		}
		pos += 1 + next
	}
	return good
}

// RequestReader rebuilds the bodies of a session's requests, byte for byte. It
// reads a whole thread's file on first use, so it is meant for a session that
// isn't being written. It is not safe for concurrent use.
type RequestReader struct {
	dir    string
	chains map[string]map[uint64]requestRecord
}

// NewRequestReader returns a reader for the session in sessionDir.
func NewRequestReader(sessionDir string) *RequestReader {
	return &RequestReader{
		dir:    filepath.Join(sessionDir, requestsDir),
		chains: map[string]map[uint64]requestRecord{},
	}
}

// Get returns the body ref names. It returns ErrCorrupt if the record, or one it
// is built on, is damaged or missing, or if the body it rebuilds isn't the one
// the ref was issued for. A ref with a record's CRC is checked against that
// record only, and one from before refs had a CRC can't be checked.
func (r *RequestReader) Get(ref event.BlobRef) ([]byte, error) {
	id, err := parseRequestRef(ref)
	if err != nil {
		return nil, err
	}
	body, err := r.get(ref, id)
	if err != nil {
		if rec, rerr := readRemoved(filepath.Dir(r.dir)); rerr == nil && rec.AtMs != 0 && id.n <= rec.Floors[id.name] {
			return nil, fmt.Errorf("%w on %s: %s", ErrRequestRemoved, time.UnixMilli(rec.AtMs).Format(time.DateTime), rec.Why)
		}
	}
	return body, err
}

func (r *RequestReader) get(ref event.BlobRef, id requestID) ([]byte, error) {
	records, err := r.load(id.name)
	if err != nil {
		return nil, err
	}
	rec, ok := records[id.n]
	if !ok {
		return nil, fmt.Errorf("%w: no record %s", ErrCorrupt, ref)
	}
	if id.sum == sumRecord && rec.crc != id.crc {
		return nil, fmt.Errorf("%w: %s: record is now a different one", ErrCorrupt, ref)
	}
	body, err := appendRequestRange(make([]byte, 0, rec.size()), records, rec, 0, rec.size())
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCorrupt, ref, err)
	}
	if id.sum == sumBody && crc32.Checksum(body, requestCRC) != id.crc {
		return nil, fmt.Errorf("%w: %s: body is now a different one", ErrCorrupt, ref)
	}
	return body, nil
}

func (r *RequestReader) load(name string) (map[uint64]requestRecord, error) {
	if records, ok := r.chains[name]; ok {
		return records, nil
	}
	data, err := os.ReadFile(filepath.Join(r.dir, name+requestSuffix))
	if err != nil {
		return nil, err
	}
	records := map[uint64]requestRecord{}
	scanRequests(data, func(rec requestRecord) { records[rec.n] = rec })
	r.chains[name] = records
	return records, nil
}

// appendRequestRange appends bytes lo to hi of a record's body. Only the ranges
// that are wanted are followed down the chain, so a long chain of small tails
// costs what the body costs and doesn't rebuild every body along the way. It
// keeps its own stack of ranges still to append, rather than recursing: a log
// written before chains were capped can be thousands of records deep.
func appendRequestRange(dst []byte, records map[uint64]requestRecord, r requestRecord, lo, hi int) ([]byte, error) {
	// A span is a range of a record's body, or bytes to append as they are.
	type span struct {
		r       requestRecord
		lo, hi  int
		literal []byte
	}
	todo := []span{{r: r, lo: lo, hi: hi}}
	for len(todo) > 0 {
		s := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if s.literal != nil {
			dst = append(dst, s.literal...)
			continue
		}
		r, lo, hi := s.r, s.lo, s.hi
		var base requestRecord
		if r.base != 0 {
			var ok bool
			if base, ok = records[r.base]; !ok {
				return nil, fmt.Errorf("base record %d is missing", r.base)
			}
			if r.keep+r.end > base.size() {
				return nil, fmt.Errorf("record %d reuses more than base %d holds", r.n, r.base)
			}
		}

		// Pushed last first: what is kept from the base, the tail, then the end
		// of the base.
		endStart := r.keep + len(r.tail)
		if hi > endStart {
			shift := base.size() - r.end - endStart
			todo = append(todo, span{r: base, lo: max(lo, endStart) + shift, hi: hi + shift})
		}
		if tailLo, tailHi := max(lo, r.keep), min(hi, endStart); tailLo < tailHi {
			todo = append(todo, span{literal: r.tail[tailLo-r.keep : tailHi-r.keep]})
		}
		if lo < r.keep {
			todo = append(todo, span{r: base, lo: lo, hi: min(hi, r.keep)})
		}
	}
	return dst, nil
}

// bodyRef is a ref to record n that carries the CRC of its whole body:
// requests/main.delta#12:body=1a2b3c4d. A ref with a record's CRC has only hex
// digits there, so the two can't be confused.
func bodyRef(name string, n uint64, crc uint32) event.BlobRef {
	return event.BlobRef(fmt.Sprintf("%s/%s%s#%d:%s%08x", requestsDir, name, requestSuffix, n, bodySumMarker, crc))
}

const bodySumMarker = "body="

// refSum is what a ref's CRC covers.
type refSum int

const (
	sumNone   refSum = iota // a ref from before refs had a CRC
	sumRecord               // the named record's header and tail
	sumBody                 // the whole rebuilt body
)

// requestID is a parsed ref.
type requestID struct {
	name string
	n    uint64
	crc  uint32
	sum  refSum
}

// parseRequestRef refuses a ref that could name a file outside the requests
// directory: refs are read back out of files on disk. The name is taken as it
// stands, which is how a recording from before names were hashed finds its file.
func parseRequestRef(ref event.BlobRef) (requestID, error) {
	bad := fmt.Errorf("sessionlog: bad request ref %q", ref)
	file, num, ok := strings.Cut(string(ref), "#")
	dir, base, ok2 := strings.Cut(file, "/")
	name, ok3 := strings.CutSuffix(base, requestSuffix)
	if !ok || !ok2 || !ok3 || dir != requestsDir || !safeChainName(name) {
		return requestID{}, bad
	}
	id := requestID{name: name}
	num, sum, checked := strings.Cut(num, ":")
	var err error
	if id.n, err = strconv.ParseUint(num, 10, 63); err != nil {
		return requestID{}, bad
	}
	if checked {
		id.sum = sumRecord
		if s, ok := strings.CutPrefix(sum, bodySumMarker); ok {
			if len(s) != 8 {
				return requestID{}, bad
			}
			sum, id.sum = s, sumBody
		}
		crc, err := strconv.ParseUint(sum, 16, 32)
		if err != nil {
			return requestID{}, bad
		}
		id.crc = uint32(crc)
	}
	return id, nil
}

// chainName maps a thread to a file name. Thread IDs come from request headers,
// so one that isn't plainly safe is hashed rather than trusted in a path. So is
// one with an uppercase letter: on a case-insensitive volume, names differing
// only by case would share a file, and each thread's records would number from
// one in it.
func chainName(thread event.ThreadID) string {
	if s := string(thread); safeChainName(s) && s == strings.ToLower(s) {
		return s
	}
	sum := sha256.Sum256([]byte(thread))
	return "thread-" + hex.EncodeToString(sum[:16])
}

func safeChainName(s string) bool {
	if s == "" || len(s) > 64 || s[0] == '.' {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

func commonPrefix(a, b []byte) int {
	n := min(len(a), len(b))
	i := 0
	for i+compareChunk <= n && bytes.Equal(a[i:i+compareChunk], b[i:i+compareChunk]) {
		i += compareChunk
	}
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

func commonSuffix(a, b []byte) int {
	n := min(len(a), len(b))
	i := 0
	for i+compareChunk <= n && bytes.Equal(a[len(a)-i-compareChunk:len(a)-i], b[len(b)-i-compareChunk:len(b)-i]) {
		i += compareChunk
	}
	for i < n && a[len(a)-i-1] == b[len(b)-i-1] {
		i++
	}
	return i
}
