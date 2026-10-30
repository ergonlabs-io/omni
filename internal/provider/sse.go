package provider

import (
	"bufio"
	"bytes"
	"io"
)

// maxFrame bounds one SSE frame, whether it comes as one line or many. A finished
// OpenAI output item repeats its whole tool arguments in one line, so this has to
// fit a large file write.
const maxFrame = 64 << 20

// frame is one server-sent event.
type frame struct {
	event string
	data  []byte
}

// sseReader splits a response into frames as they arrive, holding nothing
// back: a frame is returned as soon as its closing blank line is read.
type sseReader struct {
	sc *bufio.Scanner
}

func newSSEReader(r io.Reader) *sseReader {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxFrame)
	return &sseReader{sc: sc}
}

// next returns the next frame. A partial frame at the end of the input is
// dropped, as the SSE format requires, and the result is the scanner's error
// or io.EOF.
func (r *sseReader) next() (frame, error) {
	var f frame
	var lines int
	for r.sc.Scan() {
		line := r.sc.Bytes()
		if len(line) == 0 {
			if lines == 0 {
				continue
			}
			return f, nil
		}
		lines++
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			f.event = string(value)
		case "data":
			if len(f.data)+len(value)+1 > maxFrame {
				return frame{}, bufio.ErrTooLong
			}
			if f.data != nil {
				f.data = append(f.data, '\n')
			}
			f.data = append(f.data, value...)
		}
	}
	if err := r.sc.Err(); err != nil {
		return frame{}, err
	}
	return frame{}, io.EOF
}
