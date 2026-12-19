package tools

import (
	"context"
	"encoding/json"
	"testing"
)

type wordedTool struct{ doing string }

func (wordedTool) Name() string                                   { return "browser_type" }
func (wordedTool) Render(string) ToolSpec                         { return ToolSpec{} }
func (wordedTool) Classify(json.RawMessage) Effect                { return 0 }
func (wordedTool) Run(context.Context, Call, Env) (Result, error) { return Result{}, nil }
func (w wordedTool) Doing() string                                { return w.doing }

func TestAWaitingCallIsTitledInTheToolsWords(t *testing.T) {
	if got := PendingTitle(wordedTool{doing: "Typing"}, "browser_type"); got != "Typing" {
		t.Errorf("a tool with words: %q", got)
	}
	if got := PendingTitle(wordedTool{}, "browser_type"); got != "browser_type" {
		t.Errorf("a tool with no words falls back to its name: %q", got)
	}
	if got := PendingTitle(nil, "made_up"); got != "made_up" {
		t.Errorf("an unknown tool keeps its name: %q", got)
	}
}
