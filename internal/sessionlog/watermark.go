package sessionlog

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	watermarkFile = "synced"
	// watermarkBytes is the record on disk: segment, seq, offset, then a CRC of
	// those. It is the same size every time, so each write replaces the last.
	watermarkBytes = 28

	tornSuffix = ".torn"
)

var watermarkCRC = crc32.MakeTable(crc32.Castagnoli)

// watermark is the end of what an fsync is known to have covered: everything in
// the log up to offset in segment, whose last line is seq. It is how recovery
// tells damage from a tear. The two look the same, but below the watermark the
// bytes were acknowledged and may have been delivered, and above it they were
// never promised to anyone.
//
// It is written after the fsync it describes, and nothing fsyncs it. So what's
// on disk can be older than the log but never ahead of it: a watermark that is
// stale, torn, or missing only claims less. That is also what a log from before
// watermarks has. It claims nothing, so only a durable entry past the bad line
// can prove damage (see scanTail), and its first open writes a watermark for
// whatever survives that open.
type watermark struct {
	segment int
	seq     uint64
	offset  int64
}

func (w watermark) encode() []byte {
	buf := make([]byte, 0, watermarkBytes)
	buf = binary.BigEndian.AppendUint64(buf, uint64(w.segment))
	buf = binary.BigEndian.AppendUint64(buf, w.seq)
	buf = binary.BigEndian.AppendUint64(buf, uint64(w.offset))
	return binary.BigEndian.AppendUint32(buf, crc32.Checksum(buf, watermarkCRC))
}

// loadWatermark reads a log's watermark. One that can't be read or fails its CRC
// is the same as none, since the only cost of that is claiming less.
func loadWatermark(dir string) watermark {
	data, err := os.ReadFile(filepath.Join(dir, watermarkFile))
	if err != nil || len(data) != watermarkBytes {
		return watermark{}
	}
	if crc32.Checksum(data[:24], watermarkCRC) != binary.BigEndian.Uint32(data[24:]) {
		return watermark{}
	}
	w := watermark{
		segment: int(binary.BigEndian.Uint64(data)),
		seq:     binary.BigEndian.Uint64(data[8:]),
		offset:  int64(binary.BigEndian.Uint64(data[16:])),
	}
	if w.segment <= 0 || w.seq == 0 || w.offset <= 0 {
		return watermark{}
	}
	return w
}

// claim returns how many bytes of a segment the watermark vouches for.
func (w watermark) claim(segment int) int64 {
	if w.segment != segment {
		return 0
	}
	return w.offset
}

func tornPath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + tornSuffix
}

// setAside moves everything in path after offset good to its .torn sidecar.
// Recovery never destroys bytes, because a judgment that they were only a torn
// tail could be wrong. The sidecar is durable before the cut, and a failure
// leaves the file as it was. A crash in between copies the same bytes again next
// time, which costs nothing. Cuts add up in one file, each under a line saying
// where it came from.
func setAside(path string, good, size int64, sync func(*os.File) error, warn func(string, ...any)) error {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	torn := tornPath(path)
	dst, err := os.OpenFile(torn, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer dst.Close()
	if _, err := fmt.Fprintf(dst, "omni-torn %s %d %d\n", filepath.Base(path), good, size-good); err != nil {
		return err
	}
	if _, err := io.Copy(dst, io.NewSectionReader(src, good, size-good)); err != nil {
		return err
	}
	if err := sync(dst); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(torn), sync); err != nil {
		return err
	}
	if err := os.Truncate(path, good); err != nil {
		return err
	}
	warn("sessionlog: moved %d torn bytes from the end of %s to %s", size-good, path, torn)
	return nil
}
