package sessionlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// ErrNoBlob is a blob that isn't there, or that the session asking holds no ref to.
// The two are the same answer, so a session can't learn what another one stored.
var ErrNoBlob = errors.New("sessionlog: no such blob")

const (
	// blobRefsFile is beside a session's log, and lists the blobs the session refers
	// to, one ref a line. It goes when the session's directory goes.
	blobRefsFile = "blobs.refs"
	// blobRefsLock is what a change to a session's refs is made under. It's a file of
	// its own because Drop replaces the refs file, and a lock on the one it replaced
	// would let a Put write to a file nobody reads any more.
	blobRefsLock = "blobs.lock"
	blobPrefix   = "sha256:"
)

// Blobs is omni's one store of content by digest, shared by every session, at
// blobs/sha256/ab/abcdef… under omni's home. Content is stored once, however many
// sessions put it.
//
// A session reaches a blob only through its own refs: Get answers ErrNoBlob for a
// blob the session never put, even one another session did. A ref is written before
// its blob is put in place, and both before Put returns, so no item on a log can name
// a blob its session holds no ref to.
//
// Collect deletes the blobs no session refers to. Puts share a lock that Collect
// takes alone, so it never sees a ref missing that a Put is about to write. It reads
// the refs of every directory in the session store, a session or not, so a session
// still being made, or one whose meta won't read, keeps its blobs.
type Blobs struct {
	dir      string
	sessions string
	sync     func(*os.File) error
	now      func() time.Time
}

// NewBlobs returns the store at dir, with the sessions under sessions to refer to it.
func NewBlobs(dir, sessions string) *Blobs {
	return &Blobs{dir: dir, sessions: sessions, sync: (*os.File).Sync, now: time.Now}
}

// BlobGC is what a Collect found.
type BlobGC struct {
	Kept    int   `json:"kept"`
	Removed int   `json:"removed"`
	Bytes   int64 `json:"bytes"` // what the removed ones held
}

func parseBlobRef(ref event.BlobRef) (string, error) {
	digest, ok := strings.CutPrefix(string(ref), blobPrefix)
	if !ok || len(digest) != sha256.Size*2 || strings.ToLower(digest) != digest {
		return "", fmt.Errorf("%w: %q isn't a blob ref", ErrNoBlob, ref)
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return "", fmt.Errorf("%w: %q isn't a blob ref", ErrNoBlob, ref)
	}
	return digest, nil
}

func (b *Blobs) path(digest string) string {
	return filepath.Join(b.dir, "sha256", digest[:2], digest)
}

// lock takes the store's lock, shared or alone, waiting for it.
func (b *Blobs) lock(how int) (func(), error) {
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(filepath.Join(b.dir, "lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(fd, how)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return func() { syscall.Close(fd) }, nil
}

func (b *Blobs) sessionDir(session event.SessionID) (string, error) {
	dir, err := Dir(b.sessions, session)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: %s", ErrNotFound, session)
	}
	return dir, nil
}

// Put stores what r has for session and returns its ref.
func (b *Blobs) Put(session event.SessionID, r io.Reader) (event.BlobRef, error) {
	dir, err := b.sessionDir(session)
	if err != nil {
		return "", err
	}
	unlock, err := b.lock(syscall.LOCK_SH)
	if err != nil {
		return "", err
	}
	defer unlock()

	tmpDir := filepath.Join(b.dir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(tmpDir, "put-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // does nothing once it's renamed
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), r)
	if err == nil {
		err = b.sync(tmp)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return "", err
	}
	digest := hex.EncodeToString(h.Sum(nil))
	ref := event.BlobRef(blobPrefix + digest)

	if err := b.addRef(dir, ref); err != nil {
		return "", err
	}
	crashAt("blobs.ref")
	final := b.path(digest)
	if _, err := os.Stat(final); err == nil {
		return ref, nil // the same content, from this session or another
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return "", err
	}
	if err := syncDir(filepath.Dir(final), b.sync); err != nil {
		return "", err
	}
	return ref, nil
}

// lockRefs takes the lock a session's refs change under, waiting for it.
func lockRefs(dir string) (func(), error) {
	fd, err := syscall.Open(filepath.Join(dir, blobRefsLock), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(fd, syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return func() { syscall.Close(fd) }, nil
}

// addRef records that the session in dir refers to ref, if it doesn't already.
func (b *Blobs) addRef(dir string, ref event.BlobRef) error {
	unlock, err := lockRefs(dir)
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(dir, blobRefsFile)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if hasRef(data, ref) {
		return nil
	}
	// A line a crash cut short goes, as the Put writing it never returned.
	if len(data) > 0 && data[len(data)-1] != '\n' {
		if err := f.Truncate(int64(bytes.LastIndexByte(data, '\n') + 1)); err != nil {
			return err
		}
	}
	if _, err := f.WriteString(string(ref) + "\n"); err != nil {
		return err
	}
	if err := b.sync(f); err != nil {
		return err
	}
	return syncDir(dir, b.sync)
}

func hasRef(data []byte, ref event.BlobRef) bool {
	for line := range bytes.Lines(data) {
		field, _, _ := bytes.Cut(bytes.TrimSuffix(line, []byte("\n")), []byte(" "))
		if string(field) == string(ref) {
			return true
		}
	}
	return false
}

// Refs lists the blobs a session refers to.
func (b *Blobs) Refs(session event.SessionID) ([]event.BlobRef, error) {
	dir, err := b.sessionDir(session)
	if err != nil {
		return nil, err
	}
	return readRefs(dir)
}

func readRefs(dir string) ([]event.BlobRef, error) {
	data, err := os.ReadFile(filepath.Join(dir, blobRefsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var refs []event.BlobRef
	for line := range bytes.Lines(data) {
		if !bytes.HasSuffix(line, []byte("\n")) {
			break // cut short by a crash, and the Put never returned
		}
		// A line is a ref, then perhaps more, after a space, that a later build added:
		// what it is, say, for a retention of its own. This one reads the ref.
		field, _, _ := bytes.Cut(bytes.TrimSuffix(line, []byte("\n")), []byte(" "))
		ref := event.BlobRef(field)
		if _, err := parseBlobRef(ref); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrCorrupt, filepath.Join(dir, blobRefsFile), err)
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// Get opens a blob the session refers to. Reading it to the end checks it against
// its digest, and a blob that has changed on disk ends in ErrCorrupt.
func (b *Blobs) Get(session event.SessionID, ref event.BlobRef) (io.ReadCloser, error) {
	digest, err := parseBlobRef(ref)
	if err != nil {
		return nil, err
	}
	dir, err := b.sessionDir(session)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, blobRefsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if !hasRef(data, ref) {
		return nil, fmt.Errorf("%w: %s", ErrNoBlob, ref)
	}
	f, err := os.Open(b.path(digest))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNoBlob, ref)
	}
	if err != nil {
		return nil, err
	}
	return &checkedBlob{f: f, h: sha256.New(), want: digest}, nil
}

type checkedBlob struct {
	f    *os.File
	h    hash.Hash
	want string
}

func (c *checkedBlob) Read(p []byte) (int, error) {
	n, err := c.f.Read(p)
	c.h.Write(p[:n])
	if errors.Is(err, io.EOF) && hex.EncodeToString(c.h.Sum(nil)) != c.want {
		return n, fmt.Errorf("%w: blob %s doesn't match its digest", ErrCorrupt, c.want)
	}
	return n, err
}

func (c *checkedBlob) Close() error { return c.f.Close() }

// Drop takes the session's ref to a blob away. The blob itself goes at the next
// Collect, unless another session refers to it.
func (b *Blobs) Drop(session event.SessionID, ref event.BlobRef) error {
	dir, err := b.sessionDir(session)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, blobRefsFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	unlock, err := lockRefs(dir)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := readRefs(dir); err != nil {
		return err // damaged: it's not for a drop to decide what it meant
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var kept bytes.Buffer
	for line := range bytes.Lines(data) {
		field, _, _ := bytes.Cut(bytes.TrimSuffix(line, []byte("\n")), []byte(" "))
		if bytes.HasSuffix(line, []byte("\n")) && string(field) != string(ref) {
			kept.Write(line) // whole, with whatever a later build put after the ref
		}
	}
	tmp, err := os.CreateTemp(dir, blobRefsFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(kept.Bytes())
	if err == nil {
		err = b.sync(tmp)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(dir, b.sync)
}

// Collect deletes every blob no session refers to that is older than grace, and
// whatever a Put that died left half written. It stops at the first refs file it
// can't read, before deleting anything: a ref it can't see may be live.
func (b *Blobs) Collect(ctx context.Context, grace time.Duration) (BlobGC, error) {
	var out BlobGC
	unlock, err := b.lock(syscall.LOCK_EX)
	if err != nil {
		return out, err
	}
	defer unlock()

	live := map[string]bool{}
	dirs, err := os.ReadDir(b.sessions)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	for _, d := range dirs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if !d.IsDir() {
			continue
		}
		refs, err := readRefs(filepath.Join(b.sessions, d.Name()))
		if err != nil {
			return out, fmt.Errorf("sessionlog: collecting blobs: %w", err)
		}
		for _, ref := range refs {
			digest, _ := parseBlobRef(ref)
			live[digest] = true
		}
	}

	cutoff := b.now().Add(-grace)
	root := filepath.Join(b.dir, "sha256")
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if live[name] || filepath.Base(filepath.Dir(path)) != name[:min(2, len(name))] {
			out.Kept++
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.ModTime().Before(cutoff) {
			out.Kept++
			return nil
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		out.Removed++
		out.Bytes += info.Size()
		crashAt("blobs.removed")
		return nil
	})
	if err != nil {
		return out, err
	}
	temps, _ := filepath.Glob(filepath.Join(b.dir, "tmp", "put-*"))
	for _, t := range temps {
		if info, err := os.Stat(t); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(t)
		}
	}
	return out, nil
}
