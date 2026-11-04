package record

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

func TestClassify(t *testing.T) {
	const (
		anthropic = ledger.ProviderAnthropic
		openai    = ledger.ProviderOpenAI
	)
	conversation := func(n int) string {
		return `{"model":"m","messages":[` + strings.Repeat(`{"role":"user","content":"x"},`, n) +
			`{"role":"user","content":"y"}],"system":[],"tools":[{"name":"Read"}],` +
			`"metadata":{},"max_tokens":64000,"stream":true}`
	}
	agent := http.Header{"X-Claude-Code-Agent-Id": {"a1234"}}
	codex := http.Header{"X-Codex-Window-Id": {"th-1:7"}}
	codexChild := http.Header{"X-Codex-Window-Id": {"th-2:0"}, "X-Codex-Parent-Thread-Id": {"th-1"}}
	large := 1 << 20 / 30
	pad := strings.Repeat("x", 48<<10)

	tests := []struct {
		name     string
		provider string
		header   http.Header
		body     string
		thread   event.ThreadID
		kind     event.ThreadKind
	}{
		{"conversation", anthropic, nil, conversation(3), mainThread, event.ThreadMain},
		{"large conversation", anthropic, nil, conversation(large), mainThread, event.ThreadMain},
		{"subagent by header", anthropic, agent, conversation(3), "a1234", event.ThreadSubagent},
		{"subagent header beats body", anthropic, agent, `{"max_tokens":1}`, "a1234", event.ThreadSubagent},

		{"quota probe, same headers as main", anthropic, nil,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"quota"}],"metadata":{}}`, mainThread, event.ThreadSide},
		{"title generator: streams, no tools", anthropic, nil,
			`{"model":"m","messages":[],"system":[],"tools":[],"max_tokens":64000,"stream":true}`, mainThread, event.ThreadSide},
		{"no tools key", anthropic, nil,
			`{"model":"m","messages":[],"system":[],"max_tokens":64000,"stream":true}`, mainThread, event.ThreadSide},
		{"tiny max_tokens", anthropic, nil,
			`{"model":"m","messages":[],"tools":[{}],"max_tokens":100,"stream":true}`, mainThread, event.ThreadSide},
		{"large and not streaming", anthropic, nil,
			strings.Replace(conversation(large), `"stream":true`, `"stream":false`, 1), mainThread, event.ThreadSide},
		{"spaced JSON", anthropic, nil,
			`{"model": "m", "tools": [{}], "max_tokens": 10, "stream": true}`, mainThread, event.ThreadSide},

		{"key text inside a message is not a key", anthropic, nil,
			`{"model":"m","messages":[{"content":"\"stream\":false, \"max_tokens\":1"}],"tools":[{}],"max_tokens":64000,"stream":true}`,
			mainThread, event.ThreadMain},
		{"fields past a large middle still count", anthropic, nil,
			`{"tools":[{}],"pad":"` + pad + `","stream":true,"pad2":"` + pad + `","max_tokens":64000}`,
			mainThread, event.ThreadMain},

		// Only top-level keys count.
		{"stream nested in a message is not the stream key", anthropic, nil,
			`{"messages":[{"role":"user","stream":true}],"tools":[{}],"max_tokens":64000}`,
			mainThread, event.ThreadSide},
		{"stream nested in a tool schema", anthropic, nil,
			`{"tools":[{"name":"t","input_schema":{"properties":{"stream":{"type":"boolean"}}}}],"max_tokens":64000}`,
			mainThread, event.ThreadSide},
		{"tools nested in a message is not the tools key", anthropic, nil,
			`{"messages":[{"content":[{"tools":[{}]}]}],"max_tokens":64000,"stream":true}`,
			mainThread, event.ThreadSide},
		{"tools in a string value", anthropic, nil,
			`{"system":"{\"tools\":[{}]} \"tools\": [{}]","max_tokens":64000,"stream":true}`,
			mainThread, event.ThreadSide},
		{"max_tokens nested is not the max_tokens key", anthropic, nil,
			`{"tools":[{}],"metadata":{"max_tokens":1},"max_tokens":64000,"stream":true}`,
			mainThread, event.ThreadMain},
		{"top-level stream and tools after nested decoys", anthropic, nil,
			`{"messages":[{"stream":false,"tools":[]}],"tools":[{}],"max_tokens":64000,"stream":true}`,
			mainThread, event.ThreadMain},
		{"stream false at the top level", anthropic, nil,
			`{"messages":[{"stream":true}],"tools":[{}],"max_tokens":64000,"stream":false}`,
			mainThread, event.ThreadSide},
		{"codex stream nested only", openai, codex, `{"model":"m","input":[{"stream":true}]}`, "th-1", event.ThreadSide},

		{"codex main", openai, codex, `{"model":"m","stream":true,"input":[]}`, "th-1", event.ThreadMain},
		{"codex subagent", openai, codexChild, `{"model":"m","stream":true,"input":[]}`, "th-2", event.ThreadSubagent},
		{"codex has no tools key, and that is not a signal", openai, codex, `{"model":"m","stream":true}`, "th-1", event.ThreadMain},
		{"openai not streaming", openai, codex, `{"model":"m","input":[]}`, "th-1", event.ThreadSide},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			thread, kind, readable := classify(tt.provider, tt.header, []byte(tt.body))
			if !readable {
				t.Errorf("a readable body was reported as unreadable")
			}
			if thread != tt.thread || kind != tt.kind {
				t.Errorf("got %s/%s, want %s/%s", thread, kind, tt.thread, tt.kind)
			}
		})
	}
}

// Side requests must stay out of the main thread's chain, or each one would
// push a turn out of the bases its neighbours are compared with.
func TestSideRequestsHaveTheirOwnChain(t *testing.T) {
	r := newTestRecorder(t)
	turn := func(i int) []byte {
		return fmt.Appendf(nil, `{"messages":["%s"],"tools":[{}],"max_tokens":64000,"stream":true}`,
			strings.Repeat("x", 1000+i))
	}
	main1 := r.Begin("POST", "/v1/messages", nil, turn(0))
	side := r.Begin("POST", "/v1/messages", nil, []byte(`{"max_tokens":1,"messages":[]}`))
	main2 := r.Begin("POST", "/v1/messages", nil, turn(1))
	r.Close()

	if got := string(side.requestRef()); !strings.HasPrefix(got, "requests/side.delta#") {
		t.Errorf("side request stored at %s", got)
	}
	if side.call.ThreadID != mainThread || side.call.ThreadKind != event.ThreadSide {
		t.Errorf("side call = %+v: it belongs to its thread, and isn't one", side.call)
	}
	if !strings.HasPrefix(string(main1.requestRef()), "requests/main.delta#1:") ||
		!strings.HasPrefix(string(main2.requestRef()), "requests/main.delta#2:") {
		t.Errorf("main refs = %s, %s", main1.requestRef(), main2.requestRef())
	}
}

// Thread IDs come from headers, so the classifier passes on whatever it's given.
// The store must make it safe.
func TestHostileThreadHeaderStaysInTheSession(t *testing.T) {
	r := newTestRecorder(t)
	h := http.Header{"X-Claude-Code-Agent-Id": {"../../../evil"}}
	ex := r.Begin("POST", "/v1/messages", h, []byte(`{"model":"m"}`))
	r.Close()
	if strings.Contains(string(ex.requestRef()), "..") {
		t.Errorf("BodyRef = %s", ex.requestRef())
	}
}

func TestUnreadableRequestsAreFlaggedNotGuessed(t *testing.T) {
	for name, body := range map[string]string{
		"empty":         ``,
		"truncated":     `{"model":"m","tools":[{}],"stream":tr`,
		"not an object": `["stream"]`,
		"garbage":       `not json at all`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, kind, readable := classify(ledger.ProviderAnthropic, nil, []byte(body)); readable || kind != event.ThreadSide {
				t.Errorf("classify = %s, readable %v", kind, readable)
			}
		})
	}
	// A subagent names itself in a header, so its body is never opened.
	h := http.Header{"X-Claude-Code-Agent-Id": {"a1"}}
	if _, kind, readable := classify(ledger.ProviderAnthropic, h, []byte(`{`)); !readable || kind != event.ThreadSubagent {
		t.Errorf("subagent classify = %s, readable %v", kind, readable)
	}

	r := newTestRecorder(t)
	good := r.Begin("POST", "/v1/messages", nil, []byte(`{"model":"m","tools":[{}],"max_tokens":64000,"stream":true}`))
	bad := r.Begin("POST", "/v1/messages", nil, []byte(`{"model":"m","tools":[{}],"stream":tr`))
	for _, ex := range []*Exchange{good, bad} {
		writeAndClose(t, ex.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}}), "data: {}\n\n")
	}
	r.Close()

	rows := readRows(t, r)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, row := range rows {
		flagged := slices.Contains(row.Flags, ledger.FlagUnreadableRequest)
		if flagged != (row.Seq == bad.n) {
			t.Errorf("row %d flags = %v", row.Seq, row.Flags)
		}
	}
	if !slices.Contains(bad.call.Flags, ledger.FlagUnreadableRequest) || len(good.call.Flags) != 0 {
		t.Errorf("call flags: bad %v, good %v", bad.call.Flags, good.call.Flags)
	}
}
