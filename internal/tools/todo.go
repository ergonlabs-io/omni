package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	todoDescription = "Replace the todo list. status: pending, in_progress (at most one), completed. task: background task ID."
	todoSchema      = `{"type":"object","properties":{"steps":{"type":"array","items":{"type":"object","properties":{"text":{"type":"string"},"status":{"type":"string"},"task":{"type":"string"}},"required":["text","status"]}}},"required":["steps"]}`

	// maxTodoSteps and maxStepText bound what an update adds to the log, and what a
	// compaction carries forward. A list that long has stopped being a list.
	maxTodoSteps = 64
	maxStepText  = 500
)

// Todo replaces the session's todo list. The list is the latest todo item on the
// log, which is all a client reads, and the model has what it sent in its own call,
// so nothing about it goes near the frozen prefix.
type Todo struct {
	// Known says whether a background task is on the session's log.
	Known func(event.TaskID) (bool, error)
}

func (Todo) Name() string { return "todo" }

func (Todo) Render(string) ToolSpec {
	return ToolSpec{Name: "todo", Description: todoDescription, InputSchema: json.RawMessage(todoSchema)}
}

// Classify says Mutating so that two updates in one response run in order. No file
// changes either way.
func (Todo) Classify(json.RawMessage) Effect { return Mutating }

func (t Todo) Run(_ context.Context, call Call, env Env) (Result, error) {
	info := CallInfo{Kind: event.ToolKindOther, Title: "todo"}
	return Report(call, env, info, func() (Result, error) {
		var in struct {
			Steps []struct {
				Text   string           `json:"text"`
				Status event.StepStatus `json:"status"`
				Task   event.TaskID     `json:"task"`
			} `json:"steps"`
		}
		if err := decode(call.Input, &in); err != nil {
			return failure("%v", err)
		}
		if in.Steps == nil {
			return failure("steps is required: send the whole list, or an empty one to clear it")
		}
		if len(in.Steps) > maxTodoSteps {
			return failure("%s is too many: the limit is %d", plural(int64(len(in.Steps)), "step"), maxTodoSteps)
		}
		steps := make([]event.TodoStep, len(in.Steps))
		var cut []int
		working := 0
		for i, s := range in.Steps {
			text := event.Excerpt(s.Text, maxStepText)
			if utf8.RuneCountInString(strings.Join(strings.Fields(event.Clean(s.Text)), " ")) > maxStepText {
				cut = append(cut, i+1)
			}
			if text == "" {
				return failure("step %d has no text", i+1)
			}
			switch s.Status {
			case event.StepInProgress:
				working++
			case event.StepPending, event.StepCompleted:
			default:
				return failure("step %d has status %q: use pending, in_progress or completed", i+1, s.Status)
			}
			if s.Task != "" {
				known, err := t.Known(s.Task)
				if err != nil {
					return Result{}, err
				}
				if !known {
					return failure("step %d links to %q, and this session has no such task", i+1, s.Task)
				}
			}
			steps[i] = event.TodoStep{Text: text, Status: s.Status, TaskID: s.Task}
		}
		if working > 1 {
			return failure("%d steps are in_progress: at most one can be", working)
		}
		item := event.Item{ID: event.ItemID("todo:" + call.ID), Version: event.Version, Body: event.Todo{Steps: steps}}
		if err := env.Sink.Emit(item); err != nil {
			return Result{}, err
		}
		res := struct {
			Steps int    `json:"steps"`
			Note  string `json:"note,omitempty"`
		}{Steps: len(steps)}
		if len(cut) > 0 {
			res.Note = fmt.Sprintf("%s cut at %d characters: the list keeps only the start of its text. Keep steps short.",
				stepsNamed(cut), maxStepText)
		}
		return success(res)
	})
}

// stepsNamed is "step 3" or "steps 2, 5".
func stepsNamed(n []int) string {
	if len(n) == 1 {
		return "step " + strconv.Itoa(n[0])
	}
	parts := make([]string, len(n))
	for i, v := range n {
		parts[i] = strconv.Itoa(v)
	}
	return "steps " + strings.Join(parts, ", ")
}
