package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const (
	// maxLogNotices is how many log lines one connection can put on the session's
	// log. Past it a server is only talking to itself.
	maxLogNotices = 200
	maxLogText    = 500
	keepAlive     = 30 * time.Second // often enough to find a dead peer
)

// options is what omni offers one server. Only what a person or the session can
// back up is declared, and each handler is on the path that keeps it honest.
func (m *Servers) options(s *server) *sdk.ClientOptions {
	changed := func() { m.changed(s) }
	return &sdk.ClientOptions{
		Capabilities: m.capabilities(),
		KeepAlive:    keepAlive,
		ElicitationHandler: func(_ context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
			return safely(func() (*sdk.ElicitResult, error) { return m.elicit(s, req) })
		},
		CreateMessageHandler: func(_ context.Context, req *sdk.CreateMessageRequest) (*sdk.CreateMessageResult, error) {
			return safely(func() (*sdk.CreateMessageResult, error) { return m.sample(s, req) })
		},
		ToolListChangedHandler:     func(context.Context, *sdk.ToolListChangedRequest) { changed() },
		PromptListChangedHandler:   func(context.Context, *sdk.PromptListChangedRequest) { changed() },
		ResourceListChangedHandler: func(context.Context, *sdk.ResourceListChangedRequest) { changed() },
		ResourceUpdatedHandler: func(_ context.Context, req *sdk.ResourceUpdatedNotificationRequest) {
			m.updatedResource(s, req.Params.URI)
		},
		LoggingMessageHandler: func(_ context.Context, req *sdk.LoggingMessageRequest) {
			m.logged(s, req.Params)
		},
		ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) {
			m.progress(s, req.Params)
		},
	}
}

// offerTo is everything a new connection to a server gets.
func (m *Servers) offerTo(s *server) offer {
	return offer{m.options(s), m.roots(), func(rpc requester) follower { return follower{m, s, rpc} }, m.opts.Record}
}

// capabilities is what omni tells a server it can do. Form elicitation alone, as URL
// mode exists for what mustn't pass through a client, and that's credentials. Sampling
// has no tools and no context. Roots don't change while a session runs.
func (m *Servers) capabilities() *sdk.ClientCapabilities {
	caps := &sdk.ClientCapabilities{
		Elicitation: &sdk.ElicitationCapabilities{Form: &sdk.FormElicitationCapabilities{}},
	}
	if m.opts.Sampler != nil {
		caps.Sampling = &sdk.SamplingCapabilities{}
	}
	if m.opts.Folders != nil {
		caps.RootsV2 = &sdk.RootCapabilities{}
	}
	caps.AddExtension(tasksExtension, map[string]any{})
	return caps
}

// startLogging asks a server for its logs, which only some revisions need asking.
func (c *client) startLogging(ctx context.Context) {
	if caps := c.capabilities(); caps == nil || caps.Logging == nil || c.protocol() >= modernRevision {
		return
	}
	_ = c.session.SetLoggingLevel(ctx, &sdk.SetLoggingLevelParams{Level: "info"})
}

// logged puts what a server logs where a person can read it. It never goes in front
// of a model, and a server that goes on and on soon stops being heard.
func (m *Servers) logged(s *server, params *sdk.LoggingMessageParams) {
	m.mu.Lock()
	active, conn := s.recent, s.conn
	allowed := conn != nil && active != nil && conn.logged < maxLogNotices
	if allowed {
		conn.logged++
	}
	m.mu.Unlock()
	if !allowed {
		return
	}
	data, err := json.Marshal(params.Data)
	if err != nil {
		return
	}
	text := fmt.Sprintf("MCP server %s logged %s: %s", s.Name, cut(string(params.Level), 20), cut(string(data), maxLogText))
	_ = active.env.Sink.Emit(event.Item{ID: event.ItemID("note:mcp:" + randomID()), Version: event.Version,
		Body: event.Notice{Level: "info", Code: NoticeLog, Text: text}})
}

// NoticeLog is the code of a notice holding a line of a server's log.
const NoticeLog = "mcp_log"

// progress shows how a call is getting on. It is a preview, and goes no further.
// Notifications are handled apart from responses, so one can land just after its
// call has returned, which is why this looks at the latest call and not the running
// one, and why it checks the token.
func (m *Servers) progress(s *server, params *sdk.ProgressNotificationParams) {
	m.mu.Lock()
	active := s.recent
	m.mu.Unlock()
	if active == nil || params.ProgressToken != string(active.call.ID) {
		return
	}
	text := cut(params.Message, maxDescription)
	if text == "" {
		text = fmt.Sprintf("%g", params.Progress)
		if params.Total > 0 {
			text += fmt.Sprintf(" of %g", params.Total)
		}
	}
	active.env.Sink.EmitDelta(event.Delta{ItemID: tools.CallItemID(active.call.ID), Field: "progress", Text: text})
}

func (m *Servers) updatedResource(s *server, uri string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.subscribed[uri] {
		if s.updated == nil {
			s.updated = map[string]bool{}
		}
		s.updated[uri] = true
	}
}

// What an approval is about, past the server's name, when that isn't a tool. A colon
// can't be in a tool's name, so an answer about one of these can't reach a tool.
const (
	keyStart      = "/:start"
	keyResources  = "/:resources"
	keySubscribe  = "/:subscribe"
	keyPrompts    = "/:prompts/"
	keyCompletion = "/:completion"
)

// read gets a resource. All of it is the server's, however it is labelled.
func (m *Servers) read(ctx context.Context, call tools.Call, s *server, conn *connection, in input, env tools.Env) (tools.Result, error) {
	title := fmt.Sprintf("Let MCP server %s read a resource.", s.Name)
	subject := s.Name + " read " + in.Resource
	if err := m.approve(ctx, call, s, in, env, s.Name+keyResources, in.Resource, title, subject, "reading that resource"); err != nil {
		return tools.Result{}, err
	}
	callCtx, stop := m.current(s).timed(s.callLimit())
	defer stop()
	res, err := conn.client.session.ReadResource(callCtx, &sdk.ReadResourceParams{URI: in.Resource})
	if err := m.signInFor(s, conn, err, env); err != nil {
		return tools.Result{}, err
	}
	if err := m.heard(s, env); err != nil {
		return tools.Result{}, err
	}
	if text, ok := answered(err); ok {
		return tools.Result{}, refused("%s refused: %s", s.Name, cut(text, 500))
	}
	if err != nil {
		conn.client.settle(callCtx)
		return tools.Result{}, refused("%s did not answer: %v", s.Name, err)
	}
	m.mu.Lock()
	delete(s.updated, in.Resource)
	m.mu.Unlock()
	var parts []string
	for _, r := range res.Contents {
		if r != nil {
			parts = append(parts, m.resource(r))
		}
	}
	return m.reply(parts, false)
}

// subscribe follows a resource, or stops. It opens something that lasts, so it asks.
func (m *Servers) subscribe(ctx context.Context, call tools.Call, s *server, conn *connection, in input, env tools.Env) (tools.Result, error) {
	if caps := conn.client.capabilities(); caps == nil || caps.Resources == nil || !caps.Resources.Subscribe {
		return tools.Result{}, refused("%s doesn't offer subscriptions", s.Name)
	}
	title := fmt.Sprintf("Let MCP server %s tell this session when a resource changes.", s.Name)
	if err := m.approve(ctx, call, s, in, env, s.Name+keySubscribe, in.Resource, title, s.Name+" subscribe "+in.Resource, "following that resource"); err != nil {
		return tools.Result{}, err
	}
	callCtx, stop := m.current(s).timed(s.callLimit())
	defer stop()
	var err error
	if *in.Subscribe {
		m.mu.Lock()
		if len(s.subscribed) >= maxSubscriptions {
			m.mu.Unlock()
			return tools.Result{}, refused("a server can have %d subscriptions at once", maxSubscriptions)
		}
		if s.subscribed == nil {
			s.subscribed = map[string]bool{}
		}
		s.subscribed[in.Resource] = true
		m.mu.Unlock()
		err = conn.client.session.Subscribe(callCtx, &sdk.SubscribeParams{URI: in.Resource})
		if err == nil && conn.client.protocol() >= "2026-07-28" {
			// There the SDK returns once the request is sent. Saying it is followed
			// before the server agrees would lose an update made in between.
			conn.client.waitAck(callCtx, in.Resource)
			if callCtx.Err() != nil {
				err = callCtx.Err()
			}
		}
	} else {
		conn.client.forgetAck(in.Resource)
		err = conn.client.session.Unsubscribe(callCtx, &sdk.UnsubscribeParams{URI: in.Resource})
	}
	if !*in.Subscribe || err != nil {
		conn.client.forgetAck(in.Resource)
		m.mu.Lock()
		delete(s.subscribed, in.Resource)
		delete(s.updated, in.Resource)
		m.mu.Unlock()
	}
	if err := m.signInFor(s, conn, err, env); err != nil {
		return tools.Result{}, err
	}
	if err := m.heard(s, env); err != nil {
		return tools.Result{}, err
	}
	if text, ok := answered(err); ok {
		return tools.Result{}, refused("%s refused: %s", s.Name, cut(text, 500))
	}
	if err != nil {
		conn.client.settle(callCtx)
		return tools.Result{}, refused("%s did not answer: %v", s.Name, err)
	}
	return success(struct {
		Resource   string `json:"resource"`
		Subscribed bool   `json:"subscribed"`
	}{in.Resource, *in.Subscribe})
}

// maxSubscriptions bounds the streams one server can have open on a modern
// connection, where each subscription has its own.
const maxSubscriptions = 32

// prompt gets a prompt. A person may have asked for it, but what comes back is what
// a server wrote, so it goes to the model as a tool result like anything else.
func (m *Servers) prompt(ctx context.Context, call tools.Call, s *server, conn *connection, in input, env tools.Env) (tools.Result, error) {
	if err := m.offered(conn, in); err != nil {
		return tools.Result{}, err
	}
	args := map[string]string{}
	if in.Arguments != nil {
		if err := json.Unmarshal(in.Arguments, &args); err != nil {
			return tools.Result{}, refused("a prompt's arguments are strings")
		}
	}
	title := fmt.Sprintf("Let MCP server %s supply its prompt %s.", in.Server, in.Prompt)
	subject := in.Server + " prompt " + in.Prompt + " " + string(in.Arguments)
	if err := m.approve(ctx, call, s, in, env, in.Server+keyPrompts+in.Prompt, "", title, subject, "that prompt"); err != nil {
		return tools.Result{}, err
	}
	callCtx, stop := m.current(s).timed(s.callLimit())
	defer stop()
	res, err := conn.client.session.GetPrompt(callCtx, &sdk.GetPromptParams{Name: in.Prompt, Arguments: args})
	if err := m.signInFor(s, conn, err, env); err != nil {
		return tools.Result{}, err
	}
	if err := m.heard(s, env); err != nil {
		return tools.Result{}, err
	}
	if text, ok := answered(err); ok {
		return tools.Result{}, refused("%s refused: %s", in.Server, cut(text, 500))
	}
	if err != nil {
		conn.client.settle(callCtx)
		return tools.Result{}, refused("%s did not answer: %v", in.Server, err)
	}
	return m.reply(m.promptText(res), false)
}

// offered refuses a prompt its server didn't list. The name is the model's until it
// matches one that was, and only then is it fit to put in front of a person.
func (m *Servers) offered(conn *connection, in input) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.ContainsFunc(conn.catalog.prompts, func(p promptDef) bool { return p.Name == in.Prompt }) {
		return refused("%s has no prompt called %q: mcp with server %q lists them", in.Server, in.Prompt, in.Server)
	}
	return nil
}

// complete asks for suggestions. It's a lookup, but what's typed so far still goes
// to the server, so it counts as using it.
func (m *Servers) complete(ctx context.Context, call tools.Call, s *server, conn *connection, in input, env tools.Env) (tools.Result, error) {
	// The capability came in with 2025-03-26. Before it a server could only be asked.
	if caps := conn.client.capabilities(); conn.client.protocol() >= "2025-03-26" && (caps == nil || caps.Completions == nil) {
		return tools.Result{}, refused("%s doesn't offer completion", in.Server)
	}
	ref := &sdk.CompleteReference{Type: "ref/prompt", Name: in.Prompt}
	if in.Prompt == "" {
		if in.Resource == "" {
			return tools.Result{}, refused("complete needs a prompt or a resource template")
		}
		ref = &sdk.CompleteReference{Type: "ref/resource", URI: in.Resource}
	} else if err := m.offered(conn, in); err != nil {
		return tools.Result{}, err
	}
	var known map[string]string
	if in.Arguments != nil {
		if err := json.Unmarshal(in.Arguments, &known); err != nil {
			return tools.Result{}, refused("arguments already chosen are strings")
		}
	}
	title := fmt.Sprintf("Let MCP server %s suggest values.", in.Server)
	subject := strings.Join(strings.Fields(in.Server+" complete "+in.Prompt+" "+in.Resource+" "+in.Complete+" "+in.Value), " ")
	if err := m.approve(ctx, call, s, in, env, in.Server+keyCompletion, in.Resource, title, subject, "that lookup"); err != nil {
		return tools.Result{}, err
	}
	callCtx, stop := m.current(s).timed(s.callLimit())
	defer stop()
	params := &sdk.CompleteParams{Ref: ref, Argument: sdk.CompleteParamsArgument{Name: in.Complete, Value: in.Value}}
	if known != nil {
		params.Context = &sdk.CompleteContext{Arguments: known}
	}
	res, err := conn.client.session.Complete(callCtx, params)
	if err := m.signInFor(s, conn, err, env); err != nil {
		return tools.Result{}, err
	}
	if err := m.heard(s, env); err != nil {
		return tools.Result{}, err
	}
	if text, ok := answered(err); ok {
		return tools.Result{}, refused("%s refused: %s", in.Server, cut(text, 500))
	}
	if err != nil {
		conn.client.settle(callCtx)
		return tools.Result{}, refused("%s did not answer: %v", in.Server, err)
	}
	return m.clipped(struct {
		Values  []string `json:"values"`
		Total   int      `json:"total,omitempty"`
		HasMore bool     `json:"hasMore,omitempty"`
	}{res.Completion.Values, res.Completion.Total, res.Completion.HasMore})
}
