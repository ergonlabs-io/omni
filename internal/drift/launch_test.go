package drift

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/record"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func TestLiveNoticeThenNextLaunch(t *testing.T) {
	home := t.TempDir()
	s := Store{home}
	observe(t, s, "1.0.0", fingerprint(t, request("old synthetic prefix")))
	var terminal bytes.Buffer
	rec, err := record.New(filepath.Join(home, "sessions"), "claude", "test", Launch(home, "claude", "", &terminal))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	header := http.Header{"User-Agent": {"claude-cli/2.0.0 (external, cli)"}}
	// Malformed, quota, subagent, and incomplete requests cannot claim a baseline.
	rec.Begin("POST", "/v1/messages", header, []byte("{"))
	probe := request("quota prefix")
	probe["max_tokens"] = 1
	raw, _ := json.Marshal(probe)
	rec.Begin("POST", "/v1/messages", header, raw)
	sub := header.Clone()
	sub.Set("X-Claude-Code-Agent-Id", "synthetic-child")
	rec.Begin("POST", "/v1/messages", sub, raw)
	rec.Begin("POST", "/v1/messages", header, []byte(`{"stream":true,"tools":[{"name":"Read"}],"max_tokens":64000}`))
	raw, _ = json.Marshal(request("new synthetic prefix with additional directions"))
	rec.Begin("POST", "/v1/messages", header, raw)
	// Detection is live: no response or recorder Close is needed for the notice.
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	id := event.SessionID(filepath.Base(rec.Dir()))
	deadline := time.Now().Add(3 * time.Second)
	var notice event.Notice
	for time.Now().Before(deadline) {
		entries, err := store.Peek(context.Background(), id, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeCode {
				notice = n
			}
		}
		if notice.Code != "" {
			break
		}
		time.Sleep(5 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	if notice.Code == "" || !strings.Contains(notice.Text, "1.0.0 → 2.0.0: system prompt") {
		t.Fatalf("no live notice: %+v", notice)
	}
	if terminal.Len() != 0 {
		t.Fatal("live detection wrote over the running terminal")
	}
	// Later requests cannot change the fingerprint or add duplicate notices.
	raw, _ = json.Marshal(request("a completely different later prefix"))
	rec.Begin("POST", "/v1/messages", header, raw)
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	meta, err := os.ReadFile(filepath.Join(rec.Dir(), ledger.SummaryFile))
	if err != nil || !strings.Contains(string(meta), `"agent_version": "2.0.0"`) {
		t.Fatalf("version not recorded: %s %v", meta, err)
	}
	Launch(home, "codex", "", &terminal)
	if terminal.Len() != 0 {
		t.Fatal("another agent consumed warning")
	}
	Launch(home, "claude", "", &terminal)
	if !strings.Contains(terminal.String(), notice.Text) {
		t.Fatalf("no next-launch warning: %q", terminal.String())
	}
	terminal.Reset()
	Launch(home, "claude", "", &terminal)
	if terminal.Len() != 0 {
		t.Fatal("terminal warning repeated")
	}
	entries, err := store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeCode {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d notices", count)
	}
}
func TestVersionDiscovery(t *testing.T) {
	for _, tc := range []struct{ agent, ua, want string }{
		{"claude", "claude-cli/2.3.1 (external, cli)", "2.3.1"},
		{"codex", "codex_cli_rs/0.104.0 (synthetic OS)", "0.104.0"},
		{"codex", "codex-cli/1.0.0-beta.1", "1.0.0-beta.1"},
		{"claude", "codex_cli_rs/1.0.0", ""},
		{"codex", "synthetic-sdk/1.0.0", ""},
		{"claude", "claude-cli/1.0.0/../../bad", ""},
	} {
		if got := versionFromUA(tc.agent, tc.ua); got != tc.want {
			t.Errorf("%q => %q, want %q", tc.ua, got, tc.want)
		}
	}
}
func TestVersionFallbackAndWirePrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OMNI_HOME", home)
	binary := filepath.Join(home, "fake-agent")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n[ \"$1\" = --version ] || exit 1\necho 'codex-cli 0.99.0'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, wire := range []string{"", "codex_cli_rs/1.2.3"} {
		rec, err := record.New(filepath.Join(home, "sessions"), "codex", "test", Launch(home, "codex", binary, nil))
		if err != nil {
			t.Fatal(err)
		}
		rec.Begin("POST", "/v1/responses", http.Header{"User-Agent": {wire}}, []byte(`{"instructions":"synthetic instructions","tools":[],"stream":true}`))
		if err := rec.Close(); err != nil {
			t.Fatal(err)
		}
		want := "0.99.0"
		if wire != "" {
			want = "1.2.3"
		}
		if _, ok := (Store{home}).readFingerprint("codex", want); !ok {
			t.Fatal("missing baseline for " + want)
		}
	}
}
func TestUnknownVersionAndRecordingOffLeaveNoState(t *testing.T) {
	home := t.TempDir()
	option := Launch(home, "claude", "", nil)
	rec, err := record.New(filepath.Join(home, "sessions"), "claude", "test", option)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(request("synthetic instructions"))
	rec.Begin("POST", "/v1/messages", nil, raw)
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat((Store{home}).dir()); !os.IsNotExist(err) {
		t.Fatal("unknown version created state")
	}
	offHome := t.TempDir()
	p, err := record.NewPresence(filepath.Join(offHome, "sessions"), "claude", Launch(offHome, "claude", "/does-not-exist", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat((Store{offHome}).dir()); !os.IsNotExist(err) {
		t.Fatal("unrecorded launch created state")
	}
}

func TestFirstFullRequestSurvivesLateVersion(t *testing.T) {
	home := t.TempDir()
	rec, err := record.New(filepath.Join(home, "sessions"), "claude", "test", Launch(home, "claude", "", nil))
	if err != nil {
		t.Fatal(err)
	}
	first := request("first full synthetic prefix")
	raw, _ := json.Marshal(first)
	rec.Begin("POST", "/v1/messages", nil, raw)
	raw, _ = json.Marshal(request("a different later prefix"))
	rec.Begin("POST", "/v1/messages", http.Header{"User-Agent": {"claude-cli/1.0"}}, raw)
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	got, ok := (Store{home}).readFingerprint("claude", "1.0")
	if !ok || got.System != fingerprint(t, first).System {
		t.Fatal("lost first full request while waiting for version")
	}
}
