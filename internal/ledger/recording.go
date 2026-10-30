package ledger

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// FromRecording rebuilds the rows of a recorded session from its bodies, for a
// session that was killed before writing them or was recorded before they
// existed. Rows come back in exchange order.
//
// A rebuilt row can't match a live one in two ways, since the recording doesn't
// hold what's needed: LatencyMs is unknown, and FlagDroppedFrames is never set.
// Frames lost mid-line or at the end of a stream still show up as
// FlagMalformed or FlagIncomplete. A frame lost cleanly from the middle doesn't.
//
// An unreadable exchange is a flagged row. Only a session with no readable
// index is an error.
func FromRecording(dir string) ([]Row, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("ledger: %w", err)
	}
	index, err := os.ReadFile(filepath.Join(abs, "exchanges.jsonl"))
	if err != nil {
		return nil, fmt.Errorf("ledger: reading recording: %w", err)
	}

	var meta struct {
		Agent string `json:"agent"`
	}
	for _, name := range []string{SummaryFile, "meta.json"} {
		if b, err := os.ReadFile(filepath.Join(abs, name)); err == nil {
			_ = json.Unmarshal(b, &meta) // an agent we can't read stays blank
			break
		}
	}

	calls := map[int]*recordedCall{}
	sc := bufio.NewScanner(bytes.NewReader(index))
	sc.Buffer(nil, maxFrameBytes)
	for sc.Scan() {
		var ev indexEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue // a torn line, from a session killed mid-write
		}
		c := calls[ev.Seq]
		if c == nil {
			c = &recordedCall{}
			calls[ev.Seq] = c
		}
		switch ev.Type {
		case "request":
			c.request = ev
		case "response":
			c.response = ev
		}
	}

	requests := sessionlog.NewRequestReader(abs)
	var rows []Row
	for seq, c := range calls {
		provider := ProviderFor(c.request.Method, c.request.URL)
		if provider == "" {
			continue
		}
		rows = append(rows, c.row(abs, requests, Call{
			Seq:      seq,
			Session:  filepath.Base(abs),
			Agent:    meta.Agent,
			Provider: provider,
			Start:    c.request.Time,
			Status:   c.response.Status,
			TTFB:     time.Duration(c.response.TTFBMs) * time.Millisecond,
		}))
	}
	slices.SortFunc(rows, func(a, b Row) int { return a.Seq - b.Seq })
	return rows, nil
}

// indexEvent is the part of an exchanges.jsonl line that a row needs.
type indexEvent struct {
	Seq      int       `json:"seq"`
	Type     string    `json:"type"`
	Time     time.Time `json:"time"`
	Method   string    `json:"method"`
	URL      string    `json:"url"`
	Status   int       `json:"status"`
	TTFBMs   int64     `json:"ttfb_ms"`
	BodyFile string    `json:"body_file"`
	// BodyRef names a request stored as a delta. Older recordings have a
	// BodyFile instead.
	BodyRef event.BlobRef `json:"body_ref"`
}

type recordedCall struct{ request, response indexEvent }

func (c *recordedCall) row(dir string, requests *sessionlog.RequestReader, call Call) Row {
	// Base keeps a damaged index from reading outside the session, as parsing a
	// ref does for BodyRef.
	if c.request.BodyRef != "" {
		if b, err := requests.Get(c.request.BodyRef); err == nil {
			call.Request = b
		}
	} else if b, err := os.ReadFile(filepath.Join(dir, filepath.Base(c.request.BodyFile))); err == nil {
		call.Request = b
	}

	missing := func() Row {
		var resp Response
		resp.flag(FlagIncomplete)
		resp.flag(FlagNoUsage)
		return call.Row(resp, nil)
	}
	if c.response.Type == "" {
		return missing()
	}
	f, err := os.Open(filepath.Join(dir, filepath.Base(c.response.BodyFile)))
	if err != nil {
		return missing()
	}
	defer f.Close()
	return call.Row(Parse(f, call.Provider, call.Status), nil)
}
