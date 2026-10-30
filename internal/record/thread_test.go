package record

import (
	"fmt"
	"net/http"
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
	// A real main-thread request carries more after messages than this, which is
	// what makes the ends worth searching and the middle not.
	conversation := func(n int) string {
		return `{"model":"m","messages":[` + strings.Repeat(`{"role":"user","content":"x"},`, n) +
			`{"role":"user","content":"y"}],"system":[],"tools":[{"name":"Read"}],` +
			`"metadata":{},"max_tokens":64000,"stream":true}`
	}
	agent := http.Header{"X-Claude-Code-Agent-Id": {"a1234"}}
	codex := http.Header{"X-Codex-Window-Id": {"th-1:7"}}
	codexChild := http.Header{"X-Codex-Window-Id": {"th-2:0"}, "X-Codex-Parent-Thread-Id": {"th-1"}}
	large := 1 << 20 / 30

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
		{"large body hiding its fields is not evidence", anthropic, nil,
			`{"tools":[{}],"pad":"` + strings.Repeat("x", 3*signalWindow) + `","stream":true,"pad2":"` + strings.Repeat("x", 3*signalWindow) + `"}`,
			mainThread, event.ThreadMain},

		{"codex main", openai, codex, `{"model":"m","stream":true,"input":[]}`, "th-1", event.ThreadMain},
		{"codex subagent", openai, codexChild, `{"model":"m","stream":true,"input":[]}`, "th-2", event.ThreadSubagent},
		{"codex has no tools key, and that is not a signal", openai, codex, `{"model":"m","stream":true}`, "th-1", event.ThreadMain},
		{"openai not streaming", openai, codex, `{"model":"m","input":[]}`, "th-1", event.ThreadSide},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			thread, kind := classify(tt.provider, tt.header, []byte(tt.body))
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

	if got := string(side.call.BodyRef); !strings.HasPrefix(got, "requests/side.delta#") {
		t.Errorf("side request stored at %s", got)
	}
	if side.call.ThreadID != mainThread || side.call.ThreadKind != event.ThreadSide {
		t.Errorf("side call = %+v: it belongs to its thread, and isn't one", side.call)
	}
	if !strings.HasPrefix(string(main1.call.BodyRef), "requests/main.delta#1:") ||
		!strings.HasPrefix(string(main2.call.BodyRef), "requests/main.delta#2:") {
		t.Errorf("main refs = %s, %s", main1.call.BodyRef, main2.call.BodyRef)
	}
}

// Thread IDs come from headers, so the classifier passes on whatever it's given.
// The store must make it safe.
func TestHostileThreadHeaderStaysInTheSession(t *testing.T) {
	r := newTestRecorder(t)
	h := http.Header{"X-Claude-Code-Agent-Id": {"../../../evil"}}
	ex := r.Begin("POST", "/v1/messages", h, []byte(`{"model":"m"}`))
	r.Close()
	if strings.Contains(string(ex.call.BodyRef), "..") {
		t.Errorf("BodyRef = %s", ex.call.BodyRef)
	}
}
