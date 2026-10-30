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

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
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

// resolve turns a path from the model into a real path inside the workspace,
// and the path relative to it. The tool runs in the daemon, outside any
// sandbox, so this check is what confines it.
func resolve(root, workdir, path string) (abs, rel string, f *Failure) {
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
	rel, err = filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fail(CodeOutsideWorkspace, path, "path is outside the workspace")
	}
	if rel == "." {
		return "", "", fail(CodeNotRegular, path, "path is the workspace itself")
	}
	return abs, rel, nil
}

// checkAccess asks the session's sandbox about every path a commit would touch.
// This runs in the daemon, so the sandbox can't refuse it any other way.
func checkAccess(sb tools.Sandbox, changes []*change) *Failure {
	for _, c := range changes {
		for _, p := range []string{c.abs, c.from} {
			if p == "" {
				continue
			}
			if err := sb.CheckWrite(p); err != nil {
				return fail(CodeDenied, c.rel, "%v", err)
			}
		}
	}
	return nil
}

// snapshot is a file as read. exists is false for a path with no file.
type snapshot struct {
	exists bool
	data   []byte
	hash   string
	info   fs.FileInfo
}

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
	if info.Size() > maxFileSize {
		return snapshot{}, fail(CodeTooLarge, rel, "file is %d bytes; the limit is %d", info.Size(), maxFileSize)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFileSize+1))
	if err != nil {
		return snapshot{}, fail(CodeBadPath, rel, "cannot read: %v", err)
	}
	if len(data) > maxFileSize {
		return snapshot{}, fail(CodeTooLarge, rel, "file is over the %d byte limit", maxFileSize)
	}
	return snapshot{exists: true, data: data, hash: Hash(data), info: info}, nil
}

// change is one file's part of a verified edit. new is computed once, before
// commit, and commit writes exactly that.
type change struct {
	rel, abs      string // where the result lands
	from          string // the source of a move, if any
	old           snapshot
	deleted       bool
	new           []byte
	newHash       string
	splices       []splice
	tmp           string
	madeDirs      []string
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

// fileOps are the steps of a commit that tests need to fail on demand.
type fileOps struct {
	rename func(from, to string) error
	remove func(path string) error
}

// commit makes every change or none. It rechecks each file against what was
// verified, stages every result beside its target so that a full disk is met
// before anything moves, then renames them into place. A failure part way
// through restores what was already published.
func commit(changes []*change, ops fileOps) *Failure {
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
		if c.deleted {
			continue
		}
		if err := stage(c); err != nil {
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
func stage(c *change) error {
	dir := filepath.Dir(c.abs)
	made, err := mkdirs(dir)
	c.madeDirs = made
	if err != nil {
		return err
	}
	perm := fs.FileMode(0o666) // the umask applies to a new file
	if c.old.exists {
		perm = 0o600
	}
	tmp, err := writeTemp(dir, c.new, perm)
	if err != nil {
		return err
	}
	c.tmp = tmp
	if c.old.exists {
		return copyAttrs(tmp, c.old.info)
	}
	return nil
}

func publish(c *change, ops fileOps) error {
	if c.deleted {
		if err := ops.remove(c.abs); err != nil {
			return err
		}
		c.published = true
		return nil
	}
	if err := ops.rename(c.tmp, c.abs); err != nil {
		return err
	}
	c.tmp = ""
	c.published = true
	if c.from != "" {
		return ops.remove(c.from)
	}
	return nil
}

// restore undoes a change, whether or not it was fully published.
func restore(c *change, ops fileOps) error {
	if !c.published {
		return nil
	}
	if c.from != "" { // the source may or may not be gone yet
		if _, err := os.Lstat(c.from); errors.Is(err, fs.ErrNotExist) {
			if err := putBack(c.from, c.old, ops); err != nil {
				return err
			}
		}
		return ops.remove(c.abs)
	}
	if c.old.exists {
		return putBack(c.abs, c.old, ops)
	}
	return ops.remove(c.abs)
}

func putBack(path string, old snapshot, ops fileOps) error {
	tmp, err := writeTemp(filepath.Dir(path), old.data, 0o600)
	if err != nil {
		return err
	}
	if err := copyAttrs(tmp, old.info); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := ops.rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// cleanup removes what stage left behind, directories included. It runs after
// a failure only: a directory stage made holds a published file otherwise.
func cleanup(changes []*change) {
	for _, c := range changes {
		if c.tmp != "" {
			os.Remove(c.tmp)
			c.tmp = ""
		}
		for i := len(c.madeDirs) - 1; i >= 0; i-- {
			os.Remove(c.madeDirs[i]) // fails, as it should, if something is in it
		}
	}
}

// mkdirs creates dir and any missing parents, returning those it made, outermost first.
func mkdirs(dir string) ([]string, error) {
	var missing []string
	for p := dir; ; p = filepath.Dir(p) {
		if _, err := os.Stat(p); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		missing = append([]string{p}, missing...)
		if filepath.Dir(p) == p {
			break
		}
	}
	var made []string
	for _, p := range missing {
		if err := os.Mkdir(p, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
			return made, err
		}
		made = append(made, p)
	}
	return made, nil
}

// writeTemp writes data, durably, to a new file in dir and returns its path.
func writeTemp(dir string, data []byte, perm fs.FileMode) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	path := filepath.Join(dir, ".omni-edit-"+hex.EncodeToString(suffix[:]))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(file, bytes.NewReader(data))
	if err == nil {
		err = file.Sync()
	}
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

// copyAttrs gives path the mode of the file it replaces, and its owner where
// the process may. Extended attributes aren't carried over.
func copyAttrs(path string, info fs.FileInfo) error {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = os.Chown(path, int(st.Uid), int(st.Gid)) // needs privilege to change the owner
	}
	return os.Chmod(path, info.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))
}

// syncDir makes a rename durable. A failure here can't undo the edit, and not
// every filesystem supports it, so it isn't reported.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}
