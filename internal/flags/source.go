package flags

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// lastRequests is how many of a session's last requests are looked at to find
// the whole conversation. Every request repeats the conversation so far, so the
// longest of the last few holds all of it; the rest are side requests such as a
// title, or a subagent's.
const lastRequests = 8

type indexLine struct {
	Seq      int           `json:"seq"`
	Type     string        `json:"type"`
	BodyFile string        `json:"body_file"`
	BodyRef  event.BlobRef `json:"body_ref"`
}

// FromRecording reads a recorded session: the longest conversation among its
// last requests, and the response to that request. It reads nothing but the
// session's own files and writes nothing. A session with no readable request is
// an empty transcript and no error.
func FromRecording(dir string) (Transcript, error) {
	if err := sessionlog.CheckRecording(dir); err != nil {
		return Transcript{}, err
	}
	index, err := os.ReadFile(filepath.Join(dir, "exchanges.jsonl"))
	if err != nil {
		return Transcript{}, err
	}
	requests, responses := map[int]indexLine{}, map[int]indexLine{}
	var seqs []int
	sc := bufio.NewScanner(bytes.NewReader(index))
	sc.Buffer(nil, maxScan)
	for sc.Scan() {
		var l indexLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		switch l.Type {
		case "request":
			if _, seen := requests[l.Seq]; !seen {
				seqs = append(seqs, l.Seq)
			}
			requests[l.Seq] = l
		case "response":
			responses[l.Seq] = l
		}
	}
	reader := sessionlog.NewRequestReader(dir)
	body := func(l indexLine) []byte {
		if l.BodyRef != "" {
			b, _ := reader.Get(l.BodyRef)
			return b
		}
		if l.BodyFile == "" {
			return nil
		}
		b, _ := os.ReadFile(filepath.Join(dir, filepath.Base(l.BodyFile)))
		return b
	}
	var best Transcript
	bestSeq, bestSize := 0, -1
	for i := len(seqs) - 1; i >= 0 && i >= len(seqs)-lastRequests; i-- {
		t, ok := ParseRequest(body(requests[seqs[i]]))
		if !ok {
			continue
		}
		if size := len(t.Items); size > bestSize {
			best, bestSeq, bestSize = t, seqs[i], size
		}
	}
	if bestSize < 0 {
		return Transcript{}, nil
	}
	if r, ok := responses[bestSeq]; ok {
		if raw := body(r); len(raw) > 0 {
			if text, calls := ParseResponse(raw); !calls && strings.TrimSpace(text) != "" {
				best.Items = append(best.Items, Item{Text: text})
			}
		}
	}
	return best, nil
}

// FromLog reads a native session's entries, oldest first.
func FromLog(entries []event.Entry) Transcript {
	var t Transcript
	byItem := map[event.ItemID]*Call{}
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.UserMessage:
			for _, p := range b.Content {
				t.Task += p.Text + "\n"
			}
		case event.AssistantMessage:
			var parts []string
			for _, p := range b.Content {
				if p.Text != "" {
					parts = append(parts, p.Text)
				}
			}
			if len(parts) > 0 {
				t.Items = append(t.Items, Item{Text: strings.Join(parts, "\n")})
			}
		case event.ToolCall:
			c := byItem[e.Item.ID]
			if c == nil {
				c = &Call{}
				byItem[e.Item.ID] = c
				t.Items = append(t.Items, Item{Call: c})
			}
			c.ID, c.Tool, c.Input = string(b.ToolCallID), b.Tool, b.RawInput
			switch b.Status {
			case event.ToolCompleted, event.ToolFailed:
				c.HasResult = true
				c.IsError = b.Status == event.ToolFailed
				c.Result = rawText(b.RawOutput)
			}
		}
	}
	t.finish()
	return t
}

// rawText is a tool output as text: a JSON string as itself, anything else as it
// was written.
func rawText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Output string `json:"output"`
		Stdout string `json:"stdout"`
		Text   string `json:"text"`
	}
	if json.Unmarshal(raw, &o) == nil {
		if v := firstNonEmpty(o.Output, o.Stdout, o.Text); v != "" {
			return v
		}
	}
	return string(raw)
}
