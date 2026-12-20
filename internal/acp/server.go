package acp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/describe"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Server holds only connection-scoped transport state and log cursors.
type Server struct {
	Backend Backend
	Version string
	// Logf, if set, is told what went wrong that the editor isn't: stdout is the
	// protocol's, so it writes elsewhere (omni acp: stderr).
	Logf        func(format string, args ...any)
	out         io.Writer
	writeMu     sync.Mutex
	mu          sync.Mutex
	initialized bool
	sessions    map[event.SessionID]*session
	replies     map[string]chan message
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}
type session struct {
	mu     sync.Mutex
	cursor uint64
	prompt *turnWait
	err    error
}
type turnWait struct {
	from   uint64
	result chan turnResult
}
type turnResult struct {
	reason string
	err    error
}

// Serve handles one JSON message per line. Parse errors consume only that line.
// The reader remains available while prompts and permission requests are pending.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.ctx, s.cancel = context.WithCancel(ctx)
	defer func() { s.cancel(); s.wg.Wait() }()
	s.out = out
	s.sessions = map[event.SessionID]*session{}
	s.replies = map[string]chan message{}
	lines := readLines(s.ctx, in)
	for {
		var line inputLine
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case next, ok := <-lines:
			if !ok {
				return nil
			}
			line = next
		}
		if line.err != nil {
			return line.err
		}
		raw := line.raw

		var m message
		if !json.Valid(raw) {
			if err := s.send(message{ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}}); err != nil {
				s.cancel()
				s.wg.Wait()
				return err
			}
			continue
		}
		if err := json.Unmarshal(raw, &m); err != nil || m.JSONRPC != "2.0" || !validID(m.ID) || (m.Method == "" && (len(m.ID) == 0 || (len(m.Result) > 0) == (m.Error != nil))) || (m.Method != "" && (len(m.Result) > 0 || m.Error != nil)) {
			_ = s.send(message{ID: json.RawMessage("null"), Error: &rpcError{-32600, "invalid JSON-RPC request"}})
			continue
		}
		if m.Method == "" {
			s.mu.Lock()
			ch := s.replies[string(m.ID)]
			s.mu.Unlock()
			if ch != nil {
				select {
				case ch <- m:
				default:
				}
			}
			continue
		}
		// Initialization is local and serialized with input, including pipelined input.
		if m.Method == "initialize" {
			result, err := s.initialize(m.Params)
			s.respond(m, result, err)
			continue
		}
		s.wg.Add(1)
		go func() { defer s.wg.Done(); result, err := s.handle(m); s.respond(m, result, err) }()
	}
}
func validID(id json.RawMessage) bool {
	if len(id) == 0 {
		return true
	}
	var v any
	if json.Unmarshal(id, &v) != nil {
		return false
	}
	switch v.(type) {
	case nil, string, float64:
		return true
	}
	return false
}
func (s *Server) send(m message) error {
	m.JSONRPC = "2.0"
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := json.NewEncoder(s.out).Encode(m)
	if err != nil {
		s.cancel()
	}
	return err
}
func (s *Server) respond(m message, result any, errs ...error) {
	if len(m.ID) == 0 {
		return
	}
	var err error
	if len(errs) > 0 {
		err = errs[0]
	}
	reply := message{ID: m.ID}
	if err != nil {
		var rpc *rpcError
		if !errors.As(err, &rpc) {
			rpc = &rpcError{-32000, err.Error()}
		}
		reply.Error = rpc
	} else {
		reply.Result, _ = json.Marshal(result)
	}
	_ = s.send(reply)
}
func (s *Server) initialize(raw json.RawMessage) (any, error) {
	p, err := params[struct {
		ProtocolVersion    int             `json:"protocolVersion"`
		ClientCapabilities json.RawMessage `json:"clientCapabilities"`
	}](raw)
	if err != nil {
		return nil, err
	}
	v, err := negotiate(p.ProtocolVersion, p.ClientCapabilities)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initialized {
		return nil, invalid("already initialized")
	}
	s.initialized = true
	return map[string]any{"protocolVersion": v, "agentInfo": map[string]string{"name": "omni", "version": s.Version}, "agentCapabilities": map[string]any{"loadSession": true, "promptCapabilities": map[string]bool{"image": false, "audio": false, "embeddedContext": false}, "mcpCapabilities": map[string]bool{"http": false, "sse": false}, "sessionCapabilities": map[string]any{"list": map[string]any{}}}}, nil
}
func (s *Server) handle(m message) (any, error) {
	s.mu.Lock()
	ready := s.initialized
	s.mu.Unlock()
	if !ready {
		return nil, &rpcError{-32002, "initialize first"}
	}
	switch m.Method {
	case "session/new", "session/load", "session/list", "session/prompt", "session/cancel":
	case "session/set_config_option":
		return s.setConfigOption(m.Params)
	default:
		return nil, &rpcError{-32601, "method not found: " + m.Method}
	}
	p, err := params[sessionParams](m.Params)
	if err != nil {
		return nil, err
	}
	switch m.Method {
	case "session/new":
		if !filepath.IsAbs(p.CWD) {
			return nil, invalid("cwd must be absolute")
		}
		if len(p.MCPServers) > 0 {
			return nil, invalid("editor MCP servers are unsupported; configure trusted servers in omni")
		}
		var result api.SessionResult
		if err = s.Backend.Call(s.ctx, "session.create", api.CreateSessionParams{ClientMsgID: rand.Text(), Path: p.CWD}, &result); err != nil {
			return nil, err
		}
		if err = s.load(result.Session.ID, result.Session.LastSeq); err != nil {
			return nil, err
		}
		return map[string]any{"sessionId": result.Session.ID, "configOptions": s.optionsOrNone(result.Session.ID)}, nil
	case "session/list":
		q, err := params[struct {
			CWD    string `json:"cwd"`
			Cursor string `json:"cursor"`
		}](m.Params)
		if err != nil {
			return nil, err
		}
		var result api.ListSessionsResult
		if err = s.Backend.Call(s.ctx, "session.list", api.ListSessionsParams{Cursor: q.Cursor}, &result); err != nil {
			return nil, err
		}
		rows := make([]map[string]any, 0, len(result.Sessions))
		for _, r := range result.Sessions {
			cwd := ""
			if len(r.Folders) > 0 {
				cwd = r.Folders[0].Path
			}
			if q.CWD != "" && cwd != q.CWD {
				continue
			}
			title := r.Title.Text
			if title == "" {
				title = r.Name
			}
			if title == "" {
				title = string(r.ID)
			}
			rows = append(rows, map[string]any{"sessionId": r.ID, "cwd": cwd, "title": title, "updatedAt": time.UnixMilli(r.LastActivityAtMs).UTC().Format(time.RFC3339Nano)})
		}
		out := map[string]any{"sessions": rows}
		if result.NextCursor != "" {
			out["nextCursor"] = result.NextCursor
		}
		return out, nil
	case "session/load":
		if p.SessionID == "" {
			return nil, invalid("sessionId is required")
		}
		if len(p.MCPServers) > 0 {
			return nil, invalid("editor MCP servers are unsupported")
		}
		if err = s.load(p.SessionID, p.Meta.Cursor); err != nil {
			return nil, err
		}
		return map[string]any{"configOptions": s.optionsOrNone(p.SessionID)}, nil
	case "session/prompt":
		return s.prompt(p)
	case "session/cancel":
		if err = s.native(p.SessionID); err != nil {
			return nil, err
		}
		// ACP cancel stops a turn, not the session. The log supplies cancelled.
		var result api.Empty
		err = s.Backend.Call(s.ctx, "session.interrupt", api.InterruptParams{SessionID: p.SessionID, ClientMsgID: rand.Text()}, &result)
		return struct{}{}, err
	}
	panic("unreachable")
}
func (s *Server) native(id event.SessionID) error {
	if id == "" {
		return invalid("sessionId is required")
	}
	var got api.SessionResult
	if err := s.Backend.Call(s.ctx, "session.get", api.SessionRef{SessionID: id}, &got); err != nil {
		return err
	}
	if got.Session.Kind != api.NativeKind {
		return invalid("wrapped sessions are read-only in ACP; use the agent's own interface")
	}
	return nil
}
func (s *Server) load(id event.SessionID, cursor uint64) error {
	s.mu.Lock()
	if _, ok := s.sessions[id]; ok {
		s.mu.Unlock()
		return invalid("session already loaded on this connection")
	}
	ss := &session{cursor: cursor}
	s.sessions[id] = ss
	s.mu.Unlock()
	stream, err := s.Backend.Subscribe(s.ctx, id, cursor+1)
	if err != nil {
		s.mu.Lock()
		delete(s.sessions, id)
		s.mu.Unlock()
		return err
	}
	if cursor > stream.Snapshot().HeadSeq {
		stream.Close()
		s.mu.Lock()
		delete(s.sessions, id)
		s.mu.Unlock()
		return invalid("cursor is beyond the session log")
	}
	if cursor > 0 && len(stream.Snapshot().PendingApprovals) > 0 {
		pending := stream.Snapshot().PendingApprovals
		err = s.prefix(id, cursor, func(e event.Entry) {
			if r, ok := e.Item.Body.(event.ApprovalRequest); ok && slices.ContainsFunc(pending, func(p event.ApprovalRequest) bool { return p.ApprovalID == r.ApprovalID }) {
				s.wg.Add(1)
				go func() { defer s.wg.Done(); s.permission(id, e.Seq, r) }()
			}
		})
		if err != nil {
			stream.Close()
			s.mu.Lock()
			delete(s.sessions, id)
			s.mu.Unlock()
			return err
		}
	}
	caught := make(chan error, 1)
	s.wg.Add(1)
	go func() { defer s.wg.Done(); s.follow(id, ss, stream, caught) }()
	select {
	case err := <-caught:
		return err
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}
func (s *Server) prompt(p sessionParams) (any, error) {
	if err := s.native(p.SessionID); err != nil {
		return nil, err
	}
	if len(p.Prompt) == 0 {
		return nil, invalid("prompt must contain text")
	}
	parts := make([]event.Part, 0, len(p.Prompt))
	for _, b := range p.Prompt {
		if b.Type != "text" {
			return nil, invalid("only text prompt blocks are supported")
		}
		parts = append(parts, event.Part{Type: event.PartText, Text: b.Text})
	}
	s.mu.Lock()
	ss := s.sessions[p.SessionID]
	s.mu.Unlock()
	if ss == nil {
		return nil, invalid("load the session first")
	}
	ss.mu.Lock()
	if ss.err != nil {
		ss.mu.Unlock()
		return nil, ss.err
	}
	if ss.prompt != nil {
		ss.mu.Unlock()
		return nil, invalid("a prompt is already pending")
	}
	w := &turnWait{result: make(chan turnResult, 1)}
	ss.prompt = w
	var submitted api.SubmitResult
	err := s.Backend.Call(s.ctx, "session.submit", api.SubmitParams{SessionID: p.SessionID, ClientMsgID: rand.Text(), Input: api.Input{Content: parts}}, &submitted)
	w.from = submitted.Seq
	if err != nil {
		ss.prompt = nil
		ss.mu.Unlock()
		return nil, err
	}
	ss.mu.Unlock()
	select {
	case r := <-w.result:
		if r.err != nil {
			return nil, r.err
		}
		return map[string]string{"stopReason": r.reason}, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}
func (s *Server) notifyUpdate(id event.SessionID, seq uint64, u Update) error {
	var meta *cursorMeta
	if seq > 0 {
		meta = &cursorMeta{seq}
	}
	// An empty plan must explicitly clear the list.
	if u.SessionUpdate == "plan" {
		p := map[string]any{"sessionId": id, "update": map[string]any{"sessionUpdate": "plan", "entries": u.Entries}}
		if meta != nil {
			p["_meta"] = meta
		}
		raw, _ := json.Marshal(p)
		return s.send(message{Method: "session/update", Params: raw})
	}
	raw, _ := json.Marshal(updateParams{id, u, meta})
	return s.send(message{Method: "session/update", Params: raw})
}

// prefix visits the log in bounded pages. Nothing reconstructed here survives a
// call; tool identity and stop provenance always come from the daemon's log.
func (s *Server) prefix(id event.SessionID, through uint64, fn func(event.Entry)) error {
	for from := uint64(1); from <= through; {
		var got api.ReadResult
		if err := s.Backend.Call(s.ctx, "session.read", api.ReadParams{SessionID: id, From: from, Limit: 256}, &got); err != nil {
			return err
		}
		if len(got.Entries) == 0 {
			return fmt.Errorf("log ended before seq %d", through)
		}
		for _, e := range got.Entries {
			if e.Seq <= through {
				fn(e)
			}
		}
		next := got.Entries[len(got.Entries)-1].Seq + 1
		if next <= from {
			return errors.New("daemon returned a non-advancing log page")
		}
		from = next
	}
	return nil
}
func (s *Server) follow(id event.SessionID, ss *session, stream Stream, caught chan error) {
	ready := false
	defer func() {
		if stream != nil {
			stream.Close()
		}
		ss.mu.Lock()
		if ss.err == nil {
			ss.err = errors.New("session stream ended")
		}
		err := ss.err
		if ss.prompt != nil {
			ss.prompt.result <- turnResult{err: err}
			ss.prompt = nil
		}
		ss.mu.Unlock()
		if !ready {
			caught <- err
		}
	}()
	for {
		ss.mu.Lock()
		cursor := ss.cursor
		ss.mu.Unlock()
		if !ready && cursor >= stream.Snapshot().HeadSeq {
			caught <- nil
			ready = true
		}
		e, err := stream.Next(s.ctx)
		if err != nil {
			stream.Close()
			if s.ctx.Err() != nil {
				return
			}
			// A gap and a lost socket resume at the same durable cursor.
			stream, err = s.Backend.Subscribe(s.ctx, id, cursor+1)
			if err == nil {
				continue
			}
			ss.mu.Lock()
			ss.err = err
			if ss.prompt != nil {
				ss.prompt.result <- turnResult{err: err}
				ss.prompt = nil
			}
			ss.mu.Unlock()
			return
		}
		if e.SessionID != id || e.Seq <= cursor {
			continue
		}
		if e.Seq != cursor+1 {
			ss.mu.Lock()
			ss.err = fmt.Errorf("log gap: expected %d, got %d", cursor+1, e.Seq)
			ss.mu.Unlock()
			return
		}
		first := true
		if b, ok := e.Item.Body.(event.ToolCall); ok {
			err = s.prefix(id, e.Seq-1, func(prev event.Entry) {
				if t, ok := prev.Item.Body.(event.ToolCall); ok && t.ToolCallID == b.ToolCallID {
					first = false
				}
			})
			if err != nil {
				ss.mu.Lock()
				ss.err = err
				ss.mu.Unlock()
				return
			}
		}
		updates := Project(e, first)
		for i, u := range updates {
			checkpoint := uint64(0)
			if i == len(updates)-1 {
				checkpoint = e.Seq
			}
			if s.notifyUpdate(id, checkpoint, u) != nil {
				return
			}
		}
		if b, ok := e.Item.Body.(event.Notice); ok && ready && b.Code == event.NoticeModelSwitched {
			// A switch from anywhere, this editor's own included, is the editor's to show.
			// One that can't be read now is no reason to stop following the log.
			if s.notifyConfig(id) != nil {
				return
			}
		}
		if b, ok := e.Item.Body.(event.ApprovalRequest); ok {
			// A permission RPC must not block the log (a concurrent CLI decision or
			// cancellation can supersede it). Its pending channel is transport only.
			s.wg.Add(1)
			go func() { defer s.wg.Done(); s.permission(id, e.Seq, b) }()
		}
		ss.mu.Lock()
		ss.cursor = e.Seq
		if w := ss.prompt; w != nil && e.Seq > w.from {
			if b, ok := e.Item.Body.(event.Notice); ok && api.TurnOver(b.Code) {
				// A running turn may finish without having read the new prompt. Resolve
				// that, and any early-stop reason, from the log rather than local state.
				result, answered := s.turnResult(id, w.from, e)
				if answered {
					w.result <- result
					ss.prompt = nil
				}
			}
		}
		ss.mu.Unlock()
	}
}
func (s *Server) turnResult(id event.SessionID, from uint64, end event.Entry) (turnResult, bool) {
	read := false
	early := ""
	err := s.prefix(id, end.Seq, func(e event.Entry) {
		if e.Seq <= from {
			return
		}
		switch b := e.Item.Body.(type) {
		case event.ModelOutput:
			if len(b.Items) == 0 {
				read = true
			}
		case event.Notice:
			if b.Code == api.NoticeTurnStarted {
				read = true
				early = ""
			}
			if read && b.Code == api.NoticeResponseStopped {
				early = b.Text
			}
		}
	})
	if err != nil {
		return turnResult{err: err}, true
	}
	code := end.Item.Body.(event.Notice).Code
	if !read && code != api.NoticeTurnInterrupted && !api.CannotRun(code) {
		return turnResult{}, false
	}
	reason, err := stopReason(code, early)
	return turnResult{reason, err}, true
}

func (s *Server) permission(id event.SessionID, seq uint64, r event.ApprovalRequest) {
	if s.native(id) != nil {
		return
	}
	var pending api.ListApprovalsResult
	if err := s.Backend.Call(s.ctx, "approval.list", api.ListApprovalsParams{SessionID: id}, &pending); err != nil {
		return
	}
	if !slices.ContainsFunc(pending.Approvals, func(p api.PendingApproval) bool { return p.Request.ApprovalID == r.ApprovalID }) {
		return
	}
	var opts []permissionOption
	for _, o := range r.Options {
		switch o {
		case event.AllowOnce, event.AllowAlways, event.RejectOnce, event.RejectAlways:
		default:
			continue
		}
		if r.Subject.Type == "ask" && o != event.RejectOnce {
			continue
		}
		opts = append(opts, permissionOption{string(o), string(o), string(o)})
	}
	if len(opts) == 0 {
		return
	}
	// omni's own plain question and what a yes does lead, as in its dialog and in
	// omni approve; the request as the log has it follows, whole.
	title := describe.Question(r)
	if step, _ := describe.Step(r); step != "" {
		title += "\n" + step
	}
	title += "\n" + event.Item{Body: r}.Text()
	if r.Subject.Type == "ask" {
		title += "\nThis question needs a structured answer: use omni approve --response. ACP can only reject it."
	}
	toolID := string(r.ToolCallID)
	if toolID == "" {
		toolID = "approval:" + string(r.ApprovalID)
	}
	tool := Update{ToolCallID: toolID, Title: title, Kind: "other", Status: "pending"}
	if r.ToolCallID != "" {
		err := s.prefix(id, seq-1, func(e event.Entry) {
			if b, ok := e.Item.Body.(event.ToolCall); ok && b.ToolCallID == r.ToolCallID {
				tool = toolUpdate(b, false)
			}
		})
		if err != nil {
			s.permissionError(id, seq, err.Error())
			return
		}
	}
	tool.SessionUpdate = ""
	tool.Title = title
	tool.RawInput, _ = json.Marshal(r.Subject)

	rpcID, _ := json.Marshal("permission:" + string(id) + ":" + strconv.FormatUint(seq, 10))
	ch := make(chan message, 1)
	s.mu.Lock()
	s.replies[string(rpcID)] = ch
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.replies, string(rpcID)); s.mu.Unlock() }()
	raw, _ := json.Marshal(permissionParams{SessionID: id, ToolCall: tool, Options: opts})
	if s.send(message{ID: rpcID, Method: "session/request_permission", Params: raw}) != nil {
		return
	}
	var response message
	select {
	case response = <-ch:
	case <-s.ctx.Done():
		return
	}
	var answer struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if response.Error != nil || json.Unmarshal(response.Result, &answer) != nil {
		s.permissionError(id, seq, "invalid permission response; approval remains pending")
		return
	}
	decision := event.ApprovalOption(answer.Outcome.OptionID)
	if answer.Outcome.Outcome == "cancelled" {
		decision = event.RejectOnce
	} else if answer.Outcome.Outcome != "selected" || !slices.ContainsFunc(opts, func(o permissionOption) bool { return o.OptionID == string(decision) }) {
		s.permissionError(id, seq, "permission option was not offered; approval remains pending")
		return
	}
	if !slices.Contains(r.Options, decision) {
		s.permissionError(id, seq, "this approval does not offer a plain rejection; use omni approve")
		return
	}
	if err := s.native(id); err != nil {
		s.permissionError(id, seq, err.Error())
		return
	}
	var auth api.AuthenticateResult
	authErr := s.Backend.Call(s.ctx, "approval.authenticate", api.Empty{}, &auth)
	var refused *api.Error
	if authErr != nil && !errors.As(authErr, &refused) {
		s.permissionError(id, seq, authErr.Error())
		return
	}
	var result api.SeqResult
	err := s.Backend.Call(s.ctx, "approval.decide", api.DecideParams{SessionID: id, ApprovalID: r.ApprovalID, Decision: decision, ClientMsgID: rand.Text(), Token: auth.Token}, &result)
	if err != nil {
		why := err.Error()
		if authErr != nil {
			why += "; " + authErr.Error()
		}
		s.permissionError(id, seq, why+". Answer in your own terminal with omni approve.")
	}
}
func (s *Server) permissionError(id event.SessionID, _ uint64, text string) {
	_ = s.notifyUpdate(id, 0, textUpdate("agent_message_chunk", "omni: "+text))
}
