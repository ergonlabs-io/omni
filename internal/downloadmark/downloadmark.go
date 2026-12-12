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
	"syscall"
)

// Names are the extended attributes that mark a download.
var Names = []string{"com.apple.quarantine", "user.xdg.origin.url", "user.xdg.referrer.url"}

// Mark is one of a file's download marks, with its value, to carry to another file.
type Mark struct {
	Name  string
	Value []byte
}

// File says whether an open file carries a download mark. A file system that keeps
// no extended attributes has none.
func File(f *os.File) (bool, error) {
	for _, name := range Names {
		has, err := has(f, name)
		if err != nil || has {
			return has, err
		}
	}
	return false, nil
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
		return false, &fs.PathError{Op: "open", Path: path, Err: errNotRegular}
	}
	return File(f)
}

var errNotRegular = errors.New("not a regular file")
