package edit

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// maxFileSize caps what an edit loads into memory.
const maxFileSize = 64 << 20

var (
	errDangling  = errors.New("dangling symlink")
	errNoSandbox = errors.New("edit: this session has no sandbox, so nothing can be written")
)

// realPath resolves symlinks in p. Components that don't exist yet are kept
// as they are, so the result is where a new file would land. A dangling
// symlink is an error, because writing through it lands somewhere the path
// doesn't show.
func realPath(p string) (string, error) {
	p = filepath.Clean(p)
	r, err := filepath.EvalSymlinks(p)
	if err == nil {
		return r, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if info, lerr := os.Lstat(p); lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
		return "", errDangling
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p, nil
	}
	rp, err := realPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(rp, filepath.Base(p)), nil
}

// resolve turns a path from the model into a real path, and the name to report
// it by: relative to the workspace if it is inside. The tool runs in the daemon,
// outside any sandbox, so the session's sandbox is asked here, before anything is
// read. commit asks again, for the directory it really writes to.
func resolve(sb tools.Sandbox, root, workdir, path string) (abs, rel string, f *Failure) {
	if path == "" {
		return "", "", fail(CodeBadPath, path, "empty path")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return "", "", fail(CodeBadPath, "", "path contains a NUL byte")
	}
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, workdir, p)
	}
	abs, err := realPath(p)
	if errors.Is(err, errDangling) {
		return "", "", fail(CodeBadPath, path, "path is a dangling symlink")
	}
	if err != nil {
		return "", "", fail(CodeBadPath, path, "cannot resolve path: %v", err)
	}
	return checkResolved(sb, root, path, abs)
}

// resolveName is resolve for a call that acts on the name itself, as the trash
// tool does: the folders above it are resolved, and the last name isn't, so a link
// is the link and not what it leads to. Its own place is what the sandbox is asked
// about.
func resolveName(sb tools.Sandbox, root, path string) (abs, rel string, f *Failure) {
	if path == "" {
		return "", "", fail(CodeBadPath, path, "empty path")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return "", "", fail(CodeBadPath, "", "path contains a NUL byte")
	}
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	p = filepath.Clean(p)
	name := filepath.Base(p)
	if name == string(filepath.Separator) || name == "." || name == ".." {
		return "", "", fail(CodeBadPath, path, "path names no file or folder")
	}
	dir, err := realPath(filepath.Dir(p))
	if errors.Is(err, errDangling) {
		return "", "", fail(CodeBadPath, path, "a folder on the path is a dangling symlink")
	}
	if err != nil {
		return "", "", fail(CodeBadPath, path, "cannot resolve path: %v", err)
	}
	return checkResolved(sb, root, path, filepath.Join(dir, name))
}

// checkResolved asks the sandbox about a resolved path, and names it relative to
// the workspace when it is inside.
func checkResolved(sb tools.Sandbox, root, path, abs string) (_, rel string, f *Failure) {
	rel, err := filepath.Rel(root, abs)
	outside := err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
	if err := sb.CheckWrite(abs); err != nil {
		if outside {
			return "", "", fail(CodeOutsideWorkspace, path, "%v", err)
		}
		return "", "", fail(CodeDenied, rel, "%v", err)
	}
	if outside {
		return abs, abs, nil
	}
	if rel == "." {
		return "", "", fail(CodeNotRegular, path, "path is the workspace itself")
	}
	return abs, rel, nil
}

// pin opens a directory for a file about to be written in it, and proves that
// the handle is what the sandbox allows. From here on the commit works by single
// names relative to the handle, so swapping a directory on the way to it for a
// symlink changes nothing: no path is looked up again. name is the file in the
// directory open opens.
func pin(sb tools.Sandbox, name string, open func() (*os.Root, error)) (*os.Root, error) {
	root, err := open()
	if err != nil {
		return nil, err
	}
	err = verifyPin(sb, root, name)
	if err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

// verifyPin asks the sandbox about the directory in hand, by where the system
// says the open directory is. A check of the path it was opened by, however
// often repeated, can be passed by a command that flips a link under it between
// the open and each look.
func verifyPin(sb tools.Sandbox, root *os.Root, name string) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	at, err := tools.OpenedPath(dir)
	if err != nil {
		return err
	}
	return sb.CheckWrite(filepath.Join(at, name))
}

func pinParent(sb tools.Sandbox, path string) (*os.Root, error) {
	dir := filepath.Dir(path)
	return pin(sb, filepath.Base(path), func() (*os.Root, error) { return os.OpenRoot(dir) })
}

// snapshot is a file as read. exists is false for a path with no file. marks are
// its download marks, if it has any, as read from the file that was read.
type snapshot struct {
	exists bool
	data   []byte
	hash   string
	info   fs.FileInfo
	marks  []downloadmark.Mark
	at     string // where the system says the file read is
}

// downloaded says the file carried a download mark when it was read.
func (s snapshot) downloaded() bool { return len(s.marks) > 0 }

// readSnapshot reads a regular file. O_NONBLOCK, with the type checked on the
// open descriptor, keeps a FIFO at the path from hanging the session.
func readSnapshot(abs, rel string) (snapshot, *Failure) {
	file, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return snapshot{}, nil
	}
	if err != nil {
		return snapshot{}, fail(CodeBadPath, rel, "cannot open: %v", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return snapshot{}, fail(CodeBadPath, rel, "cannot stat: %v", err)
	}
	if !info.Mode().IsRegular() {
		return snapshot{}, fail(CodeNotRegular, rel, "not a regular file")
	}
	at, err := tools.OpenedPath(file)
	if err != nil {
		return snapshot{}, fail(CodeBadPath, rel, "cannot tell where it is: %v", err)
	}
	if info.Size() > maxFileSize {
		return snapshot{}, fail(CodeTooLarge, rel, "file is %d bytes; the limit is %d", info.Size(), maxFileSize)
	}
	var marks []downloadmark.Mark
	if marked, err := downloadmark.File(file); err != nil {
		return snapshot{}, fail(CodeBadPath, rel, "cannot tell whether it was downloaded: %v", err)
	} else if marked {
		if marks = downloadmark.Read(file); len(marks) == 0 {
			return snapshot{}, fail(CodeBadPath, rel, "cannot read its download mark")
		}
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFileSize+1))
	if err != nil {
		return snapshot{}, fail(CodeBadPath, rel, "cannot read: %v", err)
	}
	if len(data) > maxFileSize {
		return snapshot{}, fail(CodeTooLarge, rel, "file is over the %d byte limit", maxFileSize)
	}
	return snapshot{exists: true, data: data, hash: Hash(data), info: info, marks: marks, at: at}, nil
}

// change is one file's part of a verified edit. new is computed once, before
// commit, and commit writes exactly that.
type change struct {
	rel, abs      string // where the result lands
	from          string // the source of a move, if any
	old           snapshot
	deleted       bool
	quoted        bool // let through on its quote of a file that wasn't read
	new           []byte
	newHash       string
	splices       []splice
	dir           *os.Root // pinned parent of abs, once commit has it
	fromDir       *os.Root // pinned parent of from
	tmp           string   // name in dir
	madeDirs      []string
	trashed       *trash.Item // where a deleted file went
	published     bool
	restoreFailed error
}

// source is the path the old content came from.
func (c *change) source() string {
	if c.from != "" {
		return c.from
	}
	return c.abs
}

func (c *change) changeKind() event.ChangeKind {
	switch {
	case c.deleted:
		return event.ChangeDelete
	case c.from != "":
		return event.ChangeMove
	case !c.old.exists:
		return event.ChangeAdd
	}
	return event.ChangeModify
}

// fileOps are the steps of a commit that tests need to fail on demand. Names
// are single path elements in dir.
type fileOps struct {
	rename func(dir *os.Root, from, to string) error
	remove func(dir *os.Root, name string) error
	// trash moves a deleted file to the person's Trash, and untrash takes it back
	// out. Without them a delete removes.
	trash   func(dir *os.Root, name, abs string) (*trash.Item, error)
	untrash func(dir *os.Root, it *trash.Item, name string) error
}

// commit makes every change or none. It rechecks each file against what was
// verified, stages every result beside its target so that a full disk is met
// before anything moves, then renames them into place. A failure part way
// through restores what was already published.
func commit(sb tools.Sandbox, changes []*change, ops fileOps) *Failure {
	defer func() {
		for _, c := range changes {
			for _, dir := range []*os.Root{c.dir, c.fromDir} {
				if dir != nil {
					dir.Close()
				}
			}
		}
	}()
	for _, c := range changes {
		cur, f := readSnapshot(c.source(), c.rel)
		if f != nil {
			return f
		}
		if cur.exists != c.old.exists || cur.hash != c.old.hash {
			return fail(CodeStale, c.rel, "file changed while the edit was being verified; nothing was applied").
				hint("Read the file again and redo the edit.")
		}
		if c.from != "" {
			if dest, f := readSnapshot(c.abs, c.rel); f != nil {
				return f
			} else if dest.exists {
				return fail(CodeFileExists, c.rel, "move destination appeared while the edit was being verified")
			}
		}
	}

	for _, c := range changes {
		var err error
		if c.from != "" {
			c.fromDir, err = pinParent(sb, c.from)
		}
		if err == nil && c.deleted {
			c.dir, err = pinParent(sb, c.abs)
		} else if err == nil {
			err = stage(sb, c)
		}
		if err != nil {
			cleanup(changes)
			return fail(CodeWriteFailed, c.rel, "nothing was applied: %v", err)
		}
	}

	for i, c := range changes {
		if err := publish(c, ops); err != nil {
			f := fail(CodeWriteFailed, c.rel, "nothing was applied: %v", err)
			for j := i; j >= 0; j-- {
				if changes[j].published || j == i {
					changes[j].restoreFailed = restore(changes[j], ops)
				}
			}
			cleanup(changes)
			for _, u := range changes[:i+1] {
				if u.restoreFailed != nil {
					f.Code = CodePartialApply
					f.Message = fmt.Sprintf("write failed (%v) and %s could not be restored: %v", err, u.rel, u.restoreFailed)
					f.Path = u.rel
					f.Hint = "Check the files listed before editing further."
					break
				}
			}
			return f
		}
	}

	synced := map[string]bool{}
	for _, c := range changes {
		for _, p := range []string{c.abs, c.from} {
			if d := filepath.Dir(p); p != "" && !synced[d] {
				synced[d] = true
				syncDir(d)
			}
		}
	}
	return nil
}

// stage writes the new content to a temporary file beside the target, with
// the old file's mode and owner.
func stage(sb tools.Sandbox, c *change) error {
	dir := filepath.Dir(c.abs)
	root, made, err := pinDir(sb, dir, filepath.Base(c.abs))
	c.dir, c.madeDirs = root, made
	if err != nil {
		return err
	}
	perm := fs.FileMode(0o666) // the umask applies to a new file
	var attrs fs.FileInfo
	var marks []downloadmark.Mark
	if c.old.exists {
		perm, attrs, marks = 0o600, c.old.info, c.old.marks
	}
	c.tmp, err = writeTemp(root, c.new, perm, attrs, marks)
	return err
}

// pinDir pins dir, first creating whatever is missing of it from the nearest
// directory that exists, and returns the directories it made, outermost first.
func pinDir(sb tools.Sandbox, dir, name string) (*os.Root, []string, error) {
	existing := dir
	var missing []string
	for {
		if _, err := os.Stat(existing); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		missing = append([]string{filepath.Base(existing)}, missing...)
		parent := filepath.Dir(existing)
		if parent == existing {
			return nil, nil, fmt.Errorf("no directory to start from for %s", dir)
		}
		existing = parent
	}
	if len(missing) == 0 {
		root, err := pin(sb, name, func() (*os.Root, error) { return os.OpenRoot(dir) })
		return root, nil, err
	}
	base, err := pin(sb, filepath.Join(filepath.Join(missing...), name),
		func() (*os.Root, error) { return os.OpenRoot(existing) })
	if err != nil {
		return nil, nil, err
	}
	defer base.Close()
	var made []string
	rel := ""
	for _, part := range missing {
		rel = filepath.Join(rel, part)
		if err := base.Mkdir(rel, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, made, err
		}
		made = append(made, filepath.Join(existing, rel))
	}
	root, err := pin(sb, name, func() (*os.Root, error) { return base.OpenRoot(rel) })
	return root, made, err
}

func publish(c *change, ops fileOps) error {
	if c.deleted && ops.trash != nil {
		it, err := ops.trash(c.dir, filepath.Base(c.abs), c.abs)
		if err != nil {
			return err
		}
		c.trashed, c.published = it, true
		return nil
	}
	if c.deleted {
		if err := ops.remove(c.dir, filepath.Base(c.abs)); err != nil {
			return err
		}
		c.published = true
		return nil
	}
	if err := ops.rename(c.dir, c.tmp, filepath.Base(c.abs)); err != nil {
		return err
	}
	c.tmp = ""
	c.published = true
	if c.from != "" {
		return ops.remove(c.fromDir, filepath.Base(c.from))
	}
	return nil
}

// restore undoes a change, whether or not it was fully published.
func restore(c *change, ops fileOps) error {
	if !c.published {
		return nil
	}
	if c.from != "" { // the source may or may not be gone yet
		name := filepath.Base(c.from)
		if _, err := c.fromDir.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			if err := putBack(c.fromDir, name, c.old, ops); err != nil {
				return err
			}
		}
		return ops.remove(c.dir, filepath.Base(c.abs))
	}
	if c.trashed != nil && ops.untrash != nil {
		// Back out of the Trash, so it isn't left there as well.
		if err := ops.untrash(c.dir, c.trashed, filepath.Base(c.abs)); err == nil {
			c.trashed = nil
			return nil
		}
	}
	if c.old.exists {
		return putBack(c.dir, filepath.Base(c.abs), c.old, ops)
	}
	return ops.remove(c.dir, filepath.Base(c.abs))
}

func putBack(dir *os.Root, name string, old snapshot, ops fileOps) error {
	tmp, err := writeTemp(dir, old.data, 0o600, old.info, old.marks)
	if err != nil {
		return err
	}
	if err := ops.rename(dir, tmp, name); err != nil {
		dir.Remove(tmp)
		return err
	}
	return nil
}

// cleanup removes what stage left behind, directories included. It runs after
// a failure only: a directory stage made holds a published file otherwise.
func cleanup(changes []*change) {
	for _, c := range changes {
		if c.tmp != "" {
			c.dir.Remove(c.tmp)
			c.tmp = ""
		}
		for i := len(c.madeDirs) - 1; i >= 0; i-- {
			os.Remove(c.madeDirs[i]) // fails, as it should, if something is in it
		}
	}
}

// writeTemp writes data, durably, to a new file in dir and returns its name.
// attrs, if set, gives the file the mode and owner of the one it replaces, and marks
// its download marks, so an edit doesn't make a download look like the project's own.
// They are set through the open file, so nothing can be swapped in under the name.
func writeTemp(dir *os.Root, data []byte, perm fs.FileMode, attrs fs.FileInfo, marks []downloadmark.Mark) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	name := ".omni-edit-" + hex.EncodeToString(suffix[:])
	file, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(file, bytes.NewReader(data))
	if err == nil && attrs != nil {
		err = copyAttrs(file, attrs)
	}
	if err == nil {
		err = downloadmark.Write(file, marks)
	}
	if err == nil {
		err = file.Sync()
	}
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		dir.Remove(name)
		return "", err
	}
	return name, nil
}

// copyAttrs gives file the mode of the file it replaces, and its owner where
// the process may. Extended attributes aren't carried over, but for download marks:
// see writeTemp.
func copyAttrs(file *os.File, info fs.FileInfo) error {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = file.Chown(int(st.Uid), int(st.Gid)) // needs privilege to change the owner
	}
	return file.Chmod(info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky))
}

// syncDir makes a rename durable. A failure here can't undo the edit, and not
// every filesystem supports it, so it isn't reported.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}
