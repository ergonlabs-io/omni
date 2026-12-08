package ledger

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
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
	if err := sessionlog.CheckRecording(abs); err != nil {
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
		case "capacity":
			c.capacity = ev
		}
	}

	requests := sessionlog.NewRequestReader(abs)
	var rows []Row
	var history CacheHistory
	seqs := make([]int, 0, len(calls))
	for seq := range calls {
		seqs = append(seqs, seq)
	}
	slices.Sort(seqs)
	for _, seq := range seqs {
		c := calls[seq]
		provider := ProviderFor(c.request.Method, c.request.URL)
		if provider == "" {
			continue
		}
		rows = append(rows, c.row(abs, requests, &history, Call{
			Seq:      seq,
			Session:  filepath.Base(abs),
			Agent:    meta.Agent,
			Provider: provider,
			Start:    c.request.Time,
			Status:   c.response.Status,
			TTFB:     time.Duration(c.response.TTFBMs) * time.Millisecond,
			Queued:   time.Duration(c.capacity.QueueMs) * time.Millisecond,
			Sent:     c.capacity.Time,
		}))
	}
	slices.SortFunc(rows, func(a, b Row) int { return a.Seq - b.Seq })
	return rows, nil
}

// NativeAgent is the Agent of a native session's rows.
const NativeAgent = "omni"

// FromLog makes the rows of a native session from its entries, oldest first, for
// the calls this session made: one row per attempt, in the order they were sent.
//
// This is the only place a native row is made, and nothing writes them to
// [RowsFile]. A native session keeps no response bytes to rebuild a row from, and
// its model_call and usage items are already durable, so a second copy could only
// disagree with them. A row costs the same as a recorded one because the item
// holds what [Counter] read off the same frames.
// An optional request reader supplies bytes for exact cache prefix offsets;
// otherwise attribution uses the log's prefix hashes and leaves offsets unknown.
//
// A call that left no usage item has no Provider, since only that item names it.
// TTFBMs is 0 because the log doesn't hold it, and LatencyMs runs from when the
// call was logged to when it settled. Calls with no ProjectionVersion are a
// wrapped session's, and their rows come from the bytes.
func FromLog(entries []event.Entry, requests ...*sessionlog.RequestReader) []Row {
	peers := PeersByTurn(entries)
	var calls []*loggedCall
	byItem := map[event.ItemID]*loggedCall{}
	step := ""
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.Todo:
			step = ""
			for _, s := range b.Steps {
				if s.Status == event.StepInProgress {
					step = s.Text
				}
			}
		case event.Notice:
			// A fork copies its source's calls, which the source already paid for.
			if b.Code == event.NoticeForked {
				calls = nil
				clear(byItem)
			}
		case event.ModelCall:
			if b.ProjectionVersion == 0 {
				continue
			}
			c := byItem[e.Item.ID]
			if c == nil {
				c = &loggedCall{session: string(e.SessionID), sent: e.EmittedAtMs, step: step, turn: string(e.TurnID), peer: peers[e.TurnID]}
				calls = append(calls, c)
				byItem[e.Item.ID] = c
				byItem[event.UsageItemID(e.Item.ID)] = c
			} else {
				settled := e.EmittedAtMs
				c.settled = &settled
			}
			c.call = b
		case event.Usage:
			if c := byItem[e.Item.ID]; c != nil && len(b.Models) == 1 {
				c.usage = &b.Models[0]
			}
		}
	}
	rows := make([]Row, len(calls))
	var history CacheHistory
	for i, c := range calls {
		var request []byte
		if len(requests) > 0 && requests[0] != nil && c.call.BodyRef != "" {
			request, _ = requests[0].Get(c.call.BodyRef)
		}
		rows[i] = c.row(i+1, &history, request)
	}
	return rows
}

// loggedCall is one model_call item and the usage item that reports on it.
type loggedCall struct {
	turn    string
	peer    string
	session string
	sent    int64  // when the item was first logged, just before sending
	step    string // the todo step in progress at that point
	settled *int64 // when it was completed, if it was
	call    event.ModelCall
	usage   *event.ModelUsage
}

func (c *loggedCall) row(seq int, history *CacheHistory, request []byte) Row {
	call := Call{
		Seq:         seq,
		Session:     c.session,
		Agent:       NativeAgent,
		Start:       time.UnixMilli(c.sent),
		Model:       c.call.Model,
		Status:      c.call.Status,
		Queued:      time.Duration(c.call.QueueMs) * time.Millisecond,
		Request:     request,
		PrefixHash:  c.call.PrefixHash,
		PrefixParts: c.call.PrefixParts,
	}
	var latency *time.Duration
	if c.settled != nil {
		d := time.Duration(*c.settled-c.sent) * time.Millisecond
		latency = &d
	}
	var usage event.ModelUsage
	switch {
	case c.usage != nil:
		usage = *c.usage
		call.Provider = usage.Provider
		// A stream that fails has no status of its own, but its counts arrived on
		// a response, which status 0 says didn't happen.
		if call.Status == 0 {
			call.Status = http.StatusOK
		}
	case call.Status < http.StatusBadRequest:
		usage.Flags = []string{FlagIncomplete}
	}
	row := history.Track(call).UsageRow(usage, latency)
	row.Source, row.Turn, row.Peer = "session_turn", c.turn, c.peer
	row.Step = c.step
	return row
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
	QueueMs int64         `json:"queue_ms"`
}

type recordedCall struct{ request, response, capacity indexEvent }

func (c *recordedCall) row(dir string, requests *sessionlog.RequestReader, history *CacheHistory, call Call) Row {
	// Base keeps a damaged index from reading outside the session, as parsing a
	// ref does for BodyRef.
	if c.request.BodyRef != "" {
		if b, err := requests.Get(c.request.BodyRef); err == nil {
			call.Request = b
		}
	} else if b, err := os.ReadFile(filepath.Join(dir, filepath.Base(c.request.BodyFile))); err == nil {
		call.Request = b
	}
	call = history.Track(call)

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
