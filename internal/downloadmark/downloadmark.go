// Package downloadmark reads the marks a browser or a mail client leaves on a file
// it saved: macOS's quarantine attribute, and the origin freedesktop browsers record.
// A file with one came from outside, whatever its type, so what it says is untrusted
// content however it reaches a model.
//
// Each question is asked of a file already open, so the answer is about the file that
// was read, not about whatever its name leads to by the time it is asked.
package downloadmark

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

// Names are the extended attributes that mark a download.
var Names = []string{"com.apple.quarantine", "user.xdg.origin.url", "user.xdg.referrer.url"}

// Mark is one of a file's download marks, with its value, to carry to another file.
type Mark struct {
	Name  string
	Value []byte
}

// quarantine is macOS's mark. Its value is flags;time;agent;id, with flags in hex.
const quarantine = "com.apple.quarantine"

// QuarantineFlags switches how macOS's mark is read. Off, any quarantine mark counts,
// which is safe but also counts a file that a sandboxed app such as TextEdit or
// Numbers saved, as macOS marks those too. On, only a mark whose flags have the
// download bit counts, or one whose flags can't be read. It stays off until real
// marks from a browser and from a sandboxed app have confirmed that bit.
var QuarantineFlags = false

// downloadBit is the quarantine flag macOS sets on what a browser, a mail client or
// AirDrop saved, as opposed to a file a sandboxed app made itself.
const downloadBit = 0x0001

// File says whether an open file carries a download mark. A file system that keeps
// no extended attributes has none.
func File(f *os.File) (bool, error) {
	if err := failing.Load(); err != nil {
		return false, *err
	}
	for _, name := range Names {
		if name == quarantine && QuarantineFlags {
			v, err := get(f, name)
			if err != nil {
				if absent(err) {
					continue
				}
				return false, err
			}
			if QuarantineDownloaded(v) {
				return true, nil
			}
			continue
		}
		has, err := has(f, name)
		if err != nil || has {
			return has, err
		}
	}
	return false, nil
}

// QuarantineDownloaded reads a quarantine mark's value by its flags: the download bit
// set, or flags that can't be read, counts as downloaded.
func QuarantineDownloaded(value []byte) bool {
	field, _, _ := strings.Cut(string(value), ";")
	flags, err := strconv.ParseUint(field, 16, 32)
	if err != nil || field == "" {
		return true
	}
	return flags&downloadBit != 0
}

// Read is the download marks an open file carries, for Write to put on the file that
// replaces it. One that can't be read is left out.
func Read(f *os.File) []Mark {
	var out []Mark
	for _, name := range Names {
		if v, err := get(f, name); err == nil {
			out = append(out, Mark{Name: name, Value: v})
		}
	}
	return out
}

// Write puts marks on an open file.
func Write(f *os.File, marks []Mark) error {
	for _, m := range marks {
		if err := set(f, m.Name, m.Value); err != nil {
			return fmt.Errorf("keep %s's download mark: %w", f.Name(), err)
		}
	}
	return nil
}

// Path opens path, which must lead to a regular file, and says whether that file
// carries a download mark. Open without blocking, and checked as opened, so a FIFO or
// a device at the name is no file and doesn't hang the caller.
func Path(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, &fs.PathError{Op: "open", Path: path, Err: ErrNotRegular}
	}
	return File(f)
}

// failing, when set, is the error every File answers with, for tests of what a caller
// does when a mark can't be read.
var failing atomic.Pointer[error]

// FailForTest makes every File fail with err until the returned function is called.
// It is for tests in other packages, which can't make a file system fail on cue.
func FailForTest(err error) (restore func()) {
	failing.Store(&err)
	return func() { failing.Store(nil) }
}

// ErrNotRegular is Path's error for something that isn't a regular file.
var ErrNotRegular = errors.New("not a regular file")
