package checkpoint

import (
	"bytes"
	"compress/zlib"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// What's on disk is an ordinary git repository in the sha256 format, so `git
// --git-dir` can read a store when something needs looking at. Writing it from
// here rather than through git is what keeps the promise in the package comment: no
// git process, no config, nothing of the repository's that could run.

// oid is the name of an object.
type oid [sha256.Size]byte

func (o oid) String() string { return hex.EncodeToString(o[:]) }

func parseOID(s string) (oid, error) {
	var o oid
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(o) {
		return o, fmt.Errorf("checkpoint: %q is not an object name", s)
	}
	copy(o[:], b)
	return o, nil
}

// The kinds of object, as git spells them.
const (
	typeBlob   = "blob"
	typeTree   = "tree"
	typeCommit = "commit"
)

// Tree entry modes. A file's mode holds its permission bits as they are, which git
// itself reads as 644 or 755 and fsck calls a warning, because a person's 0600 has to
// come back as 0600.
const (
	modeFile = 0o100000
	modeLink = 0o120000
	modeDir  = 0o040000
	modeType = 0o170000
	modePerm = 0o777
)

// entry is one name in a tree, or what a path holds. The zero entry means nothing
// is there.
type entry struct {
	mode uint32
	oid  oid
}

func (e entry) exists() bool { return e.mode != 0 }
func (e entry) isDir() bool  { return e.mode&modeType == modeDir }
func (e entry) isLink() bool { return e.mode&modeType == modeLink }

// emptyTree is a directory with nothing in it. git doesn't write these, and reads
// them, which is how an empty directory stays part of the working tree.
var emptyTree = hashObject(typeTree, nil)

func hashObject(kind string, data []byte) oid {
	h := sha256.New()
	fmt.Fprintf(h, "%s %d\x00", kind, len(data))
	h.Write(data)
	return oid(h.Sum(nil))
}

func (s *Store) objectPath(o oid) string {
	name := o.String()
	return filepath.Join(s.dir, "objects", name[:2], name[2:])
}

// location says where an object is. No pack means it is loose.
type location struct {
	pack   string
	offset int64
}

func (s *Store) has(o oid) bool {
	if _, ok := s.objects[o]; ok {
		return true
	}
	if _, err := os.Lstat(s.objectPath(o)); err != nil {
		return false
	}
	s.objects[o] = location{}
	return true
}

// put stores an object: in the batch a walk has open, or else by itself. It reaches
// its name whole, or not at all, so a process that dies here leaves a stray temporary
// file and no damaged object.
func (s *Store) put(kind string, data []byte) (oid, error) {
	o := hashObject(kind, data)
	if s.has(o) {
		return o, nil
	}
	if s.batch != nil {
		if s.batch.seen[o] {
			return o, nil
		}
		if s.batch.size > packLimit {
			if err := s.finishBatch(); err != nil {
				return o, err
			}
			s.startBatch()
		}
		return o, s.batch.add(s.packDir(), o, kind, data)
	}
	var packed bytes.Buffer
	w, err := zlib.NewWriterLevel(&packed, zlib.BestSpeed)
	if err != nil {
		return o, err
	}
	fmt.Fprintf(w, "%s %d\x00", kind, len(data))
	if _, err := w.Write(data); err != nil {
		return o, err
	}
	if err := w.Close(); err != nil {
		return o, err
	}
	if err := writeAtomic(s.objectPath(o), packed.Bytes()); err != nil {
		return o, err
	}
	s.objects[o] = location{}
	return o, nil
}

// writeAtomic writes a store file, which only this user can read. It doesn't sync.
// A checkpoint isn't the record of anything, and get checks every object it reads,
// so what a power cut damages stops a revert before it writes a thing.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var unique [8]byte
	if _, err := rand.Read(unique[:]); err != nil {
		return err
	}
	tmp := path + ".tmp" + hex.EncodeToString(unique[:])
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// get reads an object and checks it is the one that was asked for.
func (s *Store) get(o oid, kind string) ([]byte, error) {
	got, data, err := s.read(o)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: read object %s: %w", o, err)
	}
	if got != kind || hashObject(kind, data) != o {
		return nil, fmt.Errorf("checkpoint: object %s is damaged", o)
	}
	return data, nil
}

func (s *Store) read(o oid) (kind string, data []byte, err error) {
	if at, ok := s.objects[o]; ok && at.pack != "" {
		return s.readPacked(at)
	}
	f, err := os.Open(s.objectPath(o))
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	z, err := zlib.NewReader(f)
	if err != nil {
		return "", nil, err
	}
	defer z.Close()
	raw, err := io.ReadAll(z)
	if err != nil {
		return "", nil, err
	}
	header, data, ok := bytes.Cut(raw, []byte{0})
	kind, size, spaced := strings.Cut(string(header), " ")
	if !ok || !spaced || size != strconv.Itoa(len(data)) {
		return "", nil, fmt.Errorf("object %s is damaged", o)
	}
	return kind, data, nil
}

// named is a tree's entry and its name.
type named struct {
	name string
	entry
}

// treeKey is what git sorts a tree by: a directory as if its name ended in a slash.
func treeKey(n named) string {
	if n.isDir() {
		return n.name + "/"
	}
	return n.name
}

func encodeTree(entries []named) []byte {
	slices.SortFunc(entries, func(a, b named) int { return strings.Compare(treeKey(a), treeKey(b)) })
	var b bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&b, "%o %s\x00", e.mode, e.name)
		b.Write(e.oid[:])
	}
	return b.Bytes()
}

func (s *Store) readTree(o oid) ([]named, error) {
	if o == emptyTree {
		return nil, nil
	}
	data, err := s.get(o, typeTree)
	if err != nil {
		return nil, err
	}
	var out []named
	for len(data) > 0 {
		head, rest, ok := bytes.Cut(data, []byte{0})
		mode, name, spaced := strings.Cut(string(head), " ")
		if !ok || !spaced || len(rest) < len(oid{}) {
			return nil, fmt.Errorf("checkpoint: tree %s is damaged", o)
		}
		m, err := strconv.ParseUint(mode, 8, 32)
		if err != nil || name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			return nil, fmt.Errorf("checkpoint: tree %s is damaged", o)
		}
		out = append(out, named{name, entry{mode: uint32(m), oid: oid(rest[:len(oid{})])}})
		data = rest[len(oid{}):]
	}
	return out, nil
}

// change is one path that differs between two trees.
type change struct {
	path     string
	old, new entry
}

// diffTrees reports each file, link and empty directory that differs between two
// trees. Equal subtrees have equal names, so what didn't change costs nothing.
func (s *Store) diffTrees(a, b oid, prefix string, emit func(change)) error {
	if a == b {
		return nil
	}
	left, err := s.readTree(a)
	if err != nil {
		return err
	}
	right, err := s.readTree(b)
	if err != nil {
		return err
	}
	seen := map[string]entry{}
	for _, n := range left {
		seen[n.name] = n.entry
	}
	for _, n := range right {
		old := seen[n.name]
		delete(seen, n.name)
		if old != n.entry {
			if err := s.diffEntry(prefix+n.name, old, n.entry, emit); err != nil {
				return err
			}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := s.diffEntry(prefix+name, seen[name], entry{}, emit); err != nil {
			return err
		}
	}
	return nil
}

// diffEntry is one name that differs. Whichever side is a directory is opened, so
// that a file replaced by a directory names everything that came and went.
func (s *Store) diffEntry(path string, old, new entry, emit func(change)) error {
	switch {
	case old.isDir() && new.isDir():
		// A directory that stops or starts being empty is a change in itself: nothing
		// inside it will speak for it.
		if old.oid == emptyTree || new.oid == emptyTree {
			emit(change{path, old, new})
		}
		return s.diffTrees(old.oid, new.oid, path+"/", emit)
	case old.isDir():
		if !new.exists() && old.oid == emptyTree {
			emit(change{path, old, new})
			return nil
		}
		if new.exists() {
			emit(change{path, entry{}, new})
		}
		return s.diffTrees(old.oid, emptyTree, path+"/", emit)
	case new.isDir():
		if !old.exists() && new.oid == emptyTree {
			emit(change{path, old, new})
			return nil
		}
		if old.exists() {
			emit(change{path, old, entry{}})
		}
		return s.diffTrees(emptyTree, new.oid, path+"/", emit)
	}
	emit(change{path, old, new})
	return nil
}
