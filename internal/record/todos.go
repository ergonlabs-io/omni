package record

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// The tools whose calls are a wrapped agent's todo list: Claude Code's TodoWrite
// and Codex's update_plan. Both replace the whole list each time, as omni's own
// todo tool does.
const (
	claudeTodoTool = "TodoWrite"
	codexTodoTool  = "update_plan"

	// NoticeTodoDrift is a Notice's Code for a todo call whose arguments are not
	// the shape this file reads. The agent has most likely changed under us.
	NoticeTodoDrift = "todo_drift"

	// maxTodoBody is the most of a response read for todo calls. A longer one is
	// left alone, and the list simply doesn't update.
	maxTodoBody = 16 << 20
)

// todoMarks are searched for before a response is parsed, so that the usual
// response, which has no todo call, costs a byte search and no JSON.
var todoMarks = [][]byte{[]byte(claudeTodoTool), []byte(codexTodoTool)}

// todoCall is one todo tool call found in a response.
type todoCall struct {
	id    string
	tool  string
	input []byte
}

// todoItems reads a finished response out of its file and returns the log items its
// todo calls make: one todo item per call, and a notice for each call it couldn't
// read. It runs after the response has gone to the agent, on the sink's goroutine,
// and any trouble gives no items.
func todoItems(dir string, bodyFile string, n int, provider string) (items []event.Item) {
	defer func() {
		if recover() != nil {
			items = nil
		}
	}()
	if bodyFile == "" {
		return nil
	}
	f, err := os.Open(filepath.Join(dir, bodyFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxTodoBody+1))
	if err != nil || len(raw) > maxTodoBody {
		return nil
	}
	if len(raw) > 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil
		}
		defer zr.Close()
		if raw, err = io.ReadAll(io.LimitReader(zr, maxTodoBody+1)); err != nil && len(raw) == 0 {
			return nil
		}
		if len(raw) > maxTodoBody {
			return nil
		}
	}
	marked := false
	for _, m := range todoMarks {
		marked = marked || bytes.Contains(raw, m)
	}
	if !marked {
		return nil
	}

	var calls []todoCall
	switch provider {
	case ledger.ProviderAnthropic:
		calls = anthropicTodoCalls(raw)
	case ledger.ProviderOpenAI:
		calls = openAITodoCalls(raw)
	}
	for i, c := range calls {
		id := c.id
		if id == "" {
			id = fmt.Sprintf("%d-%d", n, i)
		}
		list, err := readTodoCall(c)
		if err != nil {
			items = append(items, event.Item{
				ID:   event.ItemID("todo-drift:" + id),
				Body: event.Notice{Level: "warn", Code: NoticeTodoDrift, Text: fmt.Sprintf("a %s call was not in a shape omni reads: %v", c.tool, err)},
			})
			continue
		}
		items = append(items, event.Item{ID: event.ItemID("todo:" + id), Body: list})
	}
	return items
}

// readTodoCall turns a call's arguments into a list. Anything but the documented
// shape is an error, so that a changed agent is reported and not half-read.
func readTodoCall(c todoCall) (event.Todo, error) {
	var steps []event.TodoStep
	switch c.tool {
	case claudeTodoTool:
		var in struct {
			Todos *[]struct {
				Content string `json:"content"`
				Status  string `json:"status"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(c.input, &in); err != nil {
			return event.Todo{}, fmt.Errorf("arguments: %w", err)
		}
		if in.Todos == nil {
			return event.Todo{}, fmt.Errorf("no todos array")
		}
		for i, t := range *in.Todos {
			step, err := todoStep(t.Content, t.Status)
			if err != nil {
				return event.Todo{}, fmt.Errorf("todo %d: %w", i+1, err)
			}
			steps = append(steps, step)
		}
	case codexTodoTool:
		var in struct {
			Plan *[]struct {
				Step   string `json:"step"`
				Status string `json:"status"`
			} `json:"plan"`
		}
		if err := json.Unmarshal(c.input, &in); err != nil {
			return event.Todo{}, fmt.Errorf("arguments: %w", err)
		}
		if in.Plan == nil {
			return event.Todo{}, fmt.Errorf("no plan array")
		}
		for i, t := range *in.Plan {
			step, err := todoStep(t.Step, t.Status)
			if err != nil {
				return event.Todo{}, fmt.Errorf("step %d: %w", i+1, err)
			}
			steps = append(steps, step)
		}
	}
	if steps == nil {
		steps = []event.TodoStep{} // an emptied list is still a list, and clears the last one
	}
	return event.Todo{Steps: steps}, nil
}

// todoStep checks one line. The agents spell the statuses the way omni does.
func todoStep(text, status string) (event.TodoStep, error) {
	s := event.StepStatus(status)
	switch s {
	case event.StepPending, event.StepInProgress, event.StepCompleted:
	default:
		return event.TodoStep{}, fmt.Errorf("status %q", status)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return event.TodoStep{}, fmt.Errorf("no text")
	}
	return event.TodoStep{Text: event.Excerpt(text, maxTodoText), Status: s}, nil
}

// maxTodoText bounds a step's text as omni's own todo tool does.
const maxTodoText = 500

// anthropicTodoCalls finds TodoWrite calls in a streamed or whole message.
func anthropicTodoCalls(raw []byte) []todoCall {
	if !isStream(raw) {
		var msg struct {
			Content []struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		}
		if json.Unmarshal(raw, &msg) != nil {
			return nil
		}
		var out []todoCall
		for _, b := range msg.Content {
			if b.Type == "tool_use" && b.Name == claudeTodoTool {
				out = append(out, todoCall{b.ID, b.Name, b.Input})
			}
		}
		return out
	}
	type block struct {
		call  todoCall
		parts bytes.Buffer
	}
	open := map[int]*block{}
	var out []todoCall
	eachFrame(raw, func(data []byte) {
		var f struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		if json.Unmarshal(data, &f) != nil {
			return
		}
		switch f.Type {
		case "content_block_start":
			if f.ContentBlock.Type == "tool_use" && f.ContentBlock.Name == claudeTodoTool {
				open[f.Index] = &block{call: todoCall{id: f.ContentBlock.ID, tool: claudeTodoTool}}
			}
		case "content_block_delta":
			if b := open[f.Index]; b != nil && f.Delta.Type == "input_json_delta" {
				b.parts.WriteString(f.Delta.PartialJSON)
			}
		case "content_block_stop":
			if b := open[f.Index]; b != nil {
				delete(open, f.Index)
				b.call.input = b.parts.Bytes()
				if len(b.call.input) == 0 {
					b.call.input = []byte("{}") // a call with no arguments streams none
				}
				out = append(out, b.call)
			}
		}
	})
	return out
}

// openAITodoCalls finds update_plan calls in a Responses stream or body. A stream
// says each call at its output item and again in the completed response, so calls
// are told apart by ID.
func openAITodoCalls(raw []byte) []todoCall {
	var out []todoCall
	seen := map[string]bool{}
	add := func(item json.RawMessage) {
		var it struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			CallID    string `json:"call_id"`
			ID        string `json:"id"`
			Arguments string `json:"arguments"`
		}
		if json.Unmarshal(item, &it) != nil || it.Type != "function_call" || it.Name != codexTodoTool {
			return
		}
		id := it.CallID
		if id == "" {
			id = it.ID
		}
		if id != "" {
			if seen[id] {
				return
			}
			seen[id] = true
		}
		out = append(out, todoCall{id, codexTodoTool, []byte(it.Arguments)})
	}
	outputs := func(r json.RawMessage) {
		var resp struct {
			Output []json.RawMessage `json:"output"`
		}
		if json.Unmarshal(r, &resp) == nil {
			for _, o := range resp.Output {
				add(o)
			}
		}
	}
	if !isStream(raw) {
		outputs(raw)
		return out
	}
	eachFrame(raw, func(data []byte) {
		var f struct {
			Type     string          `json:"type"`
			Item     json.RawMessage `json:"item"`
			Response json.RawMessage `json:"response"`
		}
		if json.Unmarshal(data, &f) != nil {
			return
		}
		switch f.Type {
		case "response.output_item.done":
			add(f.Item)
		case "response.completed":
			outputs(f.Response)
		}
	})
	return out
}

func isStream(raw []byte) bool {
	head := bytes.TrimLeft(raw, " \t\r\n")
	return !bytes.HasPrefix(head, []byte("{"))
}

// eachFrame calls fn with the data of each SSE data line.
func eachFrame(raw []byte, fn func([]byte)) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(nil, maxTodoBody)
	for sc.Scan() {
		if data, ok := bytes.CutPrefix(sc.Bytes(), []byte("data:")); ok {
			fn(bytes.TrimSpace(data))
		}
	}
}
