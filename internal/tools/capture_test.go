//go:build unix

package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCaptureKeepsShortOutputWhole(t *testing.T) {
	c := newCapture(100, "")
	fmt.Fprint(c, strings.Repeat("a", 60))
	fmt.Fprint(c, strings.Repeat("b", 40))
	snap := c.snapshot()
	if snap.text != strings.Repeat("a", 60)+strings.Repeat("b", 40) || snap.total != 100 {
		t.Errorf("got %+v", snap)
	}
}

func TestCaptureKeepsBothEnds(t *testing.T) {
	c := newCapture(10, "")
	for i := range 1000 {
		fmt.Fprintf(c, "%03d", i)
	}
	snap := c.snapshot()
	want := "00000\n[... 2990 bytes omitted, not saved ...]\n98999"
	if snap.text != want || snap.total != 3000 {
		t.Errorf("got %q, want %q", snap.text, want)
	}
}

func TestCaptureBoundsMemory(t *testing.T) {
	c := newCapture(100, "")
	chunk := make([]byte, 32<<10)
	for range 100 {
		c.Write(chunk)
	}
	if got := len(c.head) + cap(c.tail); got > 10*len(chunk) {
		t.Errorf("holding %d bytes", got)
	}
}

func TestCaptureNeverSplitsARune(t *testing.T) {
	for limit := 8; limit < 24; limit++ {
		for shift := range 4 {
			c := newCapture(limit, "")
			fmt.Fprint(c, strings.Repeat("x", shift)+strings.Repeat("世", 100))
			text := c.snapshot().text
			if !utf8.ValidString(text) || strings.Contains(text, "\uFFFD") {
				t.Errorf("limit %d shift %d: %q", limit, shift, text)
			}
		}
	}
}

func TestCaptureSpillsTheWholeStream(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	c := newCapture(10, dir)
	var want strings.Builder
	for i := range 500 {
		line := fmt.Sprintf("line %d\n", i)
		want.WriteString(line)
		fmt.Fprint(c, line)
	}
	snap := c.snapshot()
	c.close()
	got, err := os.ReadFile(snap.file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want.String() {
		t.Errorf("spill has %d bytes, want %d", len(got), want.Len())
	}
	if !strings.Contains(snap.text, "full output in "+snap.file) {
		t.Errorf("text %q", snap.text)
	}
}

func TestCaptureSpillFailureKeepsTheOutput(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	c := newCapture(10, filepath.Join(blocked, "sub"))
	n, err := c.Write(make([]byte, 100))
	if n != 100 || err != nil {
		t.Fatalf("write: %d, %v", n, err)
	}
	if snap := c.snapshot(); snap.file != "" || !strings.Contains(snap.text, "not saved") {
		t.Errorf("got %+v", snap)
	}
}

func TestCaptureSpillIsCapped(t *testing.T) {
	c := newCapture(10, t.TempDir())
	chunk := make([]byte, 1<<20)
	for range (maxSpillBytes >> 20) + 2 {
		c.Write(chunk)
	}
	snap := c.snapshot()
	c.close()
	info, err := os.Stat(snap.file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != maxSpillBytes {
		t.Errorf("spill is %d bytes", info.Size())
	}
	if !strings.Contains(snap.text, "first 64 MiB in "+snap.file) {
		t.Errorf("text %q", snap.text)
	}
}

func TestReportRefusesWithoutASink(t *testing.T) {
	ran := false
	_, err := Report(Call{Name: "x"}, Env{}, CallInfo{}, func() (Result, error) {
		ran = true
		return Result{}, nil
	})
	if err == nil || ran {
		t.Errorf("err %v, ran %v", err, ran)
	}
}

func TestTitle(t *testing.T) {
	long := strings.Repeat("世", 100)
	got := title("  first\nsecond")
	if got != "first" {
		t.Errorf("got %q", got)
	}
	if got := title(long); !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Errorf("got %q", got)
	}
}
