package provider

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// replayCase is a two-turn conversation recorded in the replay backend's own
// fixtures: the model asks for a file, then answers from it. Recordings carry
// the path an agent used, so each is re-keyed to the path the adapter sends.
type replayCase struct {
	family   family
	dir      string
	path     string
	response string
	header   http.Header
}

var replayCases = []replayCase{
	{
		family:   families[0],
		dir:      "anthropic-messages",
		path:     anthropicPath,
		response: "response.sse",
		header:   http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}},
	},
	{
		// Recorded Responses streams have no content type.
		family:   families[1],
		dir:      "openai-responses",
		path:     openaiPath,
		response: "response.json",
	},
}

func readReplay(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "replaybackend", "testdata", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (c replayCase) backend(t *testing.T) (*replaybackend.Backend, [][]byte) {
	t.Helper()
	var exchanges []replaybackend.Exchange
	var requests [][]byte
	for _, n := range []string{"001", "002"} {
		body := readReplay(t, c.dir, n+".request.json")
		requests = append(requests, body)
		exchanges = append(exchanges, replaybackend.Exchange{
			Method:   http.MethodPost,
			URL:      c.path,
			Request:  body,
			Header:   c.header,
			Response: readReplay(t, c.dir, n+"."+c.response),
		})
	}
	return replaybackend.New(exchanges...), requests
}

func TestReplayedConversation(t *testing.T) {
	for _, c := range replayCases {
		t.Run(c.family.name, func(t *testing.T) {
			b, requests := c.backend(t)
			u := newUpstream(t, b.ServeHTTP)
			p := newProvider(t, c.family, u.URL)

			stream := func(body []byte) Done {
				s, err := p.Stream(context.Background(), Request{Model: "fixture-model", Thread: "main", Body: body})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				events, err := drain(t, s)
				if err != nil {
					t.Fatal(err)
				}
				return lastDone(t, events)
			}

			first := stream(requests[0])
			if first.StopReason != StopToolUse || len(first.ToolCalls) != 1 {
				t.Fatalf("first turn = %+v", first)
			}
			call := first.ToolCalls[0]
			if call.Name != "read_file" || string(call.Arguments) != `{"path":"greeting.txt"}` {
				t.Errorf("call = %+v", call)
			}

			second := stream(requests[1])
			if second.StopReason != StopEnd || len(second.ToolCalls) != 0 {
				t.Errorf("second turn = %+v", second)
			}

			if m := b.Misses(); len(m) != 0 {
				t.Errorf("misses: %v", m)
			}
			for i, want := range requests {
				if !bytes.Equal(u.bodies[i], want) {
					t.Errorf("request %d changed in transit", i)
				}
			}
		})
	}
}

// The replay backend ignores prompt_cache_key when it matches a request, so
// this is the check that the key still travels, in the bytes it was given.
func TestReplayedCacheKeyReachesTheWire(t *testing.T) {
	c := replayCases[1]
	b, requests := c.backend(t)
	u := newUpstream(t, b.ServeHTTP)

	body := bytes.Replace(requests[0], []byte(`"fixture-session-a"`), []byte(`"thread-7"`), 1)
	if bytes.Equal(body, requests[0]) {
		t.Fatal("the fixture has no prompt_cache_key to change")
	}
	if _, err := run(t, newProvider(t, c.family, u.URL), string(body)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(u.bodies[0]), `"prompt_cache_key":"thread-7"`) {
		t.Errorf("sent %s", u.bodies[0])
	}
	if m := b.Misses(); len(m) != 0 {
		t.Errorf("misses: %v", m)
	}
}

// A fixture of omni's own, with cache markers on, replayed end to end: what a
// breakpoint costs and saves has to come back as usage.
func TestReplayedCacheUsage(t *testing.T) {
	bodies := map[string]string{
		FamilyAnthropic: `{"model":"claude-opus-5-5","stream":true,"system":[{"type":"text","text":"frozen","cache_control":{"type":"ephemeral"}}],"messages":[]}`,
		FamilyOpenAI:    `{"model":"gpt-6.1-sol","stream":true,"input":[{"role":"developer","content":[{"type":"input_text","text":"frozen","prompt_cache_breakpoint":{"mode":"explicit"}}]}]}`,
	}
	paths := map[string]string{FamilyAnthropic: anthropicPath, FamilyOpenAI: openaiPath}
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			b := replaybackend.New(replaybackend.Exchange{
				Method:   http.MethodPost,
				URL:      paths[f.name],
				Request:  []byte(bodies[f.name]),
				Header:   http.Header{"Content-Type": {"text/event-stream"}},
				Response: []byte(fixture(t, f.fixture)),
			})
			u := newUpstream(t, b.ServeHTTP)
			events, err := run(t, newProvider(t, f, u.URL), bodies[f.name])
			if err != nil {
				t.Fatal(err)
			}
			usage := lastDone(t, events).Usage
			wantInt(t, "cache read", usage.CacheReadTokens, 4000)
			if usage.CacheWriteTokens == nil {
				t.Error("cache writes are unknown")
			}
			if string(u.bodies[0]) != bodies[f.name] {
				t.Error("the cache marker changed in transit")
			}
		})
	}
}

func TestReplayMissIsATypedError(t *testing.T) {
	for _, c := range replayCases {
		t.Run(c.family.name, func(t *testing.T) {
			b, _ := c.backend(t)
			u := newUpstream(t, b.ServeHTTP)
			_, err := newProvider(t, c.family, u.URL).Stream(context.Background(), Request{Body: []byte(`{"model":"nothing","stream":true}`)})
			if e := asError(t, err); e.Kind != KindInvalidRequest || e.Status != http.StatusNotFound || e.Retryable() {
				t.Errorf("error = %+v", e)
			}
			if len(b.Misses()) != 1 {
				t.Errorf("misses = %v", b.Misses())
			}
		})
	}
}
