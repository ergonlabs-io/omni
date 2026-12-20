package trash

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// On macOS a program without Full Disk Access can't open ~/.Trash as a folder: the
// system answers EPERM, so the app, started from Finder, could neither delete to the
// Trash nor put back what a turn made. The system's own Trash call works for any
// program, and a file whose place in the Trash is known can still be looked at and
// moved out by that path. So on macOS a file goes through /usr/bin/trash, which is
// NSFileManager's trashItemAtURL, present from macOS 15. omni's releases are built
// without cgo, so calling NSFileManager directly isn't an option. An older macOS
// without the program uses the folder as before, which works with Full Disk Access.
//
// The program takes a path, and the daemon mustn't give it one a sandboxed command
// can still change: swapping a folder on the way for a link would trash some other
// file. So the file is first moved, by its name in the folder held open, into a
// staging folder of the daemon's own (in omni's home, which no session can see), and
// the program is given that path. The program's output says where the file went;
// that is believed only once the file there is the same file, by device and inode.

// systemProgram is macOS's command line front to NSFileManager's trashItemAtURL.
const systemProgram = "/usr/bin/trash"

// systemTimeout bounds one call of the program.
const systemTimeout = 2 * time.Minute

// system is a Trash the system keeps, reached through its program.
type system struct {
	program string
	staging string // the daemon's own folder, for a file on its way
	home    string
}

// System is the person's Trash as the system keeps it: on macOS through the system's
// own Trash call, so that it works without Full Disk Access, with staging as the
// daemon's folder for files on their way there. Elsewhere, or on a macOS without the
// program, it is ForHome. So is a home that isn't the account's own, as a test's
// scratch home is: the system's Trash is the account's whatever HOME says, and a
// daemon told to keep house elsewhere mustn't fill the person's.
func System(home, staging string) *Trash {
	t := ForHome(home)
	if runtime.GOOS != "darwin" || !accountHome(home) {
		return t
	}
	if info, err := os.Stat(systemProgram); err != nil || !info.Mode().IsRegular() {
		return t
	}
	t.sys = &system{program: systemProgram, staging: filepath.Clean(staging), home: home}
	return t
}

// accountHome says home is the home the system has for this account.
func accountHome(home string) bool {
	u, err := user.Current()
	if err != nil || u.HomeDir == "" {
		return false
	}
	a, aerr := filepath.EvalSymlinks(u.HomeDir)
	b, berr := filepath.EvalSymlinks(home)
	return aerr == nil && berr == nil && a == b
}

// moveSystem is Move through the system's Trash.
func (t *Trash) moveSystem(dir *os.File, name string, want *File) (Item, error) {
	stage, at, err := t.sys.stage()
	if err != nil {
		return Item{}, t.unusable(err)
	}
	defer t.sys.unstage(stage)
	if err := moveIn(dir, name, stage, name, want); err != nil {
		return Item{}, t.err(name, err)
	}
	// Held open while the program moves it, so that its number can't be handed to
	// another file before the place the program names is looked at (pinnedAs).
	fd, staged, _, err := pin(int(stage.Fd()), name)
	if err != nil {
		return Item{}, t.back(stage, at, name, dir, err)
	}
	defer unpin(fd)
	src := filepath.Join(at, name)
	out, runErr := t.sys.run(src)
	// Whatever the program said, the file is either still here or it went.
	var still unix.Stat_t
	if err := unix.Fstatat(int(stage.Fd()), name, &still, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		if runErr == nil {
			runErr = errors.New("the system left it where it was")
		}
		return Item{}, t.back(stage, at, name, dir, runErr)
	}
	it := Item{name: name, system: true, file: staged}
	if dest := movedTo(out, src); dest != "" {
		// As it is there, which is what a put back will find.
		if got, kind, err := Look(unix.AT_FDCWD, dest); err == nil && (kind == unix.S_IFREG || kind == unix.S_IFLNK) && staged.pinnedAs(got) {
			it.Path, it.file = dest, got
		}
	}
	return it, nil
}

// back puts a file that didn't go to the Trash back where it was. If even that
// fails, the error says where it is.
func (t *Trash) back(stage *os.File, at, name string, dir *os.File, why error) error {
	if err := moveIn(stage, name, dir, name, nil); err != nil {
		return fmt.Errorf("couldn't move %s to the Trash (%v), nor back to its folder (%v): it is in %s", name, why, err, filepath.Join(at, name))
	}
	return t.err(name, why)
}

// stage makes a new folder of its own in the staging folder, for one file. Both are
// made only the daemon's user's, and opened without following a link.
func (s *system) stage() (*os.File, string, error) {
	if err := os.MkdirAll(filepath.Dir(s.staging), 0o700); err != nil {
		return nil, "", err
	}
	top, err := openDir(-1, s.staging, s.staging)
	if err != nil {
		return nil, "", err
	}
	defer top.Close()
	var unique [8]byte
	if _, err := rand.Read(unique[:]); err != nil {
		return nil, "", err
	}
	sub := hex.EncodeToString(unique[:])
	at := filepath.Join(s.staging, sub)
	if err := unix.Mkdirat(int(top.Fd()), sub, 0o700); err != nil {
		return nil, "", err
	}
	f, err := openDir(int(top.Fd()), sub, at)
	if err != nil {
		return nil, "", err
	}
	return f, at, nil
}

// unstage removes a staging folder, once it is empty: one still holding a file
// that couldn't go anywhere stays, for Sweep.
func (s *system) unstage(stage *os.File) {
	path := stage.Name()
	stage.Close()
	_ = unix.Rmdir(path)
}

// run calls the program on one path, with nothing of the daemon's environment.
func (s *system) run(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), systemTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.program, "-v", "-s", path)
	cmd.Env = []string{"HOME=" + s.home, "PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.Dir = "/"
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			return out.String(), fmt.Errorf("%s: %w", msg, err)
		}
		return out.String(), err
	}
	return out.String(), nil
}

// movedTo reads where the program says it put src: it prints
// `# Moved "<src>" to "<dest>"`. Anything else is no answer. A name can hold a line
// break, so the destination runs to the last quote of the output; what it says is
// believed only once the file there is the one that went (pinnedAs), which is what
// proves it, not how it was read.
func movedTo(out, src string) string {
	prefix := `# Moved "` + src + `" to "`
	i := strings.Index(out, prefix)
	if i < 0 {
		return ""
	}
	rest := strings.TrimRight(out[i+len(prefix):], "\n")
	if !strings.HasSuffix(rest, `"`) {
		return ""
	}
	dest := strings.TrimSuffix(rest, `"`)
	// The program moves one path a call, so a second line that isn't part of a name
	// is another message: no answer.
	if strings.Count(dest, "\n") != strings.Count(filepath.Base(src), "\n") || !filepath.IsAbs(dest) {
		return ""
	}
	return dest
}

// sameFile says path is the item, as a file or a link (see File.Same).
func sameFile(path string, it Item) bool {
	got, kind, err := Look(unix.AT_FDCWD, path)
	return err == nil && (kind == unix.S_IFREG || kind == unix.S_IFLNK) && it.file.Same(got)
}

// restoreSystem moves an item back out of the system's Trash, by the path it has
// there, as long as that is still the same file. The Trash is on the sandbox's
// floor, so only the person could have changed it.
func (t *Trash) restoreSystem(it Item, dir *os.File, name string) error {
	if it.Path == "" {
		return fmt.Errorf("couldn't take %s out of the Trash: omni doesn't know where in the Trash it is", name)
	}
	if !sameFile(it.Path, it) {
		return fmt.Errorf("couldn't take %s out of the Trash: %s isn't the file omni put there", name, it.Path)
	}
	err := restoreRename(unix.AT_FDCWD, it.Path, int(dir.Fd()), name)
	switch {
	case errors.Is(err, unix.EEXIST):
		return t.err(name, os.ErrExist)
	case errors.Is(err, unix.EXDEV):
		// The folder is on another disk than the Trash: it is copied back, and only
		// then taken out of the Trash. Both work by the path, which needs no Full Disk
		// Access, where the Trash's folder would.
		if err := copyIn(unix.AT_FDCWD, it.Path, dir, name, nil); err != nil {
			if errors.Is(err, os.ErrExist) {
				return t.err(name, os.ErrExist)
			}
			return fmt.Errorf("couldn't take %s out of the Trash, at %s: %w", name, it.Path, err)
		}
		return unix.Unlinkat(unix.AT_FDCWD, it.Path, 0)
	}
	return err
}

// restoreRename is renameExcl, but for tests of a Trash on another disk.
var restoreRename = renameExcl

// staleAfter is how old a staging folder must be before Sweep takes it for one a
// daemon left behind, rather than one a Move is using now.
const staleAfter = 10 * time.Minute

// Sweep sends to the Trash what a daemon that stopped part way through a Move left
// in the staging folder. Those files were on their way to the Trash, and the
// session's checkpoint holds them, so the Trash is where they belong. What can't go
// is named in the error and left where it is.
func (t *Trash) Sweep() error {
	if t.sys == nil {
		return nil
	}
	top, err := os.Open(t.sys.staging)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	subs, err := top.Readdir(-1)
	top.Close()
	if err != nil {
		return err
	}
	var failed []error
	for _, sub := range subs {
		if !sub.IsDir() || time.Since(sub.ModTime()) < staleAfter {
			continue
		}
		at := filepath.Join(t.sys.staging, sub.Name())
		names, err := os.ReadDir(at)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		for _, n := range names {
			if _, err := t.sys.run(filepath.Join(at, n.Name())); err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", filepath.Join(at, n.Name()), err))
			}
		}
		_ = unix.Rmdir(at)
	}
	return errors.Join(failed...)
}
