package project

import (
	"encoding/json"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
)

// state is a log read once. Items are updated by new entries with the same
// ID, so final holds each item's latest form, and an item keeps the place of
// its first entry.
type state struct {
	entries []event.Entry
	final   map[event.ItemID]event.Item
	calls   map[event.ToolCallID]event.ToolCall
	prefix  *event.ContextPrefix
}

func scan(entries []event.Entry) *state {
	s := &state{
		entries: entries,
		final:   make(map[event.ItemID]event.Item, len(entries)),
		calls:   map[event.ToolCallID]event.ToolCall{},
	}
	for _, e := range entries {
		s.final[e.Item.ID] = e.Item
		switch body := e.Item.Body.(type) {
		case event.ContextPrefix:
			s.prefix = &body
		case event.ToolCall:
			s.calls[body.ToolCallID] = body
		}
	}
	return s
}

// tail renders everything after the frozen prefix. It is a list of turns in
// log order, except that a response's tool results always follow it directly,
// however late they were logged. So a message that arrived while tools ran
// sorts after the whole batch.
func (s *state) tail(f dialect, r rules) ([]turn, []Repair, error) {
	var turns []turn
	var repairs []Repair
	seen := make(map[event.ItemID]bool, len(s.final))
	paired := map[event.ToolCallID]bool{}

	for _, e := range s.entries {
		id := e.Item.ID
		if seen[id] {
			continue
		}
		seen[id] = true

		switch body := s.final[id].Body.(type) {
		case event.UserMessage:
			var text []string
			for _, part := range body.Content {
				if part.Type == event.PartText && part.Text != "" {
					text = append(text, part.Text)
				}
			}
			if len(text) == 0 {
				repairs = append(repairs, Repair{Kind: RepairEmptyMessage, ItemID: id})
				continue
			}
			turns = append(turns, f.user(text))

		case event.FolderGrant:
			turns = append(turns, f.user([]string{grantText(body)}))

		case event.ModelOutput:
			if body.Family != f.family() {
				return nil, nil, fmt.Errorf("project: %s output in a %s session: item %s", body.Family, f.family(), id)
			}
			items := make([]json.RawMessage, len(body.Items))
			for i, item := range body.Items {
				items[i] = wire(item)
			}
			calls, visible, err := f.calls(items)
			if err != nil {
				return nil, nil, fmt.Errorf("project: item %s: %w", id, err)
			}
			if !visible {
				repairs = append(repairs, Repair{Kind: RepairNoOutput, ItemID: id})
				continue
			}
			turns = append(turns, f.assistant(items))
			if len(calls) == 0 {
				continue
			}
			var results []json.RawMessage
			for _, c := range calls {
				paired[c.id] = true
				text, isError, repaired := outcome(s.calls[c.id], r)
				if repaired {
					repairs = append(repairs, Repair{Kind: RepairMissingOutput, ItemID: id, ToolCallID: c.id})
				}
				results = append(results, f.result(c, text, isError))
			}
			turns = append(turns, f.results(results))
		}
	}

	for _, e := range s.entries {
		if call, ok := e.Item.Body.(event.ToolCall); ok && !paired[call.ToolCallID] {
			paired[call.ToolCallID] = true // one repair per call, however many updates it had
			repairs = append(repairs, Repair{Kind: RepairOrphanOutput, ItemID: e.Item.ID, ToolCallID: call.ToolCallID})
		}
	}
	return turns, repairs, nil
}

// outcome is what the model is told about a call. repaired means nothing on
// the log says how it ended. A status this build doesn't know counts as that
// too, as it can't be read as a success.
func outcome(c event.ToolCall, r rules) (text string, isError, repaired bool) {
	output := string(wire(c.RawOutput))
	switch c.Status {
	case event.ToolCompleted:
		return output, false, false
	case event.ToolFailed, event.ToolCancelled:
		if output == "" {
			output = r.failed
		}
		return output, true, false
	case event.ToolUnknown:
		if output == "" {
			output = r.unknown
		}
		return output, true, false
	}
	return r.interrupted, true, true
}

func grantText(g event.FolderGrant) string {
	access := "read-only"
	if g.Access == event.AccessRW {
		access = "read-write"
	}
	return fmt.Sprintf("Folder access changed: %s is now %s.", g.Path, access)
}
