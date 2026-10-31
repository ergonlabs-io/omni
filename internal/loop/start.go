package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Prepare gets a session ready for input: it builds the tools and, the first time,
// freezes the prefix and logs what the model needs to know about where it is. It
// can run any number of times.
func (s *Session) Prepare(ctx context.Context) error {
	entries, err := s.cfg.Log.Read(ctx, 0, 0)
	if err != nil {
		return err
	}
	var prefix *event.ContextPrefix
	for _, e := range entries {
		if p, ok := e.Item.Body.(event.ContextPrefix); ok {
			prefix = &p
		}
	}
	if prefix != nil {
		// The log decides what a session is, not whoever is running it now.
		if prefix.Family != s.family {
			return fmt.Errorf("loop: session %s is a %s session, and the provider is %s", s.cfg.Meta.ID, prefix.Family, s.family)
		}
		if s.model == "" || s.model == prefix.Model {
			s.model = prefix.Model
			s.tools = s.build()
			return nil
		}
		// Only a fork names a model its log doesn't: the prefix came with the copy.
		s.tools = s.build()
		return s.freeze(ctx, prefix.System, prefix.Params, "forked to "+s.model)
	}

	if s.model == "" {
		return fmt.Errorf("loop: session %s has no model", s.cfg.Meta.ID)
	}
	s.tools = s.build()
	params, err := json.Marshal(struct {
		MaxTokens int `json:"max_tokens,omitempty"`
	}{s.maxTokens()})
	if err != nil {
		return err
	}
	if err := s.freeze(ctx, systemPrompt, params, ""); err != nil {
		return err
	}
	return s.refresh(ctx, "")
}

// freeze logs a prefix for the session's model. The tools are rendered for it,
// as the model decides what the edit tool looks like.
func (s *Session) freeze(ctx context.Context, system string, params []byte, reason string) error {
	item, err := project.Freeze(project.Spec{
		Family:   s.family,
		Model:    s.model,
		System:   system,
		Tools:    Specs(s.tools, s.model),
		Params:   params,
		CacheKey: string(s.cfg.Meta.ID),
		Reason:   reason,
	})
	if err != nil {
		return err
	}
	_, err = s.cfg.Log.Append(ctx, s.cfg.Lease.Epoch(), item)
	return err
}

// maxTokens is the response limit. Only Anthropic requires one in the request.
func (s *Session) maxTokens() int {
	if s.family == "anthropic" {
		return s.lim.MaxTokens
	}
	return 0
}

const (
	environmentItem  = "context:environment:"
	instructionsItem = "context:instructions:"
)

// refresh logs what has changed about the world the model is working in. All of
// it goes in the tail as system input: the prefix never changes, so this can't
// cost the cache, and each block is logged only when it differs from the last.
func (s *Session) refresh(ctx context.Context, turn event.TurnID) error {
	entries, err := s.cfg.Log.Read(ctx, 0, 0)
	if err != nil {
		return err
	}
	// A turn is unique, and a session's first refresh has none.
	suffix := string(turn)
	if suffix == "" {
		suffix = strconv.FormatUint(lastSeq(entries), 10)
	}
	date := s.cfg.Now().UTC().Format(time.DateOnly)
	if err := s.block(turn, entries, environmentItem, suffix, environment(s.workspace, date)); err != nil {
		return err
	}

	found, err := loadInstructions(s.workspace, s.cfg.Sandbox.CheckRead)
	if err != nil {
		// Instructions are advice. Losing them is worth saying, not stopping for.
		return s.warn(turn, "could not read project instructions: "+err.Error())
	}
	before := prior(entries, instructionsItem)
	if found.text == "" {
		found.text = noInstructions
	}
	if before == "" && found.text == noInstructions {
		return nil
	}
	if err := s.block(turn, entries, instructionsItem, suffix, found.text); err != nil {
		return err
	}
	if found.truncated && before != found.text {
		return s.warn(turn, fmt.Sprintf("project instructions were cut at %d bytes", maxInstructionBytes))
	}
	return nil
}

func (s *Session) warn(turn event.TurnID, text string) error {
	_, err := s.notify(turn, "warn", NoticeInstructions, text)
	return err
}

// block logs a context block if it differs from the block's latest.
func (s *Session) block(turn event.TurnID, entries []event.Entry, name, suffix, text string) error {
	if prior(entries, name) == text {
		return nil
	}
	_, err := s.add(turn, event.ItemID(name+suffix), event.UserMessage{
		Content: []event.Part{{Type: event.PartText, Text: text}},
		Source:  event.SourceSystem,
	})
	return err
}

// prior is the text of the latest item whose ID starts with prefix.
func prior(entries []event.Entry, prefix string) string {
	for i := len(entries) - 1; i >= 0; i-- {
		id := string(entries[i].Item.ID)
		if len(id) >= len(prefix) && id[:len(prefix)] == prefix {
			if m, ok := entries[i].Item.Body.(event.UserMessage); ok && len(m.Content) > 0 {
				return m.Content[0].Text
			}
		}
	}
	return ""
}

// recover closes what a dead writer left open. A call with no outcome may have
// run, so nothing here runs it again. One that could have changed anything is
// unknown, and the model is told to check before repeating it; the rest are
// cancelled. A call still waiting on an approval is the exception: it can't have
// run, and its request ends here, because nothing is waiting for the answer. If
// the session won't carry on by itself, the turn is closed too.
func (s *Session) recover(entries []event.Entry, resume bool) error {
	waiting := map[event.ToolCallID]bool{}
	for _, r := range Unanswered(entries) {
		if err := s.endRequest("", r, event.ReasonSessionStopped); err != nil {
			return err
		}
		waiting[r.ToolCallID] = true
	}

	latest := map[event.ToolCallID]event.ToolCall{}
	var order []event.ToolCallID
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ToolCall); ok {
			if _, seen := latest[c.ToolCallID]; !seen {
				order = append(order, c.ToolCallID)
			}
			latest[c.ToolCallID] = c
		}
	}

	for _, id := range order {
		c := latest[id]
		if !open(c.Status) {
			continue
		}
		done := time.Now().UnixMilli()
		c.CompletedAtMs = &done
		if waiting[id] {
			c.Status = event.ToolCancelled
			c.RawOutput, _ = json.Marshal(struct {
				Error string `json:"error"`
			}{"not run: the session stopped while this waited for approval"})
			if _, err := s.add("", tools.CallItemID(id), c); err != nil {
				return err
			}
			continue
		}
		if s.effectOf(c) == tools.ReadOnly {
			c.Status = event.ToolCancelled
			if _, err := s.add("", tools.CallItemID(id), c); err != nil {
				return err
			}
			continue
		}
		c.Status = event.ToolUnknown
		if _, err := s.add("", tools.CallItemID(id), c); err != nil {
			return err
		}
		text := fmt.Sprintf("%s (%s) was running when the session stopped, and may have taken effect. It will not be run again.", c.Tool, c.Title)
		if _, err := s.notify("", "warn", NoticeOutcomeUnknown, text); err != nil {
			return err
		}
	}

	if !resume && turnOpen(entries) {
		_, err := s.notify("", "warn", NoticeTurnFailed, "the session stopped during this turn")
		return err
	}
	return nil
}

func (s *Session) effectOf(c event.ToolCall) tools.Effect {
	tool, ok := s.tools[c.Tool]
	if !ok {
		return tools.External
	}
	return tool.Classify(c.RawInput)
}

// turnOpen reports whether the log stops inside a turn.
func turnOpen(entries []event.Entry) bool {
	inside := false
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeTurnStarted:
				inside = true
			case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
				inside = false
			}
		}
	}
	return inside
}
