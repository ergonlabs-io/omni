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
	logged, wired := newCallNames(logCallID), newCallNames(wireCallID)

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
			items, dropped, err := clean(body.Items)
			if err != nil {
				return nil, nil, fmt.Errorf("project: item %s: %w", id, err)
			}
			if dropped {
				repairs = append(repairs, Repair{Kind: RepairBadOutput, ItemID: id})
			}
			for i, item := range items {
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
			sent, err := f.unique(items, calls, wired)
			if err != nil {
				return nil, nil, fmt.Errorf("project: item %s: %w", id, err)
			}
			turns = append(turns, f.assistant(items))
			if len(calls) == 0 {
				continue
			}
			var results []json.RawMessage
			for i, c := range calls {
				name := logged.take(c.id)
				paired[name] = true
				text, isError, repaired := outcome(s.calls[name], r)
				if repaired {
					repairs = append(repairs, Repair{Kind: RepairMissingOutput, ItemID: id, ToolCallID: name})
				}
				results = append(results, f.result(sent[i], text, isError))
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

// callNames gives each call an ID no call before it has. A provider's call IDs are
// only unique within a response, and some backends number them from zero every
// time, so the nth response to use an ID gets its own. An ID a model sends can look
// just like one made here, so a name that's taken is passed over. Names depend only
// on the calls before them, which keeps them the same in every later request.
type callNames struct {
	spell func(id event.ToolCallID, nth int) event.ToolCallID
	uses  map[event.ToolCallID]int
	taken map[event.ToolCallID]bool
}

func newCallNames(spell func(event.ToolCallID, int) event.ToolCallID) *callNames {
	return &callNames{spell: spell, uses: map[event.ToolCallID]int{}, taken: map[event.ToolCallID]bool{}}
}

func (n *callNames) take(id event.ToolCallID) event.ToolCallID {
	for {
		n.uses[id]++
		name := n.spell(id, n.uses[id])
		if !n.taken[name] {
			n.taken[name] = true
			return name
		}
	}
}

// logCallID is what a call goes by in the log.
func logCallID(id event.ToolCallID, nth int) event.ToolCallID {
	if nth <= 1 {
		return id
	}
	return event.ToolCallID(fmt.Sprintf("%s~%d", id, nth))
}

// wireCallID is what a call goes by in a request to a family that wants its IDs
// unique. Anthropic's IDs can't hold a ~.
func wireCallID(id event.ToolCallID, nth int) event.ToolCallID {
	if nth <= 1 {
		return id
	}
	return event.ToolCallID(fmt.Sprintf("%s_%d", id, nth))
}

// CallNames says what each call ID the log's responses have used goes by in the
// log, as of the latest response to use it.
func CallNames(entries []event.Entry) (map[event.ToolCallID]event.ToolCallID, error) {
	state := scan(entries)
	if state.prefix == nil {
		return nil, ErrNoPrefix
	}
	f, err := dialectOf(state.prefix.Family)
	if err != nil {
		return nil, err
	}
	logged := newCallNames(logCallID)
	names := map[event.ToolCallID]event.ToolCallID{}
	seen := make(map[event.ItemID]bool, len(state.final))
	for _, e := range entries {
		if seen[e.Item.ID] {
			continue
		}
		seen[e.Item.ID] = true
		body, ok := state.final[e.Item.ID].Body.(event.ModelOutput)
		if !ok {
			continue
		}
		items, _, err := clean(body.Items)
		if err != nil {
			return nil, err
		}
		calls, _, err := f.calls(items)
		if err != nil {
			return nil, err
		}
		for _, c := range calls {
			names[c.id] = logged.take(c.id)
		}
	}
	return names, nil
}

// clean drops what a response can't put in a request: a second call with one ID,
// which has no way to be answered, and anything speaking as someone other than the
// assistant. One such item would otherwise fail every later request of the session.
func clean(items []json.RawMessage) (kept []json.RawMessage, dropped bool, err error) {
	seen := map[string]bool{}
	kept = make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var fields struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			CallID string `json:"call_id"`
			Role   string `json:"role"`
		}
		if err := json.Unmarshal(item, &fields); err != nil {
			return nil, false, fmt.Errorf("malformed output item: %w", err)
		}
		call := ""
		switch fields.Type {
		case "tool_use":
			call = fields.ID
		case "function_call", "custom_tool_call":
			call = fields.CallID
		}
		if (call != "" && seen[call]) || (fields.Role != "" && fields.Role != "assistant") {
			dropped = true
			continue
		}
		seen[call] = call != ""
		kept = append(kept, item)
	}
	return kept, dropped, nil
}

// outcome is what the model is told about a call. repaired means nothing on
// the log says how it ended. A status this build doesn't know counts as that
// too, as it can't be read as a success.
func outcome(c event.ToolCall, r rules) (text string, isError, repaired bool) {
	output := string(wire(c.RawOutput))
	switch c.Status {
	case event.ToolCompleted:
		return output, false, false
	case event.ToolFailed:
		return r.ended(c.Status, output, r.failed), true, false
	case event.ToolCancelled:
		return r.ended(c.Status, output, r.cancelled), true, false
	case event.ToolUnknown:
		return r.ended(c.Status, output, r.unknown), true, false
	}
	return r.interrupted, true, true
}

// ended is the text of a call that didn't complete.
func (r rules) ended(status event.ToolStatus, output, empty string) string {
	switch head := r.status[status]; {
	case output == "":
		return empty
	case head == "":
		return output
	default:
		return head + "\n" + output
	}
}

func grantText(g event.FolderGrant) string {
	access := "read-only"
	if g.Access == event.AccessRW {
		access = "read-write"
	}
	// The paths themselves stay out: a repo wrote them, and this is a user turn.
	if n := len(g.ReadOnly); n > 0 {
		return fmt.Sprintf("Folder access changed: %s is now %s, except read-only paths inside it: %d.", g.Path, access, n)
	}
	return fmt.Sprintf("Folder access changed: %s is now %s.", g.Path, access)
}
