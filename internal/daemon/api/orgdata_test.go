package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// redacting is an org whose [redact] paths are secrets/**, **/*.pem and **/*.sqlite.
func redacting(s *Server) {
	p := &org.Policy{Org: "acme", Version: 1, RedactPaths: []string{"secrets/**", "**/*.pem", "**/*.sqlite"}}
	s.cfg.OrgPolicy = func() org.Status { return org.Status{Enrolled: true, Policy: p} }
}

func untrustedOrg(s *Server) {
	s.cfg.OrgPolicy = func() org.Status {
		return org.Status{Enrolled: true, Err: errors.New("organization policy: it expired")}
	}
}

// A message between sessions carries none of the org's [redact] paths: a ref to one
// (as written, in another case, through a link, as a file URL) refuses the message,
// and one named in its words is taken out, and the sender told.
func TestOrgRedactionOnOutboundMessages(t *testing.T) {
	_, h, parent, child := family(t, redacting)
	root := filepath.Join(h.home, "work", "s")
	if err := os.MkdirAll(filepath.Join(root, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secrets", "db.yaml"), []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "secrets"), filepath.Join(root, "docs")); err != nil {
		t.Fatal(err)
	}
	for i, ref := range []string{
		"secrets/db.yaml",
		"secrets/db.yaml:3",
		"Secrets/db.yaml",
		"src/../secrets/db.yaml",
		filepath.Join(root, "secrets", "db.yaml"),
		"docs/db.yaml",
		"file://" + filepath.Join(root, "secrets", "db.yaml"),
		"data/Customers.SQLITE",
	} {
		env := inbox.New("share-"+string(rune('a'+i)), "have a look", inbox.Metadata{Type: inbox.Share, Refs: []string{ref}})
		_, err := child.Mail.Post(context.Background(), "parent", env)
		if err == nil || !strings.Contains(err.Error(), "organization's policy") {
			t.Fatalf("%s: %v", ref, err)
		}
	}
	if got := peerMessages(t, parent); len(got) != 0 {
		t.Fatalf("refused content reached the recipient: %+v", got)
	}

	posted, err := child.Mail.Post(context.Background(), "parent", chat("words", "the password is in secrets/db.yaml, and src/a.go is fine"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tools.DescribeSecrets(posted.Redacted), "1 "+KindOrgPath) {
		t.Fatalf("sender told %+v", posted.Redacted)
	}
	got := peerMessages(t, parent)
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	var delivered inbox.Envelope
	if err := json.Unmarshal(got[0].Body, &delivered); err != nil {
		t.Fatal(err)
	}
	if text := delivered.Text(); strings.Contains(text, "secrets/db.yaml") || !strings.Contains(text, org.RedactedMarker) || !strings.Contains(text, "src/a.go") {
		t.Fatalf("delivered %q", text)
	}
	// A ref the org doesn't name goes as it is.
	ok := inbox.New("share-ok", "have a look", inbox.Metadata{Type: inbox.Share, Refs: []string{"src/a.go"}})
	if _, err := child.Mail.Post(context.Background(), "parent", ok); err != nil {
		t.Fatal(err)
	}
}

// An artifact whose content came from one of the org's [redact] paths doesn't go.
func TestOrgRedactionOnArtifacts(t *testing.T) {
	h, _, parent, child := artifactFamily(t)
	redacting(h.srv)
	put := func(key, source string) artifacts.Version {
		v, err := h.srv.cfg.ProjectArtifacts.Put(context.Background(), string(child.Meta.ProjectID), key, 0, artifacts.Version{Content: "x", SourceRef: source})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := put("cfg", "secrets/db.yaml")
	env := inbox.New("art", "here it is", inbox.Metadata{Type: inbox.Share, Refs: []string{v.Ref()}, Artifacts: []artifacts.Version{v}})
	if _, err := child.Mail.Post(context.Background(), "parent", env); err == nil || !strings.Contains(err.Error(), "organization's policy") {
		t.Fatalf("artifact from a redacted path: %v", err)
	}
	v = put("code", "src/a.go")
	env = inbox.New("art-ok", "here it is", inbox.Metadata{Type: inbox.Share, Refs: []string{v.Ref()}, Artifacts: []artifacts.Version{v}})
	if _, err := child.Mail.Post(context.Background(), "parent", env); err != nil {
		t.Fatalf("an artifact from elsewhere: %v", err)
	}
	if got := peerMessages(t, parent); len(got) != 1 {
		t.Fatalf("delivered %d", len(got))
	}
}

// With a policy it can't trust, nothing leaves a session.
func TestNoMessageLeavesUnderAnUntrustedOrg(t *testing.T) {
	_, _, parent, child := family(t, untrustedOrg)
	_, err := child.Mail.Post(context.Background(), "parent", chat("m", "hello"))
	if err == nil || !strings.Contains(err.Error(), "nothing leaves") {
		t.Fatalf("got %v", err)
	}
	if got := peerMessages(t, parent); len(got) != 0 {
		t.Fatalf("delivered %+v", got)
	}
}

// What a shared session shows a named client or paired device holds none of the
// org's [redact] paths: a tool call or diff that names one is withheld whole, as what
// it carries can be the file, and every other entry has them taken out of its words.
func TestOrgRedactionOnASharedSession(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = redacting
	h.start()
	c := &conn{s: h.srv, sharingName: "viewer"}
	// docs is a link to secrets, so a read of docs/db.yaml is one of secrets/db.yaml.
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(work, "docs")
	if err := os.Symlink(filepath.Join(work, "secrets"), linked); err != nil {
		t.Fatal(err)
	}
	withheld := func(item event.Item) bool {
		n, ok := c.sharedItem("", item).Body.(event.Notice)
		return ok && n.Code == "sharing_entry_withheld"
	}
	for name, body := range map[string]event.Body{
		"a read of one":   event.ToolCall{ToolCallID: "t1", Tool: "read", Title: "Read", RawInput: json.RawMessage(`{"path":"secrets/db.yaml"}`), RawOutput: json.RawMessage(`"password: hunter2"`)},
		"its location":    event.ToolCall{ToolCallID: "t2", Tool: "read", Title: "Read", Locations: []event.Location{{Path: "/work/app/secrets/db.yaml"}}},
		"what it saw":     event.ToolCall{ToolCallID: "t3", Tool: "read", Title: "Read", Seen: &event.FileSeen{Path: "/work/app/Secrets/db.yaml", Hash: "h"}},
		"a command":       event.ToolCall{ToolCallID: "t4", Tool: "bash", Title: "cat certs/web.pem", RawInput: json.RawMessage(`{"command":"cat certs/web.pem"}`)},
		"a link":          event.ToolCall{ToolCallID: "t7", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "cat link/key", RawInput: json.RawMessage(`{"command":"cat link/key"}`)},
		"a glob":          event.ToolCall{ToolCallID: "t8", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "cat sec*/key", RawInput: json.RawMessage(`{"command":"cat sec*/key"}`)},
		"a search":        event.ToolCall{ToolCallID: "t9", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "grep -r pw .", RawInput: json.RawMessage(`{"command":"grep -r pw ."}`)},
		"a background":    event.ToolCall{ToolCallID: "t10", Tool: "shell", Title: "run", Process: &event.ProcessRef{}},
		"a search's hits": event.ToolCall{ToolCallID: "t11", Tool: "search", ToolKind: event.ToolKindSearch, Title: "Search pw", RawInput: json.RawMessage(`{"pattern":"pw"}`), RawOutput: json.RawMessage(`"secrets/db.yaml:3: pw: hunter2"`)},
		"a diff":          event.Diff{Changes: []event.FileChange{{Path: "/work/app/secrets/db.yaml", Patch: "+password: x"}}},
		"an approval ask": event.ApprovalRequest{ToolCallID: "t5", Title: "Write /work/app/secrets/new.yaml", Subject: event.Subject{Type: "tool", Tool: "write"}},
	} {
		if !withheld(event.Item{ID: "i", Version: event.Version, Body: body}) {
			t.Errorf("%s: not withheld", name)
		}
	}
	// Words are kept, but not the path.
	msg := c.sharedItem("", event.Item{ID: "m", Version: event.Version, Body: event.AssistantMessage{Content: []event.Part{{Type: "text", Text: "I put it in secrets/db.yaml next to src/a.go"}}}})
	raw, _ := json.Marshal(msg)
	if strings.Contains(string(raw), "secrets/db.yaml") || !strings.Contains(string(raw), "src/a.go") {
		t.Fatalf("shared %s", raw)
	}
	// What can't be shown to stay outside the paths is withheld whole, path or not.
	for name, body := range map[string]event.Body{
		"an MCP script":                  event.ToolCall{ToolCallID: "u1", Tool: "mcp_script", ToolKind: event.ToolKindOther, Title: "Run a script", RawOutput: json.RawMessage(`"password: hunter2"`)},
		"an MCP tool":                    event.ToolCall{ToolCallID: "u2", Tool: "mcp__fs__read_file", ToolKind: event.ToolKindRead, Title: "read_file", RawInput: json.RawMessage(`{"path":"docs/db.yaml"}`)},
		"a wrapped agent's Task":         event.ToolCall{ToolCallID: "u3", Tool: "Task", ToolKind: event.ToolKindOther, Title: "Find the password"},
		"a kind omni can't name":         event.ToolCall{ToolCallID: "u4", Tool: "x", ToolKind: "teleport", Title: "x"},
		"a search":                       event.ToolCall{ToolCallID: "u5", Tool: "search", ToolKind: event.ToolKindSearch, Title: "Search pw", RawInput: json.RawMessage(`{"pattern":"pw"}`), RawOutput: json.RawMessage(`"docs/db.yaml:3: pw: hunter2"`)},
		"a read by a relative name only": event.ToolCall{ToolCallID: "u6", Tool: "read", ToolKind: event.ToolKindRead, Title: "Read", RawInput: json.RawMessage(`{"path":"docs/db.yaml"}`)},
		"an MCP tool that says it reads": event.ToolCall{ToolCallID: "u8", Tool: "mcp__fs__read_file", ToolKind: event.ToolKindRead, Title: "read_file", Locations: []event.Location{{Path: "/work/app/src/a.go"}}},
		"a read through a link":          event.ToolCall{ToolCallID: "u7", Tool: "read", ToolKind: event.ToolKindRead, Title: "Read", Locations: []event.Location{{Path: filepath.Join(linked, "db.yaml")}}},
	} {
		if !withheld(event.Item{ID: "i", Version: event.Version, Body: body}) {
			t.Errorf("%s: not withheld", name)
		}
	}
	// A read of another file, named by absolute path, goes as it is; so does thinking.
	for name, body := range map[string]event.Body{
		"a read":   event.ToolCall{ToolCallID: "t6", Tool: "read", ToolKind: event.ToolKindRead, Title: "Read", RawInput: json.RawMessage(`{"path":"src/a.go"}`), Locations: []event.Location{{Path: "/work/app/src/a.go"}}},
		"thinking": event.ToolCall{ToolCallID: "t12", Tool: "think", ToolKind: event.ToolKindThink, Title: "Think"},
	} {
		if withheld(event.Item{ID: "ok", Version: event.Version, Body: body}) {
			t.Errorf("%s was withheld", name)
		}
	}
	// The owner's own connection sees everything.
	owner := &conn{s: h.srv}
	if shown := owner.shown(event.Entry{Item: event.Item{ID: "o", Version: event.Version, Body: event.AssistantMessage{Content: []event.Part{{Type: "text", Text: "secrets/db.yaml"}}}}}); !strings.Contains(mustJSON(t, shown), "secrets/db.yaml") {
		t.Fatal("the owner lost a path")
	}
}

// With a policy it can't trust, a shared session shows no entry.
func TestASharedSessionShowsNothingUnderAnUntrustedOrg(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = untrustedOrg
	h.start()
	c := &conn{s: h.srv, sharingName: "viewer"}
	shown := c.sharedItem("", event.Item{ID: "m", Version: event.Version, Body: event.AssistantMessage{Content: []event.Part{{Type: "text", Text: "hello"}}}})
	if n, ok := shown.Body.(event.Notice); !ok || n.Code != "sharing_entry_withheld" {
		t.Fatalf("shown %+v", shown.Body)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// M3: session.todo, which a shared client may call, gives a step's words as the log
// would: with the org's [redact] paths taken out. The owner gets them whole.
func TestSessionTodoIsRedactedForASharedClient(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = redacting
	h.start()
	c := h.client("a")
	s := h.session(c, "a")
	h.seed(s.ID, event.Todo{Steps: []event.TodoStep{{Text: "rotate the key in secrets/db.yaml", Status: event.StepPending}}})
	todo := func(conn *conn) TodoResult {
		t.Helper()
		got, err := (&call{ctx: context.Background(), s: h.srv, c: conn}).sessionTodo(SessionRef{SessionID: s.ID})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := todo(&conn{s: h.srv, sharingName: "viewer"}); len(got.Steps) != 1 || strings.Contains(got.Steps[0].Text, "secrets/db.yaml") || !strings.Contains(got.Steps[0].Text, org.RedactedMarker) {
		t.Fatalf("shared: %+v", got.Steps)
	}
	if got := todo(&conn{s: h.srv}); got.Steps[0].Text != "rotate the key in secrets/db.yaml" {
		t.Fatalf("owner: %+v", got.Steps)
	}
	untrustedOrg(h.srv)
	h.srv.orgPolicy = orgCache{}
	if _, err := (&call{ctx: context.Background(), s: h.srv, c: &conn{s: h.srv, sharingName: "viewer"}}).sessionTodo(SessionRef{SessionID: s.ID}); err == nil {
		t.Fatal("an untrusted org let a shared client read the list")
	}
}
