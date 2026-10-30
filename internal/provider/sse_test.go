package provider

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestSSEFraming(t *testing.T) {
	in := ": comment\n\n" +
		"event: a\r\ndata: one\r\n\r\n" +
		"data: two\ndata: lines\n\n" +
		"data:tight\nid: 7\nretry: 1\n\n" +
		"event: partial\ndata: never finished\n"
	r := newSSEReader(strings.NewReader(in))

	var got []frame
	for {
		f, err := r.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(f.data) > 0 {
			got = append(got, f)
		}
	}
	want := []frame{
		{event: "a", data: []byte("one")},
		{data: []byte("two\nlines")},
		{data: []byte("tight")},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d frames: %q", len(got), got)
	}
	for i := range want {
		if got[i].event != want[i].event || string(got[i].data) != string(want[i].data) {
			t.Errorf("frame %d = %q", i, got[i])
		}
	}
}

// A finished output item repeats its arguments on one line, so a file write
// can be far past bufio's default limit.
func TestSSEKeepsLargeFrames(t *testing.T) {
	data := strings.Repeat("x", 3<<20)
	f, err := newSSEReader(strings.NewReader("data: " + data + "\n\n")).next()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.data) != len(data) {
		t.Errorf("frame is %d bytes", len(f.data))
	}
}

func TestSSERefusesAFrameOverTheLimit(t *testing.T) {
	r := io.MultiReader(strings.NewReader("data: "), zeros{})
	if _, err := newSSEReader(r).next(); !errors.Is(err, bufio.ErrTooLong) {
		t.Errorf("error = %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

func TestFrameSizeIsCappedAcrossLines(t *testing.T) {
	line := "data: " + strings.Repeat("x", 1<<20) + "\n"
	r := newSSEReader(strings.NewReader(strings.Repeat(line, maxFrame>>20+1) + "\n"))
	if _, err := r.next(); !errors.Is(err, bufio.ErrTooLong) {
		t.Fatalf("got %v", err)
	}
	r = newSSEReader(strings.NewReader(strings.Repeat(line, maxFrame>>20-1) + "\n"))
	f, err := r.next()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.data) < maxFrame-2<<20 {
		t.Fatalf("frame of %d bytes", len(f.data))
	}
}
