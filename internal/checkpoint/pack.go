package checkpoint

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// One file an object is what git calls loose, and on a Mac a file costs milliseconds
// to make, so a first snapshot of ten thousand files took more than a minute. So a
// walk puts all it stores in one pack and its index, as git would. Nothing here makes
// deltas: an entry is a header and a deflated object. Commits are written loose, as
// there's one to a state and load reads them all anyway.

// packLimit starts a new pack, which keeps an index's offsets to 31 bits.
const packLimit = 1 << 30

// The types of pack entry that matter here, and the header a pack starts with.
var packTypes = map[string]byte{typeCommit: 1, typeTree: 2, typeBlob: 3}

const packHeaderLen = 12

type packEntry struct {
	oid    oid
	crc    uint32
	offset int64
}

// packWriter is a pack on its way to existing. It makes a file only for the first
// object, so a walk that found nothing new costs nothing.
type packWriter struct {
	f       *os.File
	out     *bufio.Writer
	z       *zlib.Writer
	entry   bytes.Buffer
	entries []packEntry
	seen    map[oid]bool
	size    int64
}

func (s *Store) packDir() string { return filepath.Join(s.dir, "objects", "pack") }

// startBatch sends what put stores to a pack until finishBatch.
func (s *Store) startBatch() { s.batch = &packWriter{seen: map[oid]bool{}} }

func (p *packWriter) add(dir string, o oid, kind string, data []byte) error {
	if p.f == nil {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		f, err := os.CreateTemp(dir, "tmp_pack_")
		if err != nil {
			return err
		}
		p.f, p.size, p.out = f, packHeaderLen, bufio.NewWriterSize(f, 1<<20)
		if _, err := p.out.Write(make([]byte, packHeaderLen)); err != nil {
			return err
		}
		if p.z, err = zlib.NewWriterLevel(&p.entry, zlib.BestSpeed); err != nil {
			return err
		}
	}
	b := &p.entry
	b.Reset()
	size := len(data)
	first := packTypes[kind]<<4 | byte(size&0xf)
	size >>= 4
	for size > 0 {
		b.WriteByte(first | 0x80)
		first = byte(size & 0x7f)
		size >>= 7
	}
	b.WriteByte(first)
	p.z.Reset(b)
	if _, err := p.z.Write(data); err != nil {
		return err
	}
	if err := p.z.Close(); err != nil {
		return err
	}
	if _, err := p.out.Write(b.Bytes()); err != nil {
		return err
	}
	p.entries = append(p.entries, packEntry{o, crc32.ChecksumIEEE(b.Bytes()), p.size})
	p.size += int64(b.Len())
	p.seen[o] = true
	return nil
}

// dropBatch forgets a walk that didn't finish.
func (s *Store) dropBatch() {
	if p := s.batch; p != nil && p.f != nil {
		p.f.Close()
		os.Remove(p.f.Name())
	}
	s.batch = nil
}

// finishBatch makes a pack of what was stored. The pack gets its name before its
// index does, so that anything a reader finds is whole.
func (s *Store) finishBatch() error {
	p := s.batch
	s.batch = nil
	if p == nil || p.f == nil {
		return nil
	}
	defer os.Remove(p.f.Name()) // a no-op once it has its name
	defer p.f.Close()
	if err := p.out.Flush(); err != nil {
		return err
	}
	header := make([]byte, 0, packHeaderLen)
	header = append(header, "PACK"...)
	header = binary.BigEndian.AppendUint32(header, 2)
	header = binary.BigEndian.AppendUint32(header, uint32(len(p.entries)))
	if _, err := p.f.WriteAt(header, 0); err != nil {
		return err
	}
	if _, err := p.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, p.f); err != nil {
		return err
	}
	sum := h.Sum(nil)
	if _, err := p.f.Write(sum); err != nil {
		return err
	}
	name := "pack-" + hex.EncodeToString(sum)
	path := filepath.Join(s.packDir(), name+".pack")
	if err := os.Rename(p.f.Name(), path); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(s.packDir(), name+".idx"), encodeIndex(p.entries, sum)); err != nil {
		return err
	}
	s.packs[name] = true
	for _, e := range p.entries {
		s.objects[e.oid] = location{pack: name, offset: e.offset}
	}
	return nil
}

// encodeIndex writes a version 2 pack index.
func encodeIndex(entries []packEntry, packSum []byte) []byte {
	slices.SortFunc(entries, func(a, b packEntry) int { return bytes.Compare(a.oid[:], b.oid[:]) })
	var b bytes.Buffer
	b.Write([]byte{0xff, 't', 'O', 'c', 0, 0, 0, 2})
	var fanout [256]uint32
	for _, e := range entries {
		fanout[e.oid[0]]++
	}
	total := uint32(0)
	for _, n := range fanout {
		total += n
		binary.Write(&b, binary.BigEndian, total)
	}
	for _, e := range entries {
		b.Write(e.oid[:])
	}
	for _, e := range entries {
		binary.Write(&b, binary.BigEndian, e.crc)
	}
	for _, e := range entries {
		binary.Write(&b, binary.BigEndian, uint32(e.offset))
	}
	b.Write(packSum)
	sum := sha256.Sum256(b.Bytes())
	b.Write(sum[:])
	return b.Bytes()
}

// readIndex lists where a pack's objects are.
func (s *Store) readIndex(name string) error {
	data, err := os.ReadFile(filepath.Join(s.packDir(), name+".idx"))
	if err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	const head = 8 + 256*4
	size := len(oid{})
	if len(data) < head+2*size {
		return fmt.Errorf("checkpoint: the index of %s is damaged", name)
	}
	count := int(binary.BigEndian.Uint32(data[head-4:]))
	if len(data) != head+count*(size+8)+2*size {
		return fmt.Errorf("checkpoint: the index of %s is damaged", name)
	}
	offsets := data[head+count*(size+4):]
	for i := range count {
		s.objects[oid(data[head+i*size:])] = location{pack: name, offset: int64(binary.BigEndian.Uint32(offsets[i*4:]))}
	}
	return nil
}

// loadPacks catches up with the packs on disk. If one has gone, another Store swept,
// and everything this one remembers about objects may be out of date.
func (s *Store) loadPacks() error {
	entries, err := os.ReadDir(s.packDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	found := map[string]bool{}
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".idx"); ok {
			found[name] = true
		}
	}
	for name := range s.packs {
		if !found[name] {
			s.objects, s.packs, s.stats = map[oid]location{}, map[string]bool{}, map[string]cached{}
			break
		}
	}
	for name := range found {
		if !s.packs[name] {
			if err := s.readIndex(name); err != nil {
				return err
			}
			s.packs[name] = true
		}
	}
	return nil
}

// readPacked reads an object from a pack, as what it says it is.
func (s *Store) readPacked(at location) (kind string, data []byte, err error) {
	f, err := os.Open(filepath.Join(s.packDir(), at.pack+".pack"))
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	r := bufio.NewReader(io.NewSectionReader(f, at.offset, 1<<62))
	first, err := r.ReadByte()
	if err != nil {
		return "", nil, err
	}
	for name, t := range packTypes {
		if first>>4&7 == t {
			kind = name
		}
	}
	size, shift := int64(first&0xf), 4
	for b := first; b&0x80 != 0; shift += 7 {
		if b, err = r.ReadByte(); err != nil {
			return "", nil, err
		}
		size |= int64(b&0x7f) << shift
	}
	z, err := zlib.NewReader(r)
	if err != nil {
		return "", nil, err
	}
	defer z.Close()
	data = make([]byte, size)
	if _, err := io.ReadFull(z, data); err != nil {
		return "", nil, err
	}
	return kind, data, nil
}
