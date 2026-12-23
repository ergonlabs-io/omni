package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const defaultFlushEvery = 100 * time.Millisecond

var _ Log = (*fileLog)(nil)

// options are the parts of a log that tests replace.
type options struct {
	segmentBytes int64
	flushEvery   time.Duration
	sync         func(*os.File) error
	now          func() time.Time
	warn         func(format string, args ...any)
	probing      func() // for a test: runs while Holder has a free lease locked
}

func defaultOptions() options {
	return options{
		segmentBytes: defaultSegmentBytes,
		flushEvery:   defaultFlushEvery,
		sync:         (*os.File).Sync,
		now:          time.Now,
		warn:         log.Printf,
	}
}

// batched reports whether an item may wait for the next fsync rather than get
// its own. Everything else is durable, including kinds this build doesn't know,
// because losing an acknowledged item is worse than a slower append.
//
// Items share one file written in seq order, and fsync covers everything
// written so far, so causal order needs nothing more: flushing a tool intent
// flushes the model call behind it.
func batched(k event.Kind) bool {
	return k == event.KindModelCall
}

// fileLog is a Log of JSON Lines segments. It is safe for concurrent use, but
// a session's writer actor is expected to be its only appender.
type fileLog struct {
	dir  string
	id   event.SessionID
	opts options
	lock int // flock held for as long as the log is open

	mu       sync.Mutex
	segments []segment // the last is active
	file     *os.File  // the active segment
	index    *os.File  // the active segment's index
	mark     *os.File  // the watermark, overwritten after each fsync
	written  int64     // bytes written to the active segment
	head     uint64    // last seq assigned
	synced   uint64    // last seq fsynced, which is as far as readers can see
	timer    *time.Timer
	subs     map[*subscription]struct{}
	failed   error
	retryAt  time.Time // when a failed log next tries to reopen itself
	closed   bool

	pumps sync.WaitGroup
}

// openLog opens a log directory for writing, setting a torn tail aside. Everything
// left in the file is fsynced before anything is served, because a process that
// was killed can leave acknowledged batches only in the page cache.
func openLog(dir string, id event.SessionID, opts options) (*fileLog, error) {
	lock, err := lockFile(filepath.Join(dir, "lock"), ErrLocked)
	if err != nil {
		return nil, err
	}
	l := &fileLog{dir: dir, id: id, opts: opts, lock: lock, subs: map[*subscription]struct{}{}}
	claimed := loadWatermark(dir)
	if l.mark, err = os.OpenFile(filepath.Join(dir, watermarkFile), os.O_CREATE|os.O_WRONLY, 0o600); err != nil {
		syscall.Close(lock)
		return nil, err
	}
	if err := l.load(claimed); err != nil {
		l.mark.Close()
		syscall.Close(lock)
		return nil, err
	}
	return l, nil
}

// lockFile takes an exclusive flock on path, or fails with held if someone else
// has it. The kernel drops the lock if the process dies. It is a bare descriptor
// because a dropped os.File closes itself during garbage collection, which
// would end the lock without anyone asking. Close-on-exec stops a child, such as
// the agent a launch process starts, from keeping it after the process dies.
func lockFile(path string, held error) (int, error) {
	return lockFileFlags(path, held, syscall.O_CREAT)
}

// lockExistingFile is lockFile for a file that is there already, and ErrNotFound
// where it isn't. A session's lease file is made with the session, so one that is
// gone means the session is being removed, and looking at it must not put the file
// back: the directory's removal would then find something in it.
func lockExistingFile(path string, held error) (int, error) {
	return lockFileFlags(path, held, 0)
}

func lockFileFlags(path string, held error, create int) (int, error) {
	fd, err := syscall.Open(path, create|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if errors.Is(err, syscall.ENOENT) && create == 0 {
		return -1, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return -1, fmt.Errorf("%w: %s", held, path)
		}
		return -1, err
	}
	return fd, nil
}

func (l *fileLog) load(claimed watermark) error {
	nums, err := segmentNumbers(l.dir)
	if err != nil {
		return err
	}
	if len(nums) == 0 || claimed.segment > nums[len(nums)-1] {
		if claimed.segment > 0 {
			return fmt.Errorf("%w: %s: segment %d is gone, with seq %d fsynced in it",
				ErrCorrupt, l.dir, claimed.segment, claimed.seq)
		}
		return l.startSegment(1, 1)
	}

	// All but the last were fsynced before the next one started.
	for i, num := range nums[:len(nums)-1] {
		path := segmentPath(l.dir, num)
		first, err := firstSeq(path)
		if err != nil {
			return err
		}
		if i > 0 && first <= l.segments[i-1].first {
			return fmt.Errorf("%w: %s: first seq %d does not follow %d",
				ErrCorrupt, path, first, l.segments[i-1].first)
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		l.segments = append(l.segments, segment{num: num, path: path, first: first, size: info.Size()})
	}

	if err := l.recoverTail(nums[len(nums)-1], claimed); err != nil {
		return err
	}
	last := len(l.segments) - 1
	for i := range l.segments[:last] {
		if err := l.segments[i].openIndex(); err != nil {
			return err
		}
	}

	active := l.segments[last]
	if err := os.WriteFile(indexPath(active.path), encodeIndex(active.index), 0o600); err != nil {
		return err
	}
	if l.file, err = os.OpenFile(active.path, os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
		return err
	}
	if l.index, err = os.OpenFile(indexPath(active.path), os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
		l.file.Close()
		return err
	}
	if err := l.opts.sync(l.file); err != nil {
		l.file.Close()
		l.index.Close()
		return err
	}
	l.written = active.size
	if l.head > 0 {
		l.writeWatermark()
	}
	return nil
}

// recoverTail finds the active segment, setting a torn tail aside. A bad line
// the watermark covers is damage, and so is a file that stops short of it. A
// crash just after rotating can leave the newest segment with nothing good in
// it, and then the one before it is the tail again. That one was fsynced whole
// before the newest was created, so nothing in it can be a tear. The newest is
// removed only once that holds, or a refused open would leave the next open
// with less proof than this one had.
func (l *fileLog) recoverTail(num int, claimed watermark) error {
	var empty []string // newest first, so a crash partway leaves no gap
	for sealed := false; ; sealed = true {
		path := segmentPath(l.dir, num)
		wantFirst := uint64(0)
		if len(l.segments) == 0 {
			wantFirst = 1
		}
		scan, err := scanSegment(path, wantFirst, claimed.claim(num))
		if err != nil {
			return err
		}
		proven := claimed.claim(num)
		if sealed {
			proven = max(proven, scan.size)
		}
		if scan.good < proven {
			return fmt.Errorf("%w: %s: bad at byte %d, but %d bytes were fsynced", ErrCorrupt, path, scan.good, proven)
		}
		if claimed.claim(num) > 0 && scan.claimedSeq != claimed.seq {
			return fmt.Errorf("%w: %s: byte %d ends seq %d, but seq %d was fsynced there",
				ErrCorrupt, path, claimed.offset, scan.claimedSeq, claimed.seq)
		}
		if scan.size > scan.good {
			if err := setAside(path, scan.good, scan.size, l.opts.sync, l.opts.warn); err != nil {
				return err
			}
		}
		if scan.last > 0 || len(l.segments) == 0 {
			seg := segment{num: num, path: path, first: max(scan.first, 1), size: scan.good, index: scan.index}
			if scan.last > 0 && len(l.segments) > 0 && scan.first <= l.segments[len(l.segments)-1].first {
				return fmt.Errorf("%w: %s: first seq %d does not follow the last segment", ErrCorrupt, path, scan.first)
			}
			l.segments = append(l.segments, seg)
			l.head, l.synced = scan.last, scan.last
			for _, path := range empty {
				if err := os.Remove(path); err != nil {
					return err
				}
				os.Remove(indexPath(path))
			}
			return nil
		}

		empty = append(empty, path)
		prev := l.segments[len(l.segments)-1]
		l.segments = l.segments[:len(l.segments)-1]
		num = prev.num
	}
}

// openIndex loads a sealed segment's index, rebuilding it if it is unusable.
func (s *segment) openIndex() error {
	records, err := loadIndex(indexPath(s.path), s.first, s.size)
	if err == nil {
		s.index = records
		return nil
	}
	scan, err := scanSegment(s.path, s.first, 0)
	if err != nil {
		return err
	}
	if scan.size > scan.good {
		return fmt.Errorf("%w: %s: bad line at byte %d of a sealed segment", ErrCorrupt, s.path, scan.good)
	}
	s.index = scan.index
	// Failing to save it costs the next open a rescan, nothing more.
	_ = os.WriteFile(indexPath(s.path), encodeIndex(s.index), 0o600)
	return nil
}

func segmentNumbers(dir string) ([]int, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.seg"))
	if err != nil {
		return nil, err
	}
	nums := make([]int, 0, len(paths))
	for _, p := range paths {
		var num int
		if _, err := fmt.Sscanf(filepath.Base(p), "%06d.seg", &num); err != nil {
			return nil, fmt.Errorf("%w: unexpected file %s", ErrCorrupt, p)
		}
		nums = append(nums, num)
	}
	slices.Sort(nums)
	for i := 1; i < len(nums); i++ {
		if nums[i] != nums[i-1]+1 {
			return nil, fmt.Errorf("%w: %s: no segment %d", ErrCorrupt, dir, nums[i-1]+1)
		}
	}
	return nums, nil
}

// startSegment creates and activates a segment. The directory is fsynced too,
// or an acknowledged entry could be lost along with the file's name.
func (l *fileLog) startSegment(num int, first uint64) error {
	path := segmentPath(l.dir, num)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	index, err := os.OpenFile(indexPath(path), os.O_CREATE|os.O_TRUNC|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		file.Close()
		return err
	}
	if err := syncDir(l.dir, l.opts.sync); err != nil {
		file.Close()
		index.Close()
		return err
	}
	l.file, l.index, l.written = file, index, 0
	l.segments = append(l.segments, segment{num: num, path: path, first: first})
	return nil
}

func syncDir(dir string, sync func(*os.File) error) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return sync(f)
}

// rotate seals the active segment and starts the next. The old one is fsynced
// first, so an entry in the new one can't outlive one in the old.
func (l *fileLog) rotate() error {
	if err := l.syncLocked(); err != nil {
		return err
	}
	file, index := l.file, l.index
	if err := l.startSegment(l.active().num+1, l.head+1); err != nil {
		return l.fail(err)
	}
	return errors.Join(file.Close(), index.Close())
}

func (l *fileLog) active() *segment {
	return &l.segments[len(l.segments)-1]
}

// Append adds item to the log. The epoch is checked against the one on disk on
// every call, because the lease that replaces this writer's can be taken by
// another process. An Append that passes just as that happens is safe: the new
// holder can't open the log until this one is closed, so it lands first.
func (l *fileLog) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	if err := ctx.Err(); err != nil {
		return event.Entry{}, err
	}
	if item.ID == "" {
		return event.Entry{}, errors.New("sessionlog: item has no id")
	}
	if item.Version == 0 {
		item.Version = event.Version
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil && !l.closed {
		l.recoverFailed()
	}
	if err := l.usable(); err != nil {
		return event.Entry{}, err
	}
	if err := checkEpoch(filepath.Dir(l.dir), epoch); err != nil {
		return event.Entry{}, err
	}

	turn := item.TurnID
	item.TurnID = ""
	entry := event.Entry{
		Seq:         l.head + 1,
		SessionID:   l.id,
		Epoch:       epoch,
		TurnID:      turn,
		EmittedAtMs: l.opts.now().UnixMilli(),
		Item:        item,
	}
	line, err := event.Marshal(entry)
	if err != nil {
		return event.Entry{}, fmt.Errorf("sessionlog: encoding item: %w", err)
	}
	line = append(line, '\n')

	if l.written > 0 && l.written+int64(len(line)) > l.opts.segmentBytes {
		if err := l.rotate(); err != nil {
			return event.Entry{}, err
		}
	}
	offset := l.written
	if _, err := l.file.Write(line); err != nil {
		return event.Entry{}, l.fail(err)
	}
	l.written += int64(len(line))
	l.head = entry.Seq
	if entry.Seq%indexEvery == 0 {
		rec := indexRecord{entry.Seq, offset}
		active := l.active()
		active.index = append(active.index, rec)
		// A record that doesn't land only makes reads a little slower.
		_, _ = l.index.Write(encodeIndex([]indexRecord{rec}))
	}

	if batched(item.Kind()) {
		if l.timer == nil {
			l.timer = time.AfterFunc(l.opts.flushEvery, l.flush)
		}
		return entry, nil
	}
	if err := l.syncLocked(); err != nil {
		return event.Entry{}, err
	}
	return entry, nil
}

// usable reports why the log can't take a call, if it can't.
func (l *fileLog) usable() error {
	if l.closed {
		return ErrClosed
	}
	return l.failed
}

// recoverEvery is how long a failed log waits before an Append tries to reopen it.
const recoverEvery = time.Second

// fail stops the log. After a failed write or fsync the file's state is unknown,
// and retrying the fsync can report success without the data having landed, so the
// only safe recovery is to reopen, which re-reads the file: recoverFailed does that
// on a later Append, once the cause, a full disk say, may have passed.
func (l *fileLog) fail(err error) error {
	l.failed = fmt.Errorf("sessionlog: %s: %w", l.id, err)
	l.retryAt = l.opts.now().Add(recoverEvery)
	for s := range l.subs {
		s.end(l.failed)
	}
	return l.failed
}

// recoverFailed reopens a failed log from what was fsynced before it failed, so the
// log goes on in seq order with nothing after that point in it: whatever the failed
// calls wrote is cut off, as a restart would set a torn tail aside, and those calls
// reported the failure. The lock is kept throughout, so no other writer gets in.
// If it can't be done yet the log stays failed, and tries again later.
func (l *fileLog) recoverFailed() {
	if l.opts.now().Before(l.retryAt) {
		return
	}
	failed := l.failed
	err := l.reopen()
	if err != nil {
		l.failed = fmt.Errorf("%w (and reopening it failed: %v)", failed, err)
		l.retryAt = l.opts.now().Add(recoverEvery)
		return
	}
	l.failed = nil
}

func (l *fileLog) reopen() error {
	if len(l.segments) > 0 {
		active := l.active()
		if err := os.Truncate(active.path, active.size); err != nil {
			return err
		}
	}
	for _, f := range []*os.File{l.file, l.index} {
		if f != nil {
			f.Close()
		}
	}
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.file, l.index = nil, nil
	l.segments, l.head, l.synced, l.written = nil, 0, 0, 0
	if err := l.load(loadWatermark(l.dir)); err != nil {
		for _, f := range []*os.File{l.file, l.index} {
			if f != nil {
				f.Close()
			}
		}
		l.file, l.index = nil, nil
		return err
	}
	return nil
}

func (l *fileLog) syncLocked() error {
	if l.failed != nil {
		return l.failed
	}
	if l.synced == l.head {
		return nil
	}
	if err := l.opts.sync(l.file); err != nil {
		return l.fail(err)
	}
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.active().size = l.written
	l.synced = l.head
	l.writeWatermark()
	for s := range l.subs {
		s.notify(l.synced)
	}
	return nil
}

// writeWatermark records what the fsync just done covers, before a subscriber
// can see any of it. Nothing waits for this to reach the disk, and a write that
// fails leaves an older watermark, which only claims less.
func (l *fileLog) writeWatermark() {
	_, _ = l.mark.WriteAt(watermark{l.active().num, l.head, l.written}.encode(), 0)
}

// flush is the batch timer. A failure here surfaces on the next call.
func (l *fileLog) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		_ = l.syncLocked()
	}
}

// Read fsyncs first, so it sees everything Head reports.
func (l *fileLog) Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.mu.Lock()
	err := l.usable()
	if err == nil {
		err = l.syncLocked()
	}
	l.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return l.readSynced(from, limit)
}

// readSynced reads fsynced entries. It holds no lock during file I/O, so a slow
// reader can't delay the writer.
func (l *fileLog) readSynced(from uint64, limit int) ([]event.Entry, error) {
	l.mu.Lock()
	segments := slices.Clone(l.segments)
	synced := l.synced
	l.mu.Unlock()

	from = max(from, 1)
	if from > synced {
		return nil, nil
	}
	i, found := slices.BinarySearchFunc(segments, from, func(s segment, seq uint64) int {
		switch {
		case s.first < seq:
			return -1
		case s.first > seq:
			return 1
		}
		return 0
	})
	if !found {
		i--
	}
	if i < 0 {
		return nil, fmt.Errorf("%w: %s: no segment holds seq %d", ErrCorrupt, l.dir, from)
	}

	var out []event.Entry
	for ; i < len(segments); i++ {
		seg := segments[i]
		if seg.first > from {
			return nil, fmt.Errorf("%w: %s: expected seq %d, found %d", ErrCorrupt, seg.path, from, seg.first)
		}
		remaining := 0
		if limit > 0 {
			remaining = limit - len(out)
		}
		var err error
		if out, err = seg.readRange(from, remaining, out); err != nil {
			return nil, err
		}
		if limit > 0 && len(out) == limit {
			break
		}
		if len(out) > 0 {
			from = out[len(out)-1].Seq + 1
		}
	}
	return out, nil
}

// Head returns the last seq assigned.
func (l *fileLog) Head() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.head
}

// Close flushes the log and ends every subscription. A second Close does
// nothing.
func (l *fileLog) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	err := l.syncLocked()
	l.closed = true
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	for s := range l.subs {
		s.end(ErrClosed)
	}
	err = errors.Join(err, l.file.Close(), l.index.Close(), l.mark.Close(), syscall.Close(l.lock))
	l.mu.Unlock()
	l.pumps.Wait()
	return err
}
