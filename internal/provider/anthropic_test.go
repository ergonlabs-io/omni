package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAnthropicOutputKeepsWhatTheNextRequestNeeds(t *testing.T) {
	u := newUpstream(t, serveSSE(fixture(t, families[0].fixture)))
	events, err := run(t, newProvider(t, families[0], u.URL), anthropicBody)
	if err != nil {
		t.Fatal(err)
	}
	done := lastDone(t, events)
	want := []string{
		`{"signature":"c2lnbmF0dXJl","thinking":"Need the file.","type":"thinking"}`,
		`{"text":"Reading <main.go>","type":"text"}`,
		`{"id":"toolu_a","input":{"path":"main.go"},"name":"read","type":"tool_use"}`,
		`{"id":"toolu_b","input":{},"name":"list","type":"tool_use"}`,
	}
	if len(done.Output) != len(want) {
		t.Fatalf("output = %s", done.Output)
	}
	for i := range want {
		if got := string(done.Output[i]); got != want[i] {
			t.Errorf("block %d\n got %s\nwant %s", i, got, want[i])
		}
	}
	if string(done.ToolCalls[1].Arguments) != `{}` {
		t.Errorf("a call with no input = %s", done.ToolCalls[1].Arguments)
	}
}

// Block types and fields omni has never seen must still come back out, since
// dropping one would silently change the conversation on the next turn.
func TestAnthropicKeepsWhatItDoesNotKnow(t *testing.T) {
	sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\",\"usage\":{\"input_tokens\":1}}}\n\n" +
		"event: brand_new_event\ndata: {\"type\":\"brand_new_event\",\"anything\":[1,2]}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"b3BhcXVl\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"compaction\",\"content\":\"\",\"extra\":{\"k\":1}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"compaction_delta\",\"content\":\"sum\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"compaction_delta\",\"content\":\"mary\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"text\",\"text\":\"pre\",\"citations\":[]}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"text_delta\",\"text\":\"fix\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"citations_delta\",\"citation\":{\"cited_text\":\"c\"}}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":2}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":3,\"content_block\":{\"type\":\"server_tool_use\",\"id\":\"s\",\"name\":\"web_search\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":3,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":1}\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":3}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	u := newUpstream(t, serveSSE(sse))
	events, err := run(t, newProvider(t, families[0], u.URL), anthropicBody)
	if err != nil {
		t.Fatal(err)
	}
	done := lastDone(t, events)
	want := []string{
		`{"data":"b3BhcXVl","type":"redacted_thinking"}`,
		`{"content":"summary","extra":{"k":1},"type":"compaction"}`,
		`{"citations":[{"cited_text":"c"}],"text":"prefix","type":"text"}`,
		`{"id":"s","input":{"q":1},"name":"web_search","type":"server_tool_use"}`,
	}
	for i := range want {
		if got := string(done.Output[i]); got != want[i] {
			t.Errorf("block %d\n got %s\nwant %s", i, got, want[i])
		}
	}
	if len(done.ToolCalls) != 0 {
		t.Errorf("a server tool surfaced as a call to run: %+v", done.ToolCalls)
	}
}

func TestAnthropicLaterUsageWins(t *testing.T) {
	sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\",\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":6,\"cache_read_input_tokens\":10,\"output_tokens\":20}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	u := newUpstream(t, serveSSE(sse))
	events, err := run(t, newProvider(t, families[0], u.URL), anthropicBody)
	if err != nil {
		t.Fatal(err)
	}
	usage := lastDone(t, events).Usage
	wantInt(t, "input", usage.InputTokens, 6)
	wantInt(t, "output", usage.OutputTokens, 20)
	wantInt(t, "context", usage.ContextTokens, 16)
	if usage.CacheWriteTokens != nil {
		t.Errorf("cache writes were never reported, but read as %d", *usage.CacheWriteTokens)
	}
	if usage.ReasoningTokens != nil {
		t.Errorf("reasoning is not reported separately, but read as %d", *usage.ReasoningTokens)
	}
}

func TestAnthropicTextSurvivesExactly(t *testing.T) {
	text := "a<b>&\u2028\"quoted\"\n"
	quoted, _ := json.Marshal(text)
	sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\",\"usage\":{\"input_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":" + string(quoted) + "}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	u := newUpstream(t, serveSSE(sse))
	events, err := run(t, newProvider(t, families[0], u.URL), anthropicBody)
	if err != nil {
		t.Fatal(err)
	}
	if got := join(t, events, EventTextDelta, deltaText); got != text {
		t.Errorf("text = %q", got)
	}
	var block struct {
		Text string `json:"text"`
	}
	done := lastDone(t, events)
	if err := json.Unmarshal(done.Output[0], &block); err != nil || block.Text != text {
		t.Errorf("block = %s (%v)", done.Output[0], err)
	}
	if strings.Contains(string(done.Output[0]), `\u003c`) {
		t.Errorf("text was HTML-escaped: %s", done.Output[0])
	}
}
