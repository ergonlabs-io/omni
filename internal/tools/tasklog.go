package tools

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	// maxTaskLog is how much of one task's output stays on disk, and the latest is
	// what stays. A dev server that lasts all day is why it can't be everything.
	maxTaskLog = 64 << 20
	// maxTaskLine is how long a line waits to be finished before it's written anyway.
	maxTaskLine = 64 << 10
	// partialWait is how long a line with no end waits, once it has gone quiet, for
	// the rest. A prompt never gets one, and nobody could see it otherwise. wordWait
	// is that wait in the middle of a word, which is where a secret could be cut in
	// two: whatever it is has longer to finish, as a prompt usually ends in a space.
	partialWait = 200 * time.Millisecond
	wordWait    = 2 * time.Second
)

// outputLog is a background task's output, on disk and in the order it came. Offsets
// count bytes from the start of the task's output, and they stay valid for as long as
// the bytes do, across runs of the session too. It goes through a redactor a line at
// a time on the way in, so nothing else ever holds the raw text: not this file, and
// not a reader whose chunks happen to split a secret. A task's log is under omni's
// home, out of a command's reach, because the same text in the session's scratch
// folder could be read without any of this.
type outputLog struct {
	dir    string
	name   string
	redact *redactor
	match  func(line string)
	limit  int64 // how much stays on disk

	mu      sync.Mutex
	file    *os.File
	base    int64 // where the file being written starts
	size    int64 // of the file being written
	partial []byte
	wrote   time.Time // when partial last grew
	timer   *time.Timer
	closed  bool
}

// taskLogName is what a task's files start with. A task's ID holds a call's ID, which
// the model's provider chose, so it can't go in a path as it is.
func taskLogName(id event.TaskID) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:12])
}

func openOutputLog(dir string, id event.TaskID, r *redactor, match func(string)) (*outputLog, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l := &outputLog{dir: dir, name: taskLogName(id), redact: r, match: match, limit: maxTaskLog}
	if err := l.next(); err != nil {
		return nil, err
	}
	return l, nil
}

func segmentName(name string, base int64) string { return fmt.Sprintf("%s.%020d.log", name, base) }

// next starts a new file at the end of the output.
func (l *outputLog) next() error {
	f, err := os.OpenFile(filepath.Join(l.dir, segmentName(l.name, l.base)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	l.file, l.size = f, 0
	return nil
}

// Write never fails: a problem with the log costs the copy, not the command, which
// would otherwise block on a pipe nobody reads.
func (l *outputLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return len(p), nil
	}
	rest := p
	for len(rest) > 0 {
		i := slices.Index(rest, '\n')
		if i < 0 {
			l.partial = append(l.partial, rest...)
			break
		}
		l.partial = append(l.partial, rest[:i+1]...)
		rest = rest[i+1:]
		l.flush()
	}
	if len(l.partial) >= maxTaskLine {
		l.flushTo(lineCut(l.partial))
	}
	if len(l.partial) > 0 {
		l.wrote = time.Now()
		if l.timer == nil {
			l.timer = time.AfterFunc(l.quiet(), l.settle)
		}
	}
	return len(p), nil
}

// quiet is how long what is held waits for more. The caller has the lock.
func (l *outputLog) quiet() time.Duration {
	if unicode.IsSpace(rune(l.partial[len(l.partial)-1])) {
		return partialWait
	}
	return wordWait
}

// settle writes a line that has stopped growing, or looks again when it might have.
func (l *outputLog) settle() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.timer = nil
	if l.closed || len(l.partial) == 0 {
		return
	}
	if wait := l.quiet() - time.Since(l.wrote); wait > 0 {
		l.timer = time.AfterFunc(wait, l.settle)
		return
	}
	l.flush()
}

// flush writes what is held. The caller has the lock.
func (l *outputLog) flush() { l.flushTo(len(l.partial)) }

// flushTo writes the first n bytes of what is held. The caller has the lock.
func (l *outputLog) flushTo(n int) {
	if n == 0 {
		return
	}
	line := l.redact.line(strings.ToValidUTF8(string(l.partial[:n]), "�"))
	l.partial = append(l.partial[:0], l.partial[n:]...)
	if line == "" {
		return
	}
	l.append(line)
	if l.match != nil {
		l.match(strings.TrimRight(line, "\r\n"))
	}
}

func (l *outputLog) append(line string) {
	if l.file == nil {
		return
	}
	if l.size >= l.limit/2 {
		l.rotate()
		if l.file == nil {
			return
		}
	}
	n, err := l.file.WriteString(line)
	l.size += int64(n)
	if err != nil {
		l.file.Close()
		l.file = nil
	}
}

// rotate moves to a new file and drops all but the latest full one, so a log holds
// between half of its limit and all of it.
func (l *outputLog) rotate() {
	l.file.Close()
	l.file = nil
	segments, err := taskSegments(l.dir, l.name)
	if err != nil {
		return
	}
	for _, s := range segments[:max(len(segments)-1, 0)] {
		_ = os.Remove(s.path)
	}
	l.base += l.size
	_ = l.next()
}

// takeOver starts the log from a stream that was being redacted somewhere else: text
// that r has been through, and held, the raw line r hasn't seen yet. The text isn't
// redacted again, as doing so under the caller's locks could take many seconds. r goes
// on from here, because a private key that has started can't be told from anything else.
func (l *outputLog) takeOver(text io.Reader, r *redactor, held []byte) {
	l.mu.Lock()
	l.redact = r
	buf := make([]byte, 1<<20)
	for {
		n, err := text.Read(buf)
		l.append(string(buf[:n]))
		if err != nil {
			break
		}
	}
	l.mu.Unlock()
	_, _ = l.Write(held)
}

// cutOff lets go of a line a kill may have stopped half way, as a capture does.
func (l *outputLog) cutOff() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.partial = nil
}

func (l *outputLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.flush()
	l.closed = true
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
}

// discard takes away a log whose task never started.
func (l *outputLog) discard() {
	l.close()
	if segments, err := taskSegments(l.dir, l.name); err == nil {
		for _, s := range segments {
			_ = os.Remove(s.path)
		}
	}
}

type segment struct {
	path string
	base int64
	size int64
}

func taskSegments(dir, name string) ([]segment, error) {
	paths, err := filepath.Glob(filepath.Join(dir, name+".*.log"))
	if err != nil {
		return nil, err
	}
	var out []segment
	for _, path := range paths {
		middle := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), name+"."), ".log")
		base, err := strconv.ParseInt(middle, 10, 64)
		if err != nil {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue // rotated away since the glob
		}
		out = append(out, segment{path: path, base: base, size: info.Size()})
	}
	slices.SortFunc(out, func(a, b segment) int { return cmp.Compare(a.base, b.base) })
	return out, nil
}

// TaskOutput is a piece of a task's output.
type TaskOutput struct {
	Text string
	// Offset is where Text starts, which can be later than was asked for if that
	// part of the output is no longer kept. Next is where to read from for more,
	// and End is where the output stops for now.
	Offset, Next, End int64
}

// ErrNoTask means nothing is known of that task: no process, and no output.
var ErrNoTask = errors.New("no such task")

// ReadTaskOutput reads a task's output from dir, which works whether or not it is
// running, or this run started it. A negative offset counts back from the end. The
// text stops short of a rune cut in half, which the next read starts with.
func ReadTaskOutput(dir string, id event.TaskID, offset int64, limit int) (TaskOutput, error) {
	name := taskLogName(id)
	// A file can go as it's opened, if the log moves on. Twice in a row would take a
	// task writing 32 MiB between two steps of this.
	for range 3 {
		out, err := readSegments(dir, name, offset, limit)
		if !errors.Is(err, os.ErrNotExist) {
			return out, err
		}
	}
	return TaskOutput{}, ErrNoTask
}

func readSegments(dir, name string, offset int64, limit int) (TaskOutput, error) {
	segments, err := taskSegments(dir, name)
	if err != nil {
		return TaskOutput{}, err
	}
	if len(segments) == 0 {
		return TaskOutput{}, os.ErrNotExist
	}
	last := segments[len(segments)-1]
	out := TaskOutput{Offset: offset, End: last.base + last.size}
	if offset < 0 {
		out.Offset = out.End + offset
	}
	out.Offset = min(max(out.Offset, segments[0].base), out.End)

	data := make([]byte, 0, min(int64(limit), out.End-out.Offset))
	at := out.Offset
	for _, s := range segments {
		if at >= s.base+s.size || len(data) >= limit {
			continue
		}
		if data, err = readSegment(s, data, at, limit); err != nil {
			return TaskOutput{}, err
		}
		at = out.Offset + int64(len(data))
	}
	text := string(data)
	if at < out.End {
		text = cutRune(text)
	}
	out.Text = strings.ToValidUTF8(text, "�")
	out.Next = out.Offset + int64(len(text))
	return out, nil
}

func readSegment(s segment, data []byte, at int64, limit int) ([]byte, error) {
	f, err := os.Open(s.path)
	if err != nil {
		return data, err
	}
	defer f.Close()
	if _, err := f.Seek(at-s.base, io.SeekStart); err != nil {
		return data, err
	}
	start := len(data)
	data = data[:start+min(limit-start, int(s.base+s.size-at))]
	n, err := io.ReadFull(f, data[start:])
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		err = nil
	}
	return data[:start+n], err
}
