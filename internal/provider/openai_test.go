package provider

import (
	"strings"
	"testing"
)

func TestOpenAIOutputKeepsEncryptedReasoning(t *testing.T) {
	u := newUpstream(t, serveSSE(fixture(t, families[1].fixture)))
	events, err := run(t, newProvider(t, families[1], u.URL), openaiBody)
	if err != nil {
		t.Fatal(err)
	}
	done := lastDone(t, events)
	if len(done.Output) != 4 {
		t.Fatalf("output = %s", done.Output)
	}
	want := `{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"Need the file."}],"encrypted_content":"ZW5jcnlwdGVk"}`
	if got := string(done.Output[0]); got != want {
		t.Errorf("reasoning item\n got %s\nwant %s", got, want)
	}
	wantInt(t, "reasoning", done.Usage.ReasoningTokens, 30)
	wantInt(t, "output", done.Usage.OutputTokens, 42)
}

func TestOpenAIFreeformToolCall(t *testing.T) {
	u := newUpstream(t, serveSSE(fixture(t, families[1].fixture)))
	events, err := run(t, newProvider(t, families[1], u.URL), openaiBody)
	if err != nil {
		t.Fatal(err)
	}
	c := lastDone(t, events).ToolCalls[1]
	if !c.Freeform || c.Name != "apply_patch" || string(c.Arguments) != `"*** Begin Patch"` {
		t.Errorf("call = %+v", c)
	}
}

func TestOpenAIOutputFollowsOutputIndex(t *testing.T) {
	sse := "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":1,\"item\":{\"id\":\"b\",\"type\":\"function_call\",\"call_id\":\"c2\",\"name\":\"n\",\"arguments\":\"\"}}\n\n" +
		"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"a\",\"type\":\"future_item\"}}\n\n" +
		"event: response.brand_new\ndata: {\"type\":\"response.brand_new\",\"delta\":{\"object\":true}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n" +
		"data: [DONE]\n\n"
	u := newUpstream(t, serveSSE(sse))
	events, err := run(t, newProvider(t, families[1], u.URL), openaiBody)
	if err != nil {
		t.Fatal(err)
	}
	done := lastDone(t, events)
	if !strings.Contains(string(done.Output[0]), `"future_item"`) || !strings.Contains(string(done.Output[1]), `"c2"`) {
		t.Errorf("output = %s", done.Output)
	}
	if done.StopReason != StopToolUse || string(done.ToolCalls[0].Arguments) != `{}` {
		t.Errorf("done = %+v", done)
	}
}
