package docs

import (
	"bytes"
	"errors"
	"hash/crc32"
	"io"
	"strings"
	"testing"
)

// Go's zip reader already stops a part at the size its directory states, and the
// directory's total is checked first, so these bounds are a second wall. They are
// tested here, on a stream that keeps going, since no package reaches them.
func TestBoundedStopsAtTheFirstByteOver(t *testing.T) {
	t.Run("total", func(t *testing.T) {
		c := &checker{inflated: MaxInflated - 10}
		b := &bounded{r: strings.NewReader(strings.Repeat("x", 100)), c: c, stored: 1 << 20, crc: crc32.NewIEEE()}
		_, err := io.Copy(io.Discard, b)
		if !errors.Is(err, errInflated) {
			t.Fatalf("got %v", err)
		}
		if b.n > 100 || c.inflated > MaxInflated+int64(b.n) {
			t.Fatalf("read on: %d", b.n)
		}
	})
	t.Run("ratio", func(t *testing.T) {
		c := &checker{}
		b := &bounded{r: bytes.NewReader(make([]byte, 4096)), c: c, stored: 2, crc: crc32.NewIEEE()}
		buf := make([]byte, 512)
		var err error
		for err == nil {
			_, err = b.Read(buf)
		}
		if !errors.Is(err, errRatio) || b.n > 2*MaxRatio+512 {
			t.Fatalf("got %v after %d bytes", err, b.n)
		}
	})
}
