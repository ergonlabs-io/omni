package loop

import (
	"context"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// sampleCall marks the model call of a server's sampling request.
const sampleCall = ":sample:"

// sample answers a server. It's a model call like any other as far as money goes: it
// takes a slot, and its model_call and usage land on the log. As far as the session
// goes it never happened. The request is built from what the server sent, the
// response isn't logged as output, and there's nothing to project into a later
// request, so neither can reach the conversation. It runs once, because every try
// is on an approval someone gave for one.
func (s *Session) sample(ctx context.Context, req mcp.SampleRequest) (mcp.SampleReply, error) {
	s.mu.Lock()
	var turn event.TurnID
	if s.turn != nil {
		turn = s.turn.id
	}
	s.mu.Unlock()
	messages := make([]project.SampleMessage, len(req.Messages))
	for i, m := range req.Messages {
		messages[i] = project.SampleMessage{Assistant: m.Assistant, Text: m.Text}
	}
	built, err := project.Sample(s.family, s.model, req.System, messages, req.MaxTokens)
	if err != nil {
		return mcp.SampleReply{}, err
	}
	ref, err := s.cfg.Requests.PutRequest(built.Thread, built.Body)
	if err == nil {
		err = s.cfg.Requests.Sync(ref)
	}
	if err != nil {
		return mcp.SampleReply{}, s.fail(fmt.Errorf("loop: store request: %w", err))
	}
	slot, err := s.take(ctx, turn)
	if err != nil {
		return mcp.SampleReply{}, err
	}
	id := event.ItemID("call:" + string(turn) + sampleCall + randomID())
	record := built.ModelCall(ref)
	record.QueueMs = slot.Queued().Milliseconds()
	if _, err := s.add(turn, id, record); err != nil {
		slot.Release()
		return mcp.SampleReply{}, err
	}
	res, err := s.attempt(ctx, turn, 0, 1, built, slot)
	if logErr := s.settle(ctx, turn, id, record, res, err); logErr != nil {
		return mcp.SampleReply{}, logErr
	}
	if err != nil {
		return mcp.SampleReply{}, err
	}
	return mcp.SampleReply{Text: res.text.String(), Model: s.model, StopReason: stopReason(res.done)}, nil
}

// stopReason is a response's end in the words MCP uses.
func stopReason(done *provider.Done) string {
	if done == nil {
		return ""
	}
	switch done.StopReason {
	case provider.StopEnd:
		return "endTurn"
	case provider.StopMaxTokens:
		return "maxTokens"
	}
	return done.StopReason
}
