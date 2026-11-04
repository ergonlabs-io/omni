package project

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// recorded plays an SSE recording from the provider package's fixtures through its
// adapter and returns the response as it is logged: the items a later request echoes.
func recorded(t *testing.T, family, file string) []json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "provider", "testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write(data)
	}))
	defer srv.Close()
	var p provider.Provider
	if family == provider.FamilyAnthropic {
		p, err = provider.NewAnthropic(provider.Options{BaseURL: srv.URL, APIKey: "sk-test"})
	} else {
		p, err = provider.NewOpenAI(provider.Options{BaseURL: srv.URL, APIKey: "sk-test"})
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.Stream(context.Background(), provider.Request{Body: []byte(`{"stream":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for {
		ev, err := s.Next()
		if err != nil {
			t.Fatalf("no finished response: %v", err)
		}
		if ev.Type == provider.EventDone {
			var d provider.Done
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				t.Fatal(err)
			}
			return d.Output
		}
	}
}

// forked is a conversation with one recorded response from model "old" and then a
// prefix for "new", as a fork's first run logs.
func forked(t *testing.T, family, file string) *conversation {
	t.Helper()
	items := recorded(t, family, file)
	if !hasReasoning(items) {
		t.Fatalf("%s holds no thinking or reasoning to test with", file)
	}
	spec := spec(family)
	spec.Model = "old"
	first, err := Freeze(spec)
	if err != nil {
		t.Fatal(err)
	}
	c := &conversation{t: t, family: family}
	c.add(first)
	c.user("u", "read main.go")
	c.body("r", event.ModelOutput{Family: family, Items: items})
	return c
}

func hasReasoning(items []json.RawMessage) bool {
	for _, it := range items {
		if _, dropped := withoutReasoning([]json.RawMessage{it}); dropped {
			return true
		}
	}
	return false
}

func freezeFor(t *testing.T, c *conversation, model string) {
	t.Helper()
	s := spec(c.family)
	s.Model = model
	s.Reason = "forked to " + model
	item, err := Freeze(s)
	if err != nil {
		t.Fatal(err)
	}
	c.add(item)
}

var recordings = map[string]string{
	provider.FamilyAnthropic: "anthropic_tool_call.sse",
	provider.FamilyOpenAI:    "openai_tool_call.sse",
}

// The rule: a response keeps its thinking and reasoning only for the model that wrote
// it. Those blocks are signed or encrypted for that model, so a fork to another model
// drops them, and everything else in the response stays. Tested against the provider
// package's recorded streams.
func TestForkToAnotherModelDropsTheOldModelsReasoning(t *testing.T) {
	for family, file := range recordings {
		t.Run(family, func(t *testing.T) {
			c := forked(t, family, file)
			same := string(c.project().Body)
			if !strings.Contains(same, secretOf(family)) {
				t.Fatalf("the same model lost its own reasoning: %s", same)
			}

			freezeFor(t, c, "new")
			c.user("u2", "go on")
			req := c.project()
			body := string(req.Body)
			for _, secret := range []string{secretOf(family), "Need the file."} {
				if strings.Contains(body, secret) {
					t.Errorf("the old model's reasoning was sent to the new one (%q): %s", secret, body)
				}
			}
			if !strings.Contains(body, "main.go") {
				t.Errorf("the rest of the response went with it: %s", body)
			}
			var found bool
			for _, r := range req.Repairs {
				found = found || (r.Kind == RepairForeignReasoning && r.ItemID == "r")
			}
			if !found {
				t.Errorf("repairs = %+v", req.Repairs)
			}
		})
	}
}

// What a model wrote after the change is its own, and is sent back to it whole.
func TestAModelKeepsItsOwnReasoningAfterTheChange(t *testing.T) {
	for family, file := range recordings {
		t.Run(family, func(t *testing.T) {
			c := forked(t, family, file)
			freezeFor(t, c, "new")
			c.body("r2", event.ModelOutput{Family: family, Items: recorded(t, family, file)})
			c.user("u2", "go on")
			body := string(c.project().Body)
			if n := strings.Count(body, secretOf(family)); n != 1 {
				t.Errorf("the new model's reasoning was sent %d times, want once: %s", n, body)
			}
		})
	}
}

// secretOf is the opaque part of each recording's reasoning.
func secretOf(family string) string {
	if family == provider.FamilyAnthropic {
		return "c2lnbmF0dXJl" // the signature
	}
	return "ZW5jcnlwdGVk" // the encrypted content
}

// Redacted thinking and compaction items are opaque to every model but their own, and
// go the same way. A response holding nothing else is dropped as a reasoning-only one.
func TestOpaqueItemsAreDroppedWithTheRest(t *testing.T) {
	for family, item := range map[string]string{
		provider.FamilyAnthropic: `{"type":"redacted_thinking","data":"ZW5j"}`,
		provider.FamilyOpenAI:    `{"type":"compaction","encrypted_content":"ZW5j"}`,
	} {
		t.Run(family, func(t *testing.T) {
			c := newConversation(t, family)
			c.user("u", "go")
			c.body("r", event.ModelOutput{Family: family, Items: append([]json.RawMessage{json.RawMessage(item)}, json.RawMessage(rawOutput(family, "hi", nil)[0]))})
			freezeFor(t, c, "new")
			c.user("u2", "again")
			req := c.project()
			if strings.Contains(string(req.Body), "ZW5j") || !strings.Contains(string(req.Body), "hi") {
				t.Errorf("body %s", req.Body)
			}
			if !reflect.DeepEqual(req.Repairs[0].Kind, RepairForeignReasoning) {
				t.Errorf("repairs %+v", req.Repairs)
			}
		})
	}
}

// omni's own compaction is a text summary in the log, and it is not a response item,
// so a fork to another model keeps it whole. What the rule drops after a compaction
// is the old model's reasoning in the turns that follow, and a provider "compaction"
// item, which omni never asks for and so never logs from its own sessions.
func TestForkPastACompactionKeepsTheSummary(t *testing.T) {
	for family, file := range recordings {
		t.Run(family, func(t *testing.T) {
			c := forked(t, family, file) // u, r (old model, with reasoning)
			c.compact(c.last())
			c.user("u2", "after the summary")
			c.body("r2", event.ModelOutput{Family: family, Items: recorded(t, family, file)})
			c.user("u3", "still before the fork")
			freezeFor(t, c, "new")
			c.user("u4", "on the new model")
			body := string(c.project().Body)
			for _, want := range []string{summary, "after the summary", "still before the fork", "on the new model", "main.go"} {
				if !strings.Contains(body, want) {
					t.Errorf("lost %q: %s", want, body)
				}
			}
			if strings.Contains(body, secretOf(family)) {
				t.Errorf("old reasoning sent: %s", body)
			}
		})
	}
}
