package event

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// allBodies has one populated value per registered kind.
func allBodies() []Body {
	tokens, done := int64(1200), int64(1793335128999)
	return []Body{
		UserMessage{Content: []Part{{Type: "text", Text: "hi"}}, Source: "human"},
		AssistantMessage{Content: []Part{{Type: "text", Text: "ok"}}, Phase: "final_answer"},
		Reasoning{Summary: "thinking"},
		ToolCall{
			ToolCallID: "tc_1", Tool: "edit", ToolKind: "edit", Title: "Edit a.go",
			Locations: []Location{{Path: "a.go", Line: 42}}, Status: "completed",
			RawInput: json.RawMessage(`{"a":1}`), RawOutput: json.RawMessage(`"done"`),
			StartedAtMs: 1793335128412, CompletedAtMs: &done,
		},
		Diff{ToolCallID: "tc_1", Changes: []FileChange{{Path: "a.go", Change: "modify", Added: 1}}},
		Todo{Steps: []TodoStep{{Text: "step", Status: "in_progress", TaskID: "tsk_1"}}},
		ApprovalRequest{
			ApprovalID: "apr_1", ToolCallID: "tc_1", Title: "Run go test",
			Subject: Subject{Type: "tool", Tool: "bash", Command: "go test ./..."},
			Reason:  "session_tainted", Options: []string{"allow_once"}, ExpiresAtMs: &done,
		},
		ApprovalDecision{ApprovalID: "apr_1", Decision: "allow_once", By: "human", IsAutomatic: true},
		PeerMessage{From: "peer", Type: "chat", Body: json.RawMessage(`"hello"`), Authority: "read"},
		Task{TaskID: "tsk_1", TaskKind: "bash", State: "running", SessionID: "ses_2"},
		ChildSession{SessionID: "ses_2", ToolCallID: "tc_1", State: "running"},
		Result{Summary: "done", Artifacts: []string{"art_1"}, Status: "completed"},
		ModelCall{Model: "m", PrefixHash: "h", ThreadID: "t", ThreadKind: "main", BodyRef: "sha256:ab"},
		Usage{
			Scope:   "turn",
			Models:  []ModelUsage{{Provider: "anthropic", Model: "m", InputTokens: &tokens}},
			Context: &ContextUsage{Used: 1, Size: 2},
			Cost:    &Cost{Amount: 0.04, Currency: "USD", Basis: "list"},
		},
		Compaction{Summarises: SeqRange{From: 1, To: 9}, Summary: "short"},
		Taint{Reason: "peer", Source: "itm_1"},
		Notice{Level: "warn", Code: "drift", Text: "drift detected"},
	}
}

func TestEveryKindRoundTrips(t *testing.T) {
	bodies := allBodies()
	if len(bodies) != len(bodyDecoders) {
		t.Fatalf("test covers %d kinds, %d are registered", len(bodies), len(bodyDecoders))
	}
	for _, body := range bodies {
		t.Run(string(body.ItemKind()), func(t *testing.T) {
			want := Entry{
				Seq: 107, SessionID: "ses_1", Epoch: 3, TurnID: "trn_1", EmittedAtMs: 1793335128412,
				Item: Item{ID: "itm_1", Version: Version, Body: body},
			}
			data, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			var got Entry
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("%v in %s", err, data)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("round trip changed the entry\n got %+v\nwant %+v\njson %s", got, want, data)
			}
		})
	}
}

// A body field named id, kind or v would collide with the item's own in the
// flat wire form, and silently replace it on the way back in.
func TestBodiesLeaveItemFieldsAlone(t *testing.T) {
	for _, body := range allBodies() {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"id", "kind", "v"} {
			if _, ok := fields[name]; ok {
				t.Errorf("%s declares a %q field", body.ItemKind(), name)
			}
		}
	}
}

func TestItemIsFlatOnTheWire(t *testing.T) {
	data, err := json.Marshal(Item{ID: "itm_1", Version: 1, Body: Reasoning{Summary: "s"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"itm_1","kind":"reasoning","v":1,"summary":"s"}`
	if string(data) != want {
		t.Errorf("got %s, want %s", data, want)
	}
}

func TestUnknownKindRoundTrips(t *testing.T) {
	const raw = `{"v":7, "kind":"acme:thing",  "id":"itm_9", "nested":{"z":1,"a":[true]}}`
	var got Item
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind() != "acme:thing" || got.ID != "itm_9" || got.Version != 7 {
		t.Errorf("head not read: %+v", got)
	}
	if _, ok := got.Body.(Unknown); !ok {
		t.Fatalf("body is %T, want Unknown", got.Body)
	}

	// Directly, the bytes are untouched.
	out, err := got.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != raw {
		t.Errorf("got %s, want %s", out, raw)
	}

	// Through an Entry, the encoder compacts them but keeps every field.
	entry, err := json.Marshal(Entry{Seq: 5, Item: got})
	if err != nil {
		t.Fatal(err)
	}
	var back Entry
	if err := json.Unmarshal(entry, &back); err != nil {
		t.Fatal(err)
	}
	compact := `{"v":7,"kind":"acme:thing","id":"itm_9","nested":{"z":1,"a":[true]}}`
	if u, ok := back.Item.Body.(Unknown); !ok || string(u.Raw) != compact {
		t.Errorf("got %+v, want %s", back.Item.Body, compact)
	}
}

func TestUnknownFieldOnKnownKindIsSkipped(t *testing.T) {
	var got Item
	if err := json.Unmarshal([]byte(`{"id":"i","kind":"reasoning","v":2,"summary":"s","later":1}`), &got); err != nil {
		t.Fatal(err)
	}
	if got.Body != (Reasoning{Summary: "s"}) {
		t.Errorf("got %+v", got.Body)
	}
}

func TestMalformedKnownItemIsAnError(t *testing.T) {
	var got Item
	err := json.Unmarshal([]byte(`{"id":"i","kind":"reasoning","summary":42}`), &got)
	if err == nil || !strings.Contains(err.Error(), "malformed reasoning") {
		t.Errorf("got %v", err)
	}
}

func TestItemWithoutBodyDoesNotEncode(t *testing.T) {
	if _, err := json.Marshal(Item{ID: "i"}); err == nil {
		t.Error("expected an error")
	}
}
