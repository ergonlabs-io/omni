package acp

import (
	"bufio"
	"context"
	"errors"
	"io"
)

const maxMessageBytes = 16 << 20

type inputLine struct {
	raw []byte
	err error
}

// Oversized input is discarded through its newline, just like malformed JSON:
// one bad message must not poison the next one. The reader is separate so context
// cancellation can end Serve even if an editor leaves stdin open. Serve does not
// own or close its caller's Reader; its owner must close it to release a blocked
// read after cancellation (the CLI process exits at that point).
func readLines(ctx context.Context, in io.Reader) <-chan inputLine {
	lines := make(chan inputLine)
	go func() {
		defer close(lines)
		reader := bufio.NewReader(in)
		var raw []byte
		oversized := false
		for {
			chunk, err := reader.ReadSlice('\n')
			if !oversized {
				if len(raw)+len(chunk) > maxMessageBytes {
					oversized = true
					raw = nil
				} else {
					raw = append(raw, chunk...)
				}
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if len(raw) > 0 || oversized {
				// nil is invalid JSON and produces the same recoverable parse error.
				select {
				case lines <- inputLine{raw: raw}:
				case <-ctx.Done():
					return
				}
			}
			raw = nil
			oversized = false
			if err != nil {
				if !errors.Is(err, io.EOF) {
					select {
					case lines <- inputLine{err: err}:
					case <-ctx.Done():
					}
				}
				return
			}
		}
	}()
	return lines
}
