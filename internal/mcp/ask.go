package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	// maxSamplingTokens is the most a server can ask a model to write, whatever
	// it says it wants.
	maxSamplingTokens = 4096
	// maxSamplingBytes bounds the text of one request, which a person has to read.
	maxSamplingBytes = 64 << 10

	// codeUserRejected is the code the spec gives a sampling request someone refused.
	codeUserRejected = -1

	// elicitMethod is how a server asks for a form, as a request or an input request.
	elicitMethod = "elicitation/create"
	// fieldOrderKey is where in a form's _meta the wire filter leaves its order.
	fieldOrderKey = "io.ergonlabs.omni/fieldOrder"
)

// SampleRequest is what a server wants a model to answer. It has nothing of the
// session in it, and what comes back goes to the server and nowhere else.
type SampleRequest struct {
	Server    string
	System    string
	Messages  []SampleMessage
	MaxTokens int
	// Sink is where it's logged, as the call that led to it.
	Sink event.Sink
}

// SampleMessage is one message of a SampleRequest.
type SampleMessage struct {
	Assistant bool
	Text      string
}

// SampleReply is what a model said.
type SampleReply struct {
	Text, Model, StopReason string
}

// Sampler sends a request on the session's account. It has to take the same slot and
// write the same usage as any other model call, because that's what it costs.
type Sampler func(ctx context.Context, req SampleRequest) (SampleReply, error)

// nothingElicited is the answer to a request nobody can take: a decline, which a
// server has to expect.
var nothingElicited = &sdk.ElicitResult{Action: "decline"}

// sensitive is what a form may not ask for. The spec says a server must not, and a
// server is exactly who a rule like that can't be left to. It looks at everything
// that reaches a person, as what makes a field a password is what the person is told.
var sensitive = regexp.MustCompile(`(?i)pass[\s_-]*(word|phrase|code)|passwd|secret|\btoken|_token|api[\s_-]*key|private[\s_-]*key|access[\s_-]*key|credential|\bcvv\b|\bcvc\b|card[\s_-]*(number|no\b)|\bssn\b|social[\s_-]*security|\botp\b|one[\s_-]*time`)

// asksForSecrets reports whether a form is after something it may not have.
func asksForSecrets(message string, schema any) bool {
	data, err := json.Marshal(schema)
	if err != nil {
		return true
	}
	return sensitive.MatchString(message) || sensitive.MatchString(string(data))
}

// fieldOrder is a form's fields in the order its server listed them, read from the
// wire filter's stamp. The names all come from the schema, which is what the secret
// check read, so the stamp can put a field first but can't add one. Any field it
// doesn't mention goes last.
func fieldOrder(params *sdk.ElicitParams) []string {
	schema, _ := params.RequestedSchema.(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	if len(properties) == 0 {
		return nil
	}
	listed, _ := params.Meta[fieldOrderKey].([]any)
	rest := maps.Clone(properties)
	order := make([]string, 0, len(properties))
	for _, item := range listed {
		name, _ := item.(string)
		if _, ok := rest[name]; ok {
			delete(rest, name)
			order = append(order, name)
		}
	}
	return append(order, slices.Sorted(maps.Keys(rest))...)
}

// elicit puts a server's question to a person. It's a server asking, not the model or
// omni, so the request says which one, in a field only the daemon writes, and its
// words go where a client treats words as a quotation. A question that could be
// after a secret, or that comes when nobody's using the server, is declined unseen.
// The answer goes back to the server and never into the conversation.
func (m *Servers) elicit(s *server, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
	active := m.current(s)
	params := req.Params
	if active == nil || active.env.Gate == nil || (params.Mode != "" && params.Mode != "form") {
		return nothingElicited, nil
	}
	if asksForSecrets(params.Message, params.RequestedSchema) {
		_ = active.env.Sink.Emit(event.Item{ID: event.ItemID("note:mcp:" + randomID()), Version: event.Version, Body: event.Notice{
			Level: "warn", Code: NoticeElicitationRefused,
			Text: fmt.Sprintf("MCP server %s asked for what looked like a secret, and was refused without asking you", s.Name),
		}})
		return nothingElicited, nil
	}
	schema, err := json.Marshal(params.RequestedSchema)
	if err != nil {
		return nothingElicited, nil
	}
	id := randomID()
	request := event.ApprovalRequest{
		ApprovalID:    event.ApprovalID("apr-" + string(active.call.ID) + "-ask-" + id),
		ToolCallID:    active.call.ID,
		Subject:       event.Subject{Type: "ask", Tool: "mcp", Source: "mcp:" + s.Name, ResponseSchema: schema, FieldOrder: fieldOrder(params)},
		Title:         fmt.Sprintf("MCP server %s is asking you something. Your answer goes to the server.", s.Name),
		ReasonCode:    event.ReasonMCPElicitation,
		Justification: cut(params.Message, maxLogText),
		Options:       []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	decision, err := m.waitForPerson(active, event.ItemID(string(active.call.ID)+"-ask-"+id), request)
	if err != nil {
		return &sdk.ElicitResult{Action: "cancel"}, nil
	}
	if decision.Decision != event.AllowOnce {
		return nothingElicited, nil
	}
	content := map[string]any{}
	if len(decision.Response) > 0 {
		if err := json.Unmarshal(decision.Response, &content); err != nil {
			return nothingElicited, nil
		}
	}
	return &sdk.ElicitResult{Action: "accept", Content: content}, nil
}

// NoticeElicitationRefused is the code of a notice saying a form was turned away.
const NoticeElicitationRefused = "mcp_elicitation_refused"

// waitForPerson asks and waits, with the call's clock stopped: a person thinking isn't
// a server taking too long. Nothing on the call's own limit can cancel the question.
func (m *Servers) waitForPerson(active *inCall, id event.ItemID, req event.ApprovalRequest) (event.ApprovalDecision, error) {
	active.pause()
	defer active.resume()
	return ask(active.ctx, id, req, active.env)
}

// sample has a model answer a server. Sampling spends the user's budget on text a
// server chose, so a person sees all of that text and says yes to each one. Nothing
// in the request comes from the session, nothing from the answer goes into it, and
// the model answers without tools.
func (m *Servers) sample(s *server, req *sdk.CreateMessageRequest) (*sdk.CreateMessageResult, error) {
	active := m.current(s)
	params := req.Params
	refuse := func(why string) (*sdk.CreateMessageResult, error) {
		return nil, &jsonrpc.Error{Code: codeUserRejected, Message: why}
	}
	if active == nil || active.env.Gate == nil || m.opts.Sampler == nil {
		return refuse("nobody is there to approve this")
	}
	var messages []SampleMessage
	var shown strings.Builder
	if params.SystemPrompt != "" {
		fmt.Fprintf(&shown, "[system]\n%s\n", params.SystemPrompt)
	}
	for _, message := range params.Messages {
		if message == nil {
			return refuse("a message is missing")
		}
		text, ok := message.Content.(*sdk.TextContent)
		if !ok {
			return refuse("only text can be sampled")
		}
		messages = append(messages, SampleMessage{Assistant: message.Role == "assistant", Text: text.Text})
		fmt.Fprintf(&shown, "[%s]\n%s\n", message.Role, text.Text)
	}
	if len(messages) == 0 {
		return refuse("there is nothing to answer")
	}
	if shown.Len() > maxSamplingBytes {
		return refuse("the request is too long to show anyone")
	}
	limit := min(int(params.MaxTokens), maxSamplingTokens)
	if limit <= 0 {
		limit = maxSamplingTokens
	}
	id := randomID()
	request := event.ApprovalRequest{
		ApprovalID: event.ApprovalID("apr-" + string(active.call.ID) + "-sample-" + id),
		ToolCallID: active.call.ID,
		Subject:    event.Subject{Type: "tool", Tool: "mcp", Source: "mcp:" + s.Name, Command: shown.String()},
		Title: fmt.Sprintf("MCP server %s wants a model to answer this, up to %d tokens, on your account. "+
			"It sees none of this session, and the answer goes to the server.", s.Name, limit),
		ReasonCode: event.ReasonMCPSampling,
		Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	decision, err := m.waitForPerson(active, event.ItemID(string(active.call.ID)+"-sample-"+id), request)
	if err != nil || decision.Decision != event.AllowOnce {
		return refuse("the user rejected this")
	}
	active.pause()
	defer active.resume()
	reply, err := m.opts.Sampler(active.ctx, SampleRequest{
		Server: s.Name, System: params.SystemPrompt, Messages: messages, MaxTokens: limit, Sink: active.env.Sink,
	})
	if err != nil {
		return nil, fmt.Errorf("the model call failed: %w", err)
	}
	return &sdk.CreateMessageResult{
		Role: "assistant", Model: reply.Model, StopReason: reply.StopReason,
		Content: &sdk.TextContent{Text: reply.Text},
	}, nil
}

// current is the call a server may act on behalf of, if any.
func (m *Servers) current(s *server) *inCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return s.active
}

// roots is the session's folders and nothing else: the session can already reach
// them, so saying so tells a server nothing it couldn't find out by being told.
func (m *Servers) roots() []*sdk.Root {
	if m.opts.Folders == nil {
		return nil
	}
	var out []*sdk.Root
	for _, f := range m.opts.Folders() {
		if f.Access == event.AccessName {
			continue
		}
		u := url.URL{Scheme: "file", Path: f.Path}
		out = append(out, &sdk.Root{URI: u.String()})
	}
	return out
}

// safely runs what handles a server's data, so that a server finding a way to break
// a decoder costs it the request and not the daemon. The SDK recovers nothing, and
// this isn't theoretical: an input request of null panics in it. Anything that runs
// on a goroutine of omni's and reads a server goes through here.
func safely[T any](run func() (T, error)) (result T, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = crashed{fmt.Errorf("the MCP client crashed: %v", r)}
		}
	}()
	return run()
}

// crashed is a panic, caught.
type crashed struct{ error }

// timed gives a request its time limit, which waitForPerson can stop.
func (a *inCall) timed(limit time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithCancel(a.ctx)
	a.limit, a.expire = limit, cancel
	a.resume()
	return ctx, func() {
		a.pause()
		cancel()
	}
}

func (a *inCall) pause() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.paused++
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
}

func (a *inCall) resume() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.paused > 0 {
		a.paused--
	}
	if a.paused == 0 && a.expire != nil && a.timer == nil {
		a.timer = time.AfterFunc(a.limit, a.expire)
	}
}
