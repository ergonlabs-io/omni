package tools

import (
	"bytes"
	"fmt"
	"hash"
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
//
// With a redactor, output goes through it a line at a time on the way in, so that
// everything from here on is the same redacted text: the two ends, the file, the
// counts, and any cut made between them, none of which can leave half a secret.
type capture struct {
	limit  int // bytes kept in memory, half at each end
	dir    string
	redact *redactor // nil keeps text as it comes
	sum    hash.Hash // nil keeps none, and otherwise it is of all of the output

	mu        sync.Mutex
	partial   []byte // a line with no end yet, which is raw
	changed   bool   // the redactor has taken something out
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
	switch {
	case c.to != nil:
		return c.to.Write(p)
	case c.redact == nil:
		c.keep(p)
		return len(p), nil
	case c.closed:
		// Whatever has outlasted the command gets its pipe read, and no more: the
		// start of this may be the end of a line that close already let go.
		return len(p), nil
	}
	var lines bytes.Buffer
	rest := p
	for {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			break
		}
		c.partial = append(c.partial, rest[:i+1]...)
		rest = rest[i+1:]
		lines.WriteString(c.line(len(c.partial)))
	}
	c.partial = append(c.partial, rest...)
	if len(c.partial) >= maxTaskLine {
		lines.WriteString(c.line(lineCut(c.partial)))
	}
	c.keep(lines.Bytes())
	return len(p), nil
}

// line redacts the first n bytes of what is held. The caller has the lock.
func (c *capture) line(n int) string {
	raw := string(c.partial[:n])
	c.partial = append(c.partial[:0], c.partial[n:]...)
	line := c.redact.line(raw)
	c.changed = c.changed || line != raw
	return line
}

// keep takes text that needs nothing more done to it. The caller has the lock.
func (c *capture) keep(p []byte) {
	if len(p) == 0 {
		return
	}
	c.total += int64(len(p))
	if c.sum != nil {
		c.sum.Write(p)
	}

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

// close ends the spill, and lets go of a last line with no end. Output that arrives
// later only reaches memory, or goes nowhere if it would need redacting.
func (c *capture) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.redact != nil && len(c.partial) > 0 {
		c.keep([]byte(c.line(len(c.partial))))
	}
	c.closed = true
	if c.spill != nil {
		c.spill.Close()
		c.spill = nil
	}
}

// cutOff lets go of a last line without keeping it, for a command that was stopped.
// A kill can land in the middle of a secret, and too little of one to match anything
// is still some of it.
func (c *capture) cutOff() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.partial = nil
}

// handOver gives everything so far to l, which gets the rest as it comes. The spill
// file goes, as l holds it now.
func (c *capture) handOver(l *outputLog) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := c.spillPath
	if c.spill != nil {
		c.spill.Close()
		c.spill = nil
	}
	c.spillPath = ""
	if f, err := os.Open(path); err == nil {
		l.takeOver(f, c.redact, c.partial)
		f.Close()
	} else {
		var middle string
		if c.total > int64(c.limit) {
			middle = c.marker(c.total - int64(len(c.head)) - int64(len(c.tail)))
		}
		l.takeOver(io.MultiReader(bytes.NewReader(c.head), strings.NewReader(middle), bytes.NewReader(c.tail)), c.redact, c.partial)
	}
	if path != "" {
		_ = os.Remove(path)
	}
	c.head, c.tail, c.partial, c.to = nil, nil, nil, l
}

// outputSnapshot is the output so far, as the model sees it.
type outputSnapshot struct {
	text    string
	total   int64
	file    string // the full copy, if there is one
	changed bool   // the redactor took something out, of this or of the file
}

func (c *capture) snapshot() outputSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := outputSnapshot{total: c.total, file: c.spillPath, changed: c.changed}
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

// Clip fits a tool's text to a result as a command's output is: it is redacted, the
// start and end stay, and the whole of it goes to a file in dir, if there is a dir.
// total is its length, file is where it went, and changed says something was taken out.
func Clip(text, dir string, known *Secrets) (kept string, total int64, file string, changed bool) {
	c := newCapture(maxBashOutput, dir)
	c.redact = known.output()
	_, _ = c.Write([]byte(text))
	c.close()
	snap := c.snapshot()
	return snap.text, snap.total, snap.file, snap.changed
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
