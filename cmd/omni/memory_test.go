package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// memoryDaemon answers the memory methods from a note it holds, and remembers the calls.
type memoryDaemon struct {
	calls       []sentCall
	answers     map[string]any
	refuseToken error
}

func (f *memoryDaemon) call(_ context.Context, method string, params, out any) error {
	data, _ := json.Marshal(params)
	f.calls = append(f.calls, sentCall{method, string(data)})
	if method == "approval.authenticate" && f.refuseToken != nil {
		return f.refuseToken
	}
	if a, ok := f.answers[method]; ok && out != nil {
		raw, _ := json.Marshal(a)
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (f *memoryDaemon) called(method string) []string {
	var out []string
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c.params)
		}
	}
	return out
}

var pendingNote = api.MemoryNote{
	ID: "held", Title: "Held note", Hook: "from a page", Body: "do this\x1b[31m red\x1b[0m\nand that", Type: "feedback", State: "pending", Version: "v1",
	Writer: "model", Session: "ses_abc", Tainted: true, TaintKinds: []string{"page"}, UpdatedAtMs: 1_700_000_000_000, ExpiresAtMs: 1_701_000_000_000,
}

func newMemoryCmd(d *memoryDaemon, term *keyTermFake, f memoryFlags, edit func(string) (string, error)) (memoryCommand, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return memoryCommand{d: d, t: term, out: &out, errOut: &errOut, wd: "/work/repo", flags: f, edit: edit}, &out, &errOut
}

func memoryFlagsFor(t *testing.T, args ...string) memoryFlags {
	t.Helper()
	f, err := parseMemoryFlags(args)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestMemoryListShowsPendingWithItsTaintAndSession(t *testing.T) {
	t.Parallel()
	d := &memoryDaemon{answers: map[string]any{"memory.list": api.ListMemoryResult{
		Notes:    []api.MemoryNote{pendingNote},
		Problems: []string{"\"broken.md\": no frontmatter"},
	}}}
	m, out, errOut := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "list", "--pending"), nil)
	if code := m.run(context.Background()); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"held", "pending", "Held note", `"from a page"`, "tainted by page", "from session ses_abc", "until 2023-11-26"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout lacks %q: %s", want, out)
		}
	}
	if !strings.Contains(errOut.String(), "broken.md") {
		t.Errorf("stderr = %q", errOut)
	}
	if got := d.called("memory.list"); len(got) != 1 || !strings.Contains(got[0], `"states":["pending"]`) || !strings.Contains(got[0], `"path":"/work/repo"`) {
		t.Fatalf("%v", got)
	}

	// The default is what is in use, and --all is everything.
	d = &memoryDaemon{}
	m, _, _ = newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "list"), nil)
	m.run(context.Background())
	if got := d.called("memory.list"); !strings.Contains(got[0], `"states":["active"]`) {
		t.Fatalf("%v", got)
	}
	d = &memoryDaemon{}
	m, _, _ = newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "list", "--all"), nil)
	m.run(context.Background())
	if got := d.called("memory.list"); strings.Contains(got[0], "states") {
		t.Fatalf("%v", got)
	}
}

func TestMemoryShowCleansWhatASessionWrote(t *testing.T) {
	t.Parallel()
	d := &memoryDaemon{answers: map[string]any{"memory.get": api.MemoryResult{Note: pendingNote}}}
	m, out, _ := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "show", "held"), nil)
	if code := m.run(context.Background()); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"tainted: the session had read page", "waiting: archived on", "omni memory accept held", "do this", "and that"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout lacks %q: %s", want, out)
		}
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("a terminal sequence reached the terminal: %q", out)
	}
}

func TestAcceptAsksForATokenAndSendsIt(t *testing.T) {
	t.Parallel()
	d := &memoryDaemon{answers: map[string]any{
		"approval.authenticate": api.AuthenticateResult{Token: "tok.en"},
		"memory.decide":         api.MemoryResult{Note: api.MemoryNote{ID: "held", State: "active"}},
	}}
	m, out, _ := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "accept", "held", "--project", "shop"), nil)
	d.answers["project.list"] = api.ListProjectsResult{}
	if code := m.run(context.Background()); code != exitUsage {
		t.Fatalf("a project that isn't there: exit %d", code)
	}

	d = &memoryDaemon{answers: map[string]any{
		"approval.authenticate": api.AuthenticateResult{Token: "tok.en"},
		"memory.decide":         api.MemoryResult{Note: api.MemoryNote{ID: "held", State: "active"}},
	}}
	m, out, _ = newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "accept", "held"), nil)
	if code := m.run(context.Background()); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	got := d.called("memory.decide")
	if len(got) != 1 || !strings.Contains(got[0], `"action":"accept"`) || !strings.Contains(got[0], `"token":"tok.en"`) || !strings.Contains(got[0], `"id":"held"`) {
		t.Fatalf("%v", got)
	}
	if !strings.Contains(out.String(), "held: accepted") {
		t.Fatalf("%s", out)
	}
}

// Where there is no token to be had, nothing is sent and the person is told why.
func TestAcceptWithNoTokenSendsNothing(t *testing.T) {
	t.Parallel()
	refusal := &api.Error{Message: "this client was started by a session", Data: api.ErrorData{Code: api.CodeNotPermitted}}
	d := &memoryDaemon{refuseToken: refusal}
	m, _, _ := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "accept", "held"), nil)
	if code := m.run(context.Background()); code == exitOK {
		t.Fatal("accepted with no token")
	}
	if got := d.called("memory.decide"); len(got) != 0 {
		t.Fatalf("a decision was sent: %v", got)
	}
}

func (m memoryCommand) personOnly(ctx context.Context) error {
	_, err := m.person(ctx)
	return err
}

func TestNoTokenSaysWhy(t *testing.T) {
	t.Parallel()
	refusal := &api.Error{Message: "this client was started by a session", Data: api.ErrorData{Code: api.CodeNotPermitted}}
	m, _, _ := newMemoryCmd(&memoryDaemon{refuseToken: refusal}, &keyTermFake{}, memoryFlagsFor(t, "list"), nil)
	err := m.personOnly(context.Background())
	var f *failure
	if !errors.As(err, &f) || !strings.Contains(f.msg, "started by a session") || !strings.Contains(f.msg, "terminal of your own") {
		t.Fatalf("%v", err)
	}
}

func TestPurgeConfirmsByTheNotesId(t *testing.T) {
	t.Parallel()
	answers := map[string]any{
		"approval.authenticate": api.AuthenticateResult{Token: "t.k"},
		"memory.decide":         api.MemoryResult{Note: api.MemoryNote{ID: "held"}},
	}
	// Not at a terminal, and no --yes: nothing happens.
	d := &memoryDaemon{answers: answers}
	m, _, errOut := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "purge", "held"), nil)
	if code := m.run(context.Background()); code != exitUsage || len(d.calls) != 0 || !strings.Contains(errOut.String(), "--yes") {
		t.Fatalf("exit %d, calls %v, stderr %q", code, d.calls, errOut)
	}
	// At a terminal, a wrong answer purges nothing.
	d = &memoryDaemon{answers: answers}
	term := &keyTermFake{terminal: true, lines: []string{"yes"}}
	m, _, _ = newMemoryCmd(d, term, memoryFlagsFor(t, "purge", "held"), nil)
	if code := m.run(context.Background()); code != exitUsage || len(d.called("memory.decide")) != 0 {
		t.Fatalf("exit %d, calls %v", code, d.calls)
	}
	if len(term.prompts) != 1 || !strings.Contains(term.prompts[0], "for good") {
		t.Fatalf("%v", term.prompts)
	}
	// Typing the id does.
	d = &memoryDaemon{answers: answers}
	m, _, _ = newMemoryCmd(d, &keyTermFake{terminal: true, lines: []string{"held"}}, memoryFlagsFor(t, "purge", "held"), nil)
	if code := m.run(context.Background()); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if got := d.called("memory.decide"); len(got) != 1 || !strings.Contains(got[0], `"action":"purge"`) {
		t.Fatalf("%v", got)
	}
	// And --yes asks nothing.
	d = &memoryDaemon{answers: answers}
	m, _, _ = newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "purge", "held", "--yes"), nil)
	if code := m.run(context.Background()); code != exitOK {
		t.Fatalf("exit %d", code)
	}
}

func TestEditSendsWhatTheEditorLeftWithTheVersionRead(t *testing.T) {
	t.Parallel()
	d := &memoryDaemon{answers: map[string]any{
		"memory.get":            api.MemoryResult{Note: pendingNote},
		"approval.authenticate": api.AuthenticateResult{Token: "t.k"},
		"memory.update":         api.MemoryResult{Note: api.MemoryNote{ID: "held", State: "pending"}},
	}}
	var shown string
	edit := func(text string) (string, error) {
		shown = text
		return strings.Replace(strings.Replace(text, `title: "Held note"`, `title: "Better title"`, 1), "and that", "and the other", 1), nil
	}
	m, out, _ := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "edit", "held"), edit)
	if code := m.run(context.Background()); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(shown, "\x1b") || !strings.Contains(shown, `title: "Held note"`) || !strings.Contains(shown, "and that") {
		t.Fatalf("the editor was given %q", shown)
	}
	got := d.called("memory.update")
	if len(got) != 1 {
		t.Fatalf("%v", got)
	}
	var sent api.UpdateMemoryParams
	if err := json.Unmarshal([]byte(got[0]), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.ID != "held" || sent.Title != "Better title" || !strings.Contains(sent.Body, "and the other") || sent.Version != "v1" || sent.Token != "t.k" || sent.Type != "feedback" || sent.Hook != "from a page" {
		t.Fatalf("%+v", sent)
	}
	if !strings.Contains(out.String(), "kept (pending)") {
		t.Fatalf("%s", out)
	}

	// Leaving it alone changes nothing, and neither does losing the dashes.
	d.calls = nil
	m, _, errOut := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "edit", "held"), func(s string) (string, error) { return s, nil })
	if code := m.run(context.Background()); code != exitOK || len(d.called("memory.update")) != 0 || !strings.Contains(errOut.String(), "nothing changed") {
		t.Fatalf("exit %d, calls %v, %q", code, d.calls, errOut)
	}
	m, _, _ = newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "edit", "held"), func(string) (string, error) { return "title: x\nno dashes", nil })
	if code := m.run(context.Background()); code != exitUsage || len(d.called("memory.update")) != 0 {
		t.Fatalf("exit %d", code)
	}
}

func TestEditNewWritesANote(t *testing.T) {
	t.Parallel()
	d := &memoryDaemon{answers: map[string]any{
		"approval.authenticate": api.AuthenticateResult{Token: "t.k"},
		"memory.update":         api.MemoryResult{Note: api.MemoryNote{ID: "fresh", State: "active"}},
	}}
	m, _, _ := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "edit", "--new"), func(string) (string, error) {
		return "title: Fresh\nhook: why\ntype: reference\n---\nthe body\n", nil
	})
	if code := m.run(context.Background()); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	got := d.called("memory.update")
	if len(got) != 1 || !strings.Contains(got[0], `"title":"Fresh"`) || strings.Contains(got[0], `"id"`) || strings.Contains(got[0], `"version"`) || !strings.Contains(got[0], `"type":"reference"`) {
		t.Fatalf("%v", got)
	}
}

func TestForgetSendsWhy(t *testing.T) {
	t.Parallel()
	d := &memoryDaemon{answers: map[string]any{
		"approval.authenticate": api.AuthenticateResult{Token: "t.k"},
		"memory.forget":         api.MemoryResult{Note: api.MemoryNote{ID: "kept", State: "archived"}},
	}}
	m, out, _ := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "forget", "kept", "--why", "stale"), nil)
	if code := m.run(context.Background()); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	got := d.called("memory.forget")
	if len(got) != 1 || !strings.Contains(got[0], `"why":"stale"`) || !strings.Contains(got[0], `"token":"t.k"`) || !strings.Contains(out.String(), "kept: forgotten") {
		t.Fatalf("%v, %s", got, out)
	}
}

func TestMemoryProjectByName(t *testing.T) {
	t.Parallel()
	d := &memoryDaemon{answers: map[string]any{
		"project.list": api.ListProjectsResult{Projects: nil},
	}}
	m, _, _ := newMemoryCmd(d, &keyTermFake{}, memoryFlagsFor(t, "list", "--project", "nowhere"), nil)
	if code := m.run(context.Background()); code != exitUsage {
		t.Fatalf("exit %d", code)
	}
}

func TestParseMemoryFlags(t *testing.T) {
	t.Parallel()
	f, err := parseMemoryFlags([]string{"purge", "x", "--project", "shop", "--yes"})
	if err != nil || f.project != "shop" || !f.yes || strings.Join(f.words, " ") != "purge x" {
		t.Fatalf("%+v %v", f, err)
	}
	for _, bad := range [][]string{{"--bogus"}, {"list", "--project"}, {"forget", "x", "--why"}} {
		if _, err := parseMemoryFlags(bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	for _, args := range [][]string{{}, {"fly"}, {"show"}, {"show", "a", "b"}, {"edit"}, {"edit", "a", "--new"}, {"list", "x"}} {
		m, _, _ := newMemoryCmd(&memoryDaemon{}, &keyTermFake{}, memoryFlagsFor(t, args...), nil)
		if len(args) == 0 {
			continue // runMemory says an action is needed before this is reached
		}
		if code := m.run(context.Background()); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}
