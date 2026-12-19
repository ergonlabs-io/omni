package headless

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// codex speaks Codex's app-server: JSON-RPC, one message a line each way. Run starts
// with initialize and thread/start, and each message is a turn/start on that thread.
// The agent tells of its work with item/started and item/completed, ends a turn with
// turn/completed, and asks for approval with requests of its own, which go to the
// log for a client to answer. Nothing here sets an approval or sandbox policy: the
// agent runs under the person's own Codex config, as agent.link says it will.
type codex struct {
	ids     int64
	pending map[int64]func(result json.RawMessage, err *rpcError)
	thread  string
	turn    string // the agent's ID for the turn on the go, once it has said
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type codexMessage struct {
	ID     *json.RawMessage `json:"id"`
	Method string           `json:"method"`
	Params json.RawMessage  `json:"params"`
	Result json.RawMessage  `json:"result"`
	Error  *rpcError        `json:"error"`
}

type codexItem struct {
	Type             string          `json:"type"`
	ID               string          `json:"id"`
	Text             string          `json:"text"`
	Summary          json.RawMessage `json:"summary"`
	Command          json.RawMessage `json:"command"`
	Status           string          `json:"status"`
	AggregatedOutput string          `json:"aggregatedOutput"`
	ExitCode         *int            `json:"exitCode"`
	Changes          json.RawMessage `json:"changes"`
	Server           string          `json:"server"`
	Tool             string          `json:"tool"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Query            string          `json:"query"`
}

func (c *codex) begin(r *runner) error {
	return c.call(r, "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "omni", "title": "omni", "version": r.spec.Version},
	}, func(_ json.RawMessage, err *rpcError) {
		if err != nil {
			r.notice("error", NoticeAgentError, "Codex didn't start: "+err.Message)
			return
		}
		_ = r.write(map[string]any{"method": "initialized"})
		_ = c.call(r, "thread/start", map[string]any{"cwd": r.spec.Dir}, func(result json.RawMessage, err *rpcError) {
			if err != nil {
				r.notice("error", NoticeAgentError, "Codex didn't start a thread: "+err.Message)
				return
			}
			var got struct {
				Thread struct {
					ID string `json:"id"`
				} `json:"thread"`
			}
			if json.Unmarshal(result, &got) != nil || got.Thread.ID == "" {
				r.notice("error", NoticeAgentError, "Codex started a thread and didn't say which")
				return
			}
			c.thread = got.Thread.ID
			r.ready()
		})
	})
}

func (c *codex) send(r *runner, text string) error {
	c.turn = ""
	return c.call(r, "turn/start", map[string]any{
		"threadId": c.thread,
		"input":    []map[string]string{{"type": "text", "text": text}},
	}, func(result json.RawMessage, err *rpcError) {
		if err != nil {
			r.failTurn(err.Message)
			return
		}
		var got struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(result, &got) == nil && got.Turn.ID != "" && c.turn == "" {
			c.turn = got.Turn.ID
			if r.interrupted {
				_ = c.interrupt(r)
			}
		}
	})
}

// interrupt asks the agent to stop its turn. Until it has said which turn that is,
// there is nothing to name, and send asks once it has.
func (c *codex) interrupt(r *runner) error {
	if c.turn == "" {
		return nil
	}
	return c.call(r, "turn/interrupt", map[string]string{"threadId": c.thread, "turnId": c.turn}, func(json.RawMessage, *rpcError) {})
}

func (c *codex) call(r *runner, method string, params any, done func(json.RawMessage, *rpcError)) error {
	c.ids++
	c.pending[c.ids] = done
	return r.write(map[string]any{"id": c.ids, "method": method, "params": params})
}

func (c *codex) line(r *runner, data []byte) {
	var m codexMessage
	if json.Unmarshal(data, &m) != nil {
		return
	}
	switch {
	case m.ID != nil && m.Method != "":
		c.request(r, *m.ID, m.Method, m.Params)
	case m.ID != nil:
		var id int64
		if json.Unmarshal(*m.ID, &id) != nil {
			return
		}
		if done, ok := c.pending[id]; ok {
			delete(c.pending, id)
			done(m.Result, m.Error)
		}
	default:
		c.notification(r, m.Method, m.Params)
	}
}

func (c *codex) notification(r *runner, method string, params json.RawMessage) {
	var p struct {
		Item  codexItem `json:"item"`
		Turn  codexTurn `json:"turn"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		WillRetry bool `json:"willRetry"`
	}
	_ = json.Unmarshal(params, &p)
	switch method {
	case "turn/started":
		if c.turn == "" {
			c.turn = p.Turn.ID
		}
	case "item/started":
		c.item(r, p.Item, false)
	case "item/completed":
		c.item(r, p.Item, true)
	case "turn/completed":
		c.turn = ""
		switch p.Turn.Status {
		case "failed":
			why := "the turn failed"
			if p.Turn.Error != nil && p.Turn.Error.Message != "" {
				why = p.Turn.Error.Message
			}
			r.failTurn(why)
		case "interrupted":
			r.endTurn(true, "turn interrupted")
		default:
			r.completeTurn()
		}
	case "error":
		// A retry the agent is making is its own business. One it gave up on comes
		// with the turn's end.
		if p.Error != nil && !p.WillRetry && r.turn == "" {
			r.notice("error", NoticeAgentError, excerpt(p.Error.Message))
		}
	}
}

type codexTurn struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (c *codex) item(r *runner, it codexItem, done bool) {
	switch it.Type {
	case "agentMessage":
		if done && it.Text != "" {
			r.addID(event.ItemID("codex:"+it.ID), event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: it.Text}}})
		}
	case "reasoning":
		if done {
			if text := summaryText(it.Summary); text != "" {
				r.addID(event.ItemID("codex:"+it.ID), event.Reasoning{Summary: text})
			}
		}
	case "commandExecution", "fileChange", "mcpToolCall", "webSearch":
		r.addID(toolItem(it.ID), codexTool(it, done))
	}
}

func codexTool(it codexItem, done bool) event.ToolCall {
	call := event.ToolCall{ToolCallID: event.ToolCallID(it.ID), Tool: it.Type, Status: event.ToolInProgress}
	switch it.Type {
	case "commandExecution":
		call.ToolKind = event.ToolKindExecute
		call.Title = commandText(it.Command)
		call.RawInput = nonEmpty(it.Command)
		if done {
			out, _ := json.Marshal(map[string]any{"output": it.AggregatedOutput, "exitCode": it.ExitCode})
			call.RawOutput = out
		}
	case "fileChange":
		call.ToolKind = event.ToolKindEdit
		call.Title = "edit files"
		call.RawInput = nonEmpty(it.Changes)
	case "mcpToolCall":
		call.Tool = it.Server + "." + it.Tool
		call.ToolKind = event.ToolKindOther
		call.Title = call.Tool
		call.RawInput = nonEmpty(it.Arguments)
		if done {
			call.RawOutput = nonEmpty(it.Result)
		}
	case "webSearch":
		call.ToolKind = event.ToolKindFetch
		call.Title = "search: " + it.Query
	}
	if call.Title == "" {
		call.Title = it.Type
	}
	if done {
		now := time.Now().UnixMilli()
		call.CompletedAtMs = &now
		switch it.Status {
		case "failed", "declined":
			call.Status = event.ToolFailed
		default:
			call.Status = event.ToolCompleted
		}
	}
	return call
}

// request answers what the agent asks of omni. Its approvals go to the log; anything
// else is refused, so the agent isn't left waiting.
func (c *codex) request(r *runner, id json.RawMessage, method string, params json.RawMessage) {
	var p struct {
		ItemID  string          `json:"itemId"`
		Reason  string          `json:"reason"`
		Command json.RawMessage `json:"command"`
	}
	_ = json.Unmarshal(params, &p)
	reply := func(result any) { _ = r.write(map[string]any{"id": id, "result": result}) }
	var req event.ApprovalRequest
	switch method {
	case "item/commandExecution/requestApproval":
		cmd := commandText(p.Command)
		req = event.ApprovalRequest{Subject: event.Subject{Type: "tool", Tool: "commandExecution", Command: cmd, Wrapped: true}, Title: "Codex asks to run a command"}
		if cmd != "" {
			req.Title += ": " + event.Excerpt(cmd, 200)
		}
	case "item/fileChange/requestApproval":
		req = event.ApprovalRequest{Subject: event.Subject{Type: "tool", Tool: "fileChange", Wrapped: true}, Title: "Codex asks to change files"}
	default:
		_ = r.write(map[string]any{"id": id, "error": rpcError{Code: -32601, Message: "omni doesn't handle " + method}})
		return
	}
	if r.turn == "" {
		reply(map[string]string{"decision": "decline"})
		return
	}
	req.ToolCallID = event.ToolCallID(p.ItemID)
	req.Justification = p.Reason
	r.ask(event.ApprovalID(fmt.Sprintf("codex:%s:%s", r.turn, strings.Trim(string(id), `"`))), req, func(allow bool) {
		decision := "decline"
		if allow {
			decision = "accept"
		}
		reply(map[string]string{"decision": decision})
	})
}

// commandText is a command as one line, whether the agent gave a string or argv.
func commandText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var argv []string
	if json.Unmarshal(raw, &argv) == nil {
		return strings.Join(argv, " ")
	}
	return ""
}

func summaryText(raw json.RawMessage) string {
	var parts []string
	if json.Unmarshal(raw, &parts) == nil {
		return strings.Join(parts, "\n")
	}
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// codexSettings turns a launch's arguments into ones app-server takes. Its limits give
// folders with --add-dir, which only Codex's interactive and exec modes read, so those
// become the -c setting the same folders are kept in. Everything else is a -c
// already, and goes as it is.
func codexSettings(launch []string) []string {
	var out, dirs []string
	for _, a := range launch {
		if dir, ok := strings.CutPrefix(a, "--add-dir="); ok {
			dirs = append(dirs, dir)
			continue
		}
		out = append(out, a)
	}
	if len(dirs) > 0 {
		list, _ := json.Marshal(dirs) // a JSON array of strings is a TOML one
		out = append(out, "-c", "sandbox_workspace_write.writable_roots="+string(list))
	}
	return out
}
