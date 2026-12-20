package event

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// allBodies has one value per registered kind, with every field set: see
// TestSamplesSetEveryField.
// sampleFile is a part that stands for an attached file.
var sampleFile = Part{Type: PartText, Text: "a note", Image: &Image{MediaType: "image/png", SHA256: "ab", Size: 3, Session: "ses_1", Capture: true}, Artifact: &Artifact{
	ID: "art_1", Session: "ses_1", Name: "notes.txt", Size: 2, MediaType: "text/plain", SHA256: "ab", HasMacros: true, Encrypted: true,
}}

func allBodies() []Body {
	tokens, done := int64(1200), int64(1793335128999)
	limit := 2.5
	return []Body{
		Sharing{Action: "override", By: "cli", Entries: []SharingEntry{{Audience: "peer:phone", Level: "view", Key: "SHA256:phone"}}, Inherit: true},
		UserMessage{Hop: 1, Content: []Part{sampleFile}, Source: SourceHuman, Mode: ModeNow},
		FolderGrant{Path: "/src/shop-api", Access: AccessRO, ReadOnly: []string{"/src/shop-api/secrets"}, Names: []string{"/r/vendor"}},
		NetworkGrant{Allow: true},
		GitWriteGrant{Allow: true},
		MCPSignIn{Server: "docs", URL: "https://mcp.example.com/", Remedy: RemedySignIn, StepUp: true, Text: "needs more access than the sign-in gave"},
		MCPServer{Server: "docs", State: ServerRunning, Process: &ProcessRef{PGID: 4242, Start: "s", Boot: "b", Mark: "m"}},
		ContextPrefix{
			Family: "anthropic", Model: "m", System: "frozen",
			Tools:  []ToolDefinition{{Name: "read", Description: "Read a file", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			Params: json.RawMessage(`{"max_tokens":1}`), CacheKey: "ses_1", ProjectionVersion: 1, Reason: "model switch", Images: &sampleTrue,
		},
		ModelOutput{Family: "anthropic", Items: []json.RawMessage{json.RawMessage(`{"type":"text","text":"ok"}`)}},
		Tombstone{Of: KindToolCall, Hash: "sha256:00"},
		AssistantMessage{Content: []Part{sampleFile}, Phase: PhaseFinalAnswer},
		Reasoning{Summary: "thinking"},
		ToolCall{
			ToolCallID: "tc_1", Tool: "edit", ToolKind: ToolKindEdit, Title: "Edit a.go",
			Locations: []Location{{Path: "a.go", Line: 42}}, Status: ToolCompleted,
			RawInput: json.RawMessage(`{"a":1}`), RawOutput: json.RawMessage(`"done"`),
			StartedAtMs: 1793335128412, CompletedAtMs: &done,
			Images: []Image{{MediaType: "image/png", SHA256: "ab", Size: 3, Session: "ses_1", Capture: true}}, Capture: &Capture{SHA256: "cd", Size: 4, Session: "ses_1"},
			Process: &ProcessRef{PGID: 4242, Start: "1793335128.000412", Boot: "1793300000.000001", Mark: "io.ergonlabs.omni.command.0f1e"},
			Seen:    &FileSeen{Path: "/w/a.go", Hash: "sha256:ef"},
		},
		Diff{ToolCallID: "tc_1", Changes: []FileChange{{
			Path: "a.go", Change: ChangeModify, From: "old/a.go", OldHash: "sha256:aa", NewHash: "sha256:bb",
			Patch: "@@ -1 +1 @@", Added: 1, Removed: 2, Omitted: 3, Binary: true,
		}}},
		Todo{Steps: []TodoStep{{Text: "step", Status: StepInProgress, TaskID: "tsk_1"}}},
		ApprovalRequest{
			ApprovalID: "apr_1", ToolCallID: "tc_1", TaskID: "tsk_1", Title: "Run go test",
			Question: "Allow omni to run this command?", Summary: "Run the tests", Described: true,
			Subject: Subject{
				Type: "tool", Tool: "bash", Command: "go test ./...", Escalation: EscalateNetwork,
				ResponseSchema: json.RawMessage(`{"type":"object"}`), FieldOrder: []string{"name"}, Source: "mcp:docs",
				Hosts: []string{"example.com:443"}, Unasked: 3,
				Action: &Action{Origin: "https://shop.example", Tier: TierBrowse, Class: ClassRead, Flow: FlowNone},
				Consequence: &Consequence{
					Summary: "Pay on https://shop.example", Site: "https://shop.example", Inside: "https://news.example", Frame: "https://ads.example", SendsTo: "https://pay.example", Unasked: 2,
					Browser: "in the signed-out browser", Data: "It uses words from your own request.",
					Undo: UndoNo, UndoText: "This can't be undone.", PersonOnly: true,
					Values: []ConsequenceValue{{Label: ValueTyped, Value: "48.20", Cut: 1}},
					Detail: &Capture{SHA256: "ab", Size: 9, Session: "ses_1"}, Grants: GrantSite,
				},
				Document: &DocumentPreview{Path: "plan.docx", Source: "old.docx", New: true, Before: "sha256:a", After: "sha256:b",
					Patch: "@@ changed paragraph @@\n- p2 old\n+ p2 new\n", Changes: 2, Omitted: 1, Cut: true,
					Cells: []DocumentCell{{Sheet: "Sheet1", Cell: "B2", Before: &CellValue{Kind: CellText, Value: "old"}, After: &CellValue{Kind: CellNumber, Value: "5"}}}},
				Server: &ServerStart{Origin: ServerOriginProject, Dir: "/repo/tools", DirWritable: true, Host: "xn--gthub-n2e.com",
					Place: ServerPlacePublic, LookAlike: "its host name mixes letters from Latin and Cyrillic in one part"},
				Schedule: &ScheduleTerms{When: "every Monday at 9:00", Title: "Monday tidy", Prompt: "tidy", Check: "ls", Cron: "0 9 * * 1",
					Where: "in this session", Limits: "Each run can go on for up to 1 hour.", Watch: "It first runs a command.", Awake: "It only runs while omni is running."},
				Wrapped: true,
			},
			ReasonCode: ReasonSandboxEscalation, Justification: "the tests need it",
			Options: []ApprovalOption{AllowOnce}, ExpiresAtMs: &done,
			Wake: &WakeRef{Peer: "priya-mac", PeerKey: "SHA256:fake", From: "priya-mac/shop/frontend", MessageID: "msg_1", Topic: "orders", Fork: "ses_2", Item: "itm_c_1", Link: "0123456789abcdef0123456789abcdef", NoReads: true},
		},
		Activity{
			ToolCallID: "tc_1", Tool: "browser_click", Outcome: StepRejected, Asked: true, Text: "Didn't pay on https://shop.example: nobody said yes.",
			Action: Action{Origin: "https://shop.example", Tier: TierBrowse, Class: ClassPay, Flow: FlowNone},
		},
		DocumentCheck{Turn: "turn_1", Files: []DocumentFile{{Path: "book.xlsx", Opens: true, New: true, Formulas: 3, Findings: []DocumentFinding{{
			Kind: "dropped", Feature: "comments", Count: 1, Items: []string{`comment on "Sheet1!B2"`}, Recalculate: true, Text: "It has 1 fewer comments than before this turn.",
		}}}}, Added: []string{"_v/check.csv"}},
		ApprovalDecision{ApprovalID: "apr_1", Decision: AllowOnce, By: "human", IsAutomatic: true, ReasonCode: ReasonSessionStopped, Response: json.RawMessage(`{"name":"Ada"}`), Message: "use the other folder", Stop: true, Confirmed: true},
		PeerMessage{PeerKey: "SHA256:fake-peer", Hop: 1, From: "peer", Type: "chat", Body: json.RawMessage(`"hello"`), Authority: "read", Urgent: true, Quiet: true, SenderTainted: true, Schedule: &ScheduleFiring{ID: "sch_1", SlotMs: 1, LateMs: 2, WrittenBy: "ses_1", WrittenByAgent: true, ApprovedBy: "cli", Check: &ScheduleCheck{ExitCode: 1, Output: "o", OutputBytes: 1}}, Grant: &MessageGrant{Topic: "contract", Source: "policy:1"}},
		Task{TaskID: "tsk_1", TaskKind: "bash", State: "running", SessionID: "ses_2", ExitCode: new(3), Signal: "terminated"},
		ChildSession{SessionID: "ses_2", ToolCallID: "tc_1", State: "running", Artifacts: []string{"branch:b"}},
		Result{Summary: "done", Artifacts: []string{"art_1"}, Status: "completed", SessionID: "ses_1", ToolCallID: "call_1"},
		ModelCall{
			ResponseRef: "001.response.sse",
			Status:      200,
			Gateway:     "acme",
			Flags:       []string{"dropped_frames"},
			Model:       "m", PrefixHash: "h", ThreadID: "a1", ThreadKind: ThreadSubagent, BodyRef: "sha256:ab",
			Link: &ThreadLink{
				ParentSession: "ses_1", ParentThread: "main", ChildThread: "a1",
				SpawnCallID: "toolu_1", SpawnTool: "Agent", SubagentType: "Explore", AgentName: "/root/x",
				Method: LinkToolResult, Confidence: ConfidenceExact, ResolvedAtSeq: 40,
			},
			PrefixParts:       []PrefixPart{{Name: "system", Hash: "sha256:ab"}},
			ProjectionVersion: 1,
			QueueMs:           5,
		},
		Usage{
			Scope: "turn",
			Models: []ModelUsage{{
				Provider: "anthropic", Model: "m", InputTokens: &tokens, OutputTokens: &tokens,
				CacheReadTokens: &tokens, CacheWriteTokens: &tokens, ReasoningTokens: &tokens,
				CacheWrite5mTokens: &tokens, CacheWrite1hTokens: &tokens, CacheWrite30mTokens: &tokens, CacheWrite12hTokens: &tokens,
				ServiceTier: "standard", Speed: "fast", InferenceGeo: "us", Flags: []string{"incomplete"},
			}},
			Context: &ContextUsage{Used: &tokens, Size: &done},
			Schemas: []SchemaUsage{{Source: "mcp:docs", Tools: 3, CatalogBytes: 900, NameBytes: 30, LoadedBytes: 200}},
			Cost:    &Cost{Amount: 0.04, Currency: "USD", Basis: "list"},
		},
		Compaction{Summarises: SeqRange{From: 1, To: 9}, Summary: "short", PrefixEpoch: 1, Keep: []uint64{3}, Model: "m", TokensBefore: 90, TokensAfter: 9, Requested: true},
		Taint{Reason: "peer", Source: "itm_1", By: TaintPeer, Via: TaintViaMessage},
		Notice{Level: "warn", Code: "drift", Text: "drift detected", Breaker: &Breaker{
			Cap: "session_max_tokens", Unit: "tokens", Limit: 100, Value: &limit, NewLimit: &limit, Allow: &limit, By: "someone",
		}, DocumentAsk: &DocumentAsk{Path: "/p/locked.pdf", Hash: "sha256:ab", Wrong: true},
			Route: &Route{Segment: "child", From: "big", To: "small", Receipt: "rcpt", Evidence: "receipt rcpt"}, Switch: &ModelSwitch{From: "big", To: "small"}, Tainted: true,
			Failure: &ModelFailure{Why: "bad_key", Provider: "OpenRouter", Host: "openrouter.ai", Family: "anthropic", Gateway: "openrouter", Fix: "replace_key", FixURL: "https://openrouter.ai/settings/credits", RetryInMs: 5000, Detail: "anthropic: auth (HTTP 401)"},
			PutBack: &PutBack{Turn: "t1", Paths: []string{"a.txt"}, Partial: true}},
	}
}

func sampleEntry(body Body) Entry {
	return Entry{
		Seq: 107, SessionID: "ses_1", Epoch: 3, TurnID: "trn_1", EmittedAtMs: 1793335128412,
		Item: Item{ID: "itm_1", Version: Version, Body: body},
	}
}

// sampleTrue is for a sample's optional flag.
var sampleTrue = true

// The round trip and the required-field tests only cover what the samples
// set, so a field added to a type without a sample fails here.
func TestSamplesSetEveryField(t *testing.T) {
	var walk func(path string, v reflect.Value)
	walk = func(path string, v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() {
				t.Errorf("%s is not set", path)
				return
			}
			walk(path, v.Elem())
		case reflect.Slice:
			if v.Len() == 0 {
				t.Errorf("%s is not set", path)
			}
			if v.Type() != reflect.TypeFor[json.RawMessage]() {
				for i := range v.Len() {
					walk(path, v.Index(i))
				}
			}
		case reflect.Struct:
			for i := range v.NumField() {
				if v.Type().Field(i).Tag.Get("json") != "-" { // never written
					walk(path+"."+v.Type().Field(i).Name, v.Field(i))
				}
			}
		default:
			if v.IsZero() {
				t.Errorf("%s is not set", path)
			}
		}
	}
	for _, body := range allBodies() {
		walk(reflect.TypeOf(body).Name(), reflect.ValueOf(body))
	}
}

func TestEveryKindRoundTrips(t *testing.T) {
	bodies := allBodies()
	if len(bodies) != len(bodyTypes) {
		t.Fatalf("test covers %d kinds, %d are registered", len(bodies), len(bodyTypes))
	}
	for _, body := range bodies {
		t.Run(string(body.ItemKind()), func(t *testing.T) {
			want := sampleEntry(body)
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
	for kind, body := range bodyTypes {
		for _, f := range fieldsOf(body.typ) {
			if f.name == "id" || f.name == "kind" || f.name == "v" {
				t.Errorf("%s declares a %q field", kind, f.name)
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

func TestMalformedItemIsAnError(t *testing.T) {
	for name, raw := range map[string]string{
		"wrong field type":     `{"id":"i","kind":"reasoning","v":1,"summary":42}`,
		"missing field":        `{"id":"i","kind":"reasoning","v":1}`,
		"null field":           `{"id":"i","kind":"reasoning","v":1,"summary":null}`,
		"missing nested field": `{"id":"i","kind":"todo","v":1,"steps":[{"status":"pending"}]}`,
		"null array element":   `{"id":"i","kind":"todo","v":1,"steps":[null]}`,
		"missing id":           `{"kind":"reasoning","v":1,"summary":"s"}`,
		"missing version":      `{"id":"i","kind":"reasoning","summary":"s"}`,
		"wrong id type":        `{"id":1,"kind":"reasoning","v":1,"summary":"s"}`,
		"no kind":              `{"id":"i","v":1}`,
		"empty kind":           `{"id":"i","kind":"","v":1}`,
		"kind is not a string": `{"id":"i","kind":5,"v":1}`,
		"null":                 `null`,
		"array":                `[]`,
		"string":               `"reasoning"`,
	} {
		t.Run(name, func(t *testing.T) {
			var got Item
			err := json.Unmarshal([]byte(raw), &got)
			if err == nil || !strings.Contains(err.Error(), "malformed") {
				t.Errorf("got %v, item %+v", err, got)
			}
		})
	}
}

// A field the writer has nothing for may be missing or null, and a nil slice
// encodes as null. None of that is malformed.
func TestOptionalAndNilAreNotMalformed(t *testing.T) {
	for _, raw := range []string{
		`{"id":"i","kind":"approval_request","v":1,"approvalId":"a","subject":{"type":"tool"},"title":"t","options":[],"taskId":null,"expiresAtMs":null}`,
		`{"id":"i","kind":"tool_call","v":1,"toolCallId":"c","tool":"t","toolKind":"later","title":"t","status":"later","completedAtMs":null}`,
	} {
		var got Item
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Errorf("%v in %s", err, raw)
		}
	}
	data, err := json.Marshal(Item{ID: "i", Body: Todo{}})
	if err != nil {
		t.Fatal(err)
	}
	var got Item
	if err := json.Unmarshal(data, &got); err != nil {
		t.Errorf("a nil list does not read back: %v in %s", err, data)
	}
}

func TestEntryNeedsItsEnvelope(t *testing.T) {
	const item = `"item":{"id":"i","kind":"reasoning","v":1,"summary":"s"}`
	for name, raw := range map[string]string{
		"no item":   `{"seq":1,"sessionId":"s","epoch":1,"emittedAtMs":1}`,
		"null item": `{"seq":1,"sessionId":"s","epoch":1,"emittedAtMs":1,"item":null}`,
		"no seq":    `{"sessionId":"s","epoch":1,"emittedAtMs":1,` + item + `}`,
		"no epoch":  `{"seq":1,"sessionId":"s","emittedAtMs":1,` + item + `}`,
	} {
		var got Entry
		if err := json.Unmarshal([]byte(raw), &got); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	var got Entry
	if err := json.Unmarshal([]byte(`{"seq":1,"sessionId":"s","epoch":1,"emittedAtMs":1,`+item+`}`), &got); err != nil {
		t.Errorf("turnId is optional, got %v", err)
	}
	if got.TurnID != "" || got.Item.Kind() != KindReasoning {
		t.Errorf("got %+v", got)
	}
}

// A kind we don't know may have any head at all: it is someone else's. All we
// need from it is its kind.
func TestUnknownKindNeedNotHaveOurHead(t *testing.T) {
	const raw = `{"id":17,"kind":"acme:thing","v":"two"}`
	var got Item
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind() != "acme:thing" {
		t.Errorf("got %+v", got)
	}
	out, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != raw {
		t.Errorf("got %s", out)
	}
}

// The decoder reuses its buffer, so an Unknown must own the bytes it keeps.
func TestUnknownKeepsItsOwnCopy(t *testing.T) {
	data := []byte(`{"id":"i","kind":"acme:thing"}`)
	var got Item
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := string(data)
	clear(data)
	if raw := got.Body.(Unknown).Raw; string(raw) != want {
		t.Errorf("got %q, want %q", raw, want)
	}
}

func TestItemWithoutBodyDoesNotEncode(t *testing.T) {
	if _, err := json.Marshal(Item{ID: "i"}); err == nil {
		t.Error("expected an error")
	}
}

func TestUnknownWithoutRawDoesNotEncode(t *testing.T) {
	if _, err := json.Marshal(Item{ID: "i", Body: Unknown{Type: "acme:thing"}}); err == nil {
		t.Error("expected an error")
	}
}

func TestItemWithoutVersionGetsThisBuilds(t *testing.T) {
	data, err := json.Marshal(Item{ID: "i", Body: Reasoning{Summary: "s"}})
	if err != nil {
		t.Fatal(err)
	}
	var got Item
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != Version {
		t.Errorf("got %d, want %d", got.Version, Version)
	}
}

// A newer writer's item is read as far as this build understands it.
func TestNewerVersionOfKnownKindStillReads(t *testing.T) {
	var got Item
	raw := `{"id":"i","kind":"reasoning","v":99,"summary":"s","later":{"a":1}}`
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 99 || got.Body != (Reasoning{Summary: "s"}) {
		t.Errorf("got %+v", got)
	}
}

// The turn travels on the item until the log moves it to the entry. If that
// never happens it must fail rather than vanish.
func TestItemStillCarryingItsTurnDoesNotEncode(t *testing.T) {
	entry := Entry{Seq: 1, Item: Item{ID: "i", TurnID: "trn_1", Body: Reasoning{Summary: "s"}}}
	if _, err := json.Marshal(entry); err == nil {
		t.Error("expected an error")
	}

	entry.TurnID, entry.Item.TurnID = entry.Item.TurnID, ""
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	var got Entry
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.TurnID != "trn_1" || got.Item.TurnID != "" {
		t.Errorf("got %+v", got)
	}
}

func TestToolCallWireFields(t *testing.T) {
	data, err := json.Marshal(Item{ID: "itm_1", Body: ToolCall{
		ToolCallID: "tc_1", Tool: "edit", ToolKind: ToolKindEdit, Title: "Edit a.go",
		Locations: []Location{{Path: "a.go", Line: 42}}, Status: ToolInProgress,
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"itm_1","kind":"tool_call","v":1,"toolCallId":"tc_1","tool":"edit","toolKind":"edit",` +
		`"title":"Edit a.go","locations":[{"path":"a.go","line":42}],"status":"in_progress"}`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}
}

// A link is fillable: a call with no link has none on the wire, and a later
// entry with the same item id adds it without touching the rest.
func TestModelCallLinkIsFilledInByALaterEntry(t *testing.T) {
	call := ModelCall{Model: "m", ThreadID: "a1", ThreadKind: ThreadSubagent, BodyRef: "sha256:ab"}
	first, err := json.Marshal(Entry{Seq: 7, Item: Item{ID: "itm_7", Body: call}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(first), `"link"`) {
		t.Errorf("an unlinked call has a link: %s", first)
	}

	call.Link = &ThreadLink{
		ParentSession: "ses_1", ParentThread: "main", ChildThread: "a1",
		Method: LinkPromptMatch, Confidence: ConfidenceAmbiguous,
	}
	partial, err := json.Marshal(Entry{Seq: 8, Item: Item{ID: "itm_7", Body: call}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(partial), `"spawnCallId"`) {
		t.Errorf("an unresolved link names a call: %s", partial)
	}

	resolved := *call.Link
	resolved.SpawnCallID, resolved.Method, resolved.Confidence = "toolu_1", LinkToolResult, ConfidenceExact
	resolved.ResolvedAtSeq = 40
	call.Link = &resolved
	last, err := json.Marshal(Entry{Seq: 9, Item: Item{ID: "itm_7", Body: call}})
	if err != nil {
		t.Fatal(err)
	}

	latest := map[ItemID]ModelCall{}
	for _, line := range [][]byte{first, partial, last} {
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		latest[e.Item.ID] = e.Item.Body.(ModelCall)
	}
	got := latest["itm_7"]
	if got.ThreadID != "a1" || got.Link == nil || got.Link.SpawnCallID != "toolu_1" || got.Link.Confidence != ConfidenceExact {
		t.Errorf("got %+v", got.Link)
	}
}

// Whatever reads as an item must write back out and read the same again, and
// render safely. Logs are read after a crash and after a downgrade.
func FuzzItem(f *testing.F) {
	for _, body := range allBodies() {
		data, err := json.Marshal(Item{ID: "i", Version: Version, Body: body})
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add([]byte(`{"kind":"acme:thing","\u001b":1}`))
	f.Add([]byte(`{"id":"i","kind":"notice","v":1,"level":"\u001b[2J","code":"\r","text":"a\nb"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var it Item
		if json.Unmarshal(data, &it) != nil {
			return
		}
		assertRow(t, it.Text())
		out, err := json.Marshal(it)
		if err != nil {
			t.Fatalf("%v for %s", err, data)
		}
		var back Item
		if err := json.Unmarshal(out, &back); err != nil {
			t.Fatalf("%v for %s, from %s", err, out, data)
		}
		if back.Kind() != it.Kind() {
			t.Errorf("kind %s became %s", it.Kind(), back.Kind())
		}
	})
}

func TestUnknownEscalationKeepsTheRestOfTheRequest(t *testing.T) {
	data := []byte(`{"id":"i","v":1,"kind":"approval_request","approvalId":"a","title":"t","options":["allow_once"],` +
		`"subject":{"type":"tool","tool":"bash","command":"ls","escalation":"everything","next":1},"reasonCode":"new_code"}`)
	var got Item
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	req, ok := got.Body.(ApprovalRequest)
	if !ok {
		t.Fatalf("%T", got.Body)
	}
	if req.Subject.Escalation != "everything" || req.Subject.Command != "ls" || req.ReasonCode != "new_code" || req.Title != "t" {
		t.Fatalf("%+v", req)
	}
}

func TestOldRequestsReasonIsNotADaemonCode(t *testing.T) {
	data := []byte(`{"id":"i","v":1,"kind":"approval_request","approvalId":"a","title":"t","options":[],"subject":{"type":"tool"},"reason":"session_tainted"}`)
	var got Item
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if req := got.Body.(ApprovalRequest); req.ReasonCode != "" {
		t.Fatalf("%+v", req)
	}
}

// An address in an approval is escaped down to printable ASCII, so nothing that
// draws as nothing can stand in it unseen; the mark for a query left out stays as it
// reads, and a literal escape in the address isn't taken for one.
func TestAnApprovalsAddressShowsEveryCharacter(t *testing.T) {
	c := Consequence{Summary: "Open a page", Site: "https://c.example", Browser: "b", UndoText: "u",
		Values: []ConsequenceValue{{Label: ValueAddress, Value: "https://c.example/n\ufe0f\u3164\\u2026\x1b?" + ScrubbedQuery}}}
	text := ApprovalRequest{Subject: Subject{Consequence: &c}}.text()
	want := `address: "https://c.example/n\ufe0f\u3164\\u2026\x1b?` + ScrubbedQuery + `"`
	if !strings.Contains(text, want) {
		t.Errorf("no %s in:\n%s", want, text)
	}
}
