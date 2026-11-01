package tools

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"unicode/utf8"
)

// maxSpillBytes caps the full copy of one command's output on disk.
const maxSpillBytes = 64 << 20

// capture keeps the start and end of a command's output, because errors live
// at the tail, and spills the whole stream to a file once it stops fitting.
// A chatty command can't grow memory, and its pipe is always being read, so
// it never blocks on a full pipe, not even in the background.
type capture struct {
	limit int // bytes kept in memory, half at each end
	dir   string

	mu        sync.Mutex
	head      []byte
	tail      []byte
	total     int64
	spill     *os.File
	spillPath string
	spilled   int64
	closed    bool
	to        io.Writer // where output goes from now on, once handed over
}

func newCapture(limit int, dir string) *capture {
	return &capture{limit: limit, dir: dir}
}

// Write never fails: a problem with the spill file costs the full copy, not
// the command.
func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.to != nil {
		return c.to.Write(p)
	}
	c.total += int64(len(p))

	half := c.limit / 2
	rest := p
	if room := half - len(c.head); room > 0 {
		n := min(room, len(rest))
		c.head = append(c.head, rest[:n]...)
		rest = rest[n:]
	}
	c.tail = append(c.tail, rest...)

	if c.spill == nil && c.spillPath == "" && c.total > int64(c.limit) {
		// Nothing has been dropped yet, so this file starts complete.
		c.openSpill()
		c.writeSpill(c.head)
		c.writeSpill(c.tail)
	} else {
		c.writeSpill(p)
	}

	if len(c.tail) > 2*half {
		n := copy(c.tail, c.tail[len(c.tail)-half:])
		c.tail = c.tail[:n]
	}
	return len(p), nil
}

func (c *capture) openSpill() {
	if c.dir == "" || c.closed {
		return
	}
	dir := c.dir
	c.dir = "" // one try: a failure here doesn't get better with each write
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	// CreateTemp makes it 0600: output can hold anything a command printed,
	// secrets included.
	f, err := os.CreateTemp(dir, "bash-*.out")
	if err != nil {
		return
	}
	c.spill, c.spillPath = f, f.Name()
}

func (c *capture) writeSpill(p []byte) {
	if c.spill == nil {
		return
	}
	n := min(int64(len(p)), maxSpillBytes-c.spilled)
	if n <= 0 {
		return
	}
	written, err := c.spill.Write(p[:n])
	c.spilled += int64(written)
	if err != nil {
		c.spill.Close()
		c.spill = nil
	}
}

// close ends the spill. Output that arrives later only reaches memory.
func (c *capture) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.spill != nil {
		c.spill.Close()
		c.spill = nil
	}
}

// handOver gives everything so far to w, which gets the rest as it comes. The spill
// file goes: it would keep raw output in reach of the session, and w holds it now.
func (c *capture) handOver(w io.Writer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := c.spillPath
	if c.spill != nil {
		c.spill.Close()
		c.spill = nil
	}
	c.spillPath = ""
	if f, err := os.Open(path); err == nil {
		_, _ = io.Copy(w, f)
		f.Close()
	} else {
		_, _ = w.Write(c.head)
		if c.total > int64(c.limit) {
			_, _ = io.WriteString(w, c.marker(c.total-int64(len(c.head))-int64(len(c.tail))))
		}
		_, _ = w.Write(c.tail)
	}
	if path != "" {
		_ = os.Remove(path)
	}
	c.head, c.tail, c.to = nil, nil, w
}

// outputSnapshot is the output so far, as the model sees it.
type outputSnapshot struct {
	text  string
	total int64
	file  string // the full copy, if there is one
}

func (c *capture) snapshot() outputSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := outputSnapshot{total: c.total, file: c.spillPath}
	if c.total <= int64(c.limit) {
		snap.text = strings.ToValidUTF8(string(c.head)+string(c.tail), "\uFFFD")
		return snap
	}
	tail := c.tail
	if half := c.limit / 2; len(tail) > half {
		tail = tail[len(tail)-half:]
	}
	head := cutRune(string(c.head))
	rest := skipRune(string(tail))
	omitted := c.total - int64(len(head)) - int64(len(rest))
	snap.text = strings.ToValidUTF8(head+c.marker(omitted)+rest, "\uFFFD")
	return snap
}

func (c *capture) marker(omitted int64) string {
	where := "not saved"
	if c.spillPath != "" {
		where = "full output in " + c.spillPath
		if c.total > maxSpillBytes {
			where = fmt.Sprintf("first %d MiB in %s", maxSpillBytes>>20, c.spillPath)
		}
	}
	return fmt.Sprintf("\n[... %s omitted, %s ...]\n", plural(omitted, "byte"), where)
}

// Clip fits a tool's text to a result as a command's output is: the start and end
// stay, and the whole of it goes to a file in dir, if there is a dir. total is its
// length, and file is where it went.
func Clip(text, dir string) (kept string, total int64, file string) {
	c := newCapture(maxBashOutput, dir)
	_, _ = c.Write([]byte(text))
	c.close()
	snap := c.snapshot()
	return snap.text, snap.total, snap.file
}

// cutRune drops a rune split by a cut at the end of s.
func cutRune(s string) string {
	for i := len(s) - 1; i >= 0 && i >= len(s)-utf8.UTFMax; i-- {
		if !utf8.RuneStart(s[i]) {
			continue
		}
		if !utf8.ValidString(s[i:]) {
			return s[:i]
		}
		break
	}
	return s
}

// skipRune drops a rune split by a cut at the start of s.
func skipRune(s string) string {
	for i := 0; i < len(s) && i < utf8.UTFMax; i++ {
		if utf8.RuneStart(s[i]) {
			return s[i:]
		}
	}
	return s
}
