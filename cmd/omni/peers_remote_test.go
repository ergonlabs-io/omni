package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
)

func TestParseRemoteWords(t *testing.T) {
	t.Parallel()
	got, err := parseRemoteWords([]string{"chat", "session.observe", "chat"})
	if err != nil || !slices.Equal(got, []string{"session.observe", "session.prompt"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	got, err = parseRemoteWords([]string{"approve", "attach", "chat"})
	if err != nil || !slices.Equal(got, []string{"session.observe", "session.prompt", "approval.decide"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := parseRemoteWords(nil); err != nil || len(got) != 0 {
		t.Fatalf("none: %v %v", got, err)
	}
	if _, err := parseRemoteWords([]string{"attach", "admin"}); err == nil || !strings.Contains(err.Error(), "attach, chat, approve or control") {
		t.Fatalf("unknown word: %v", err)
	}
	if w := remoteWords([]string{"approval.decide", "session.prompt"}); !slices.Equal(w, []string{"chat", "approve"}) {
		t.Fatalf("words: %v", w)
	}
}

func TestPeersAllowAndDeny(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	pin(t, openPeers(t, home), "laptop", "laptop-dev", newKey(t), "", nil)

	if _, _, err := omni(t, env, "peers", "allow", "laptop", "root"); exitCode(t, err) != exitUsage {
		t.Errorf("unknown word: %v", err)
	}
	if _, _, err := omni(t, env, "peers", "allow", "laptop"); exitCode(t, err) != exitUsage {
		t.Errorf("no words: %v", err)
	}
	if _, _, err := omni(t, env, "peers", "allow", "nobody", "chat"); err == nil {
		t.Error("allow for an unknown peer succeeded")
	}
	out, _, err := omni(t, env, "peers", "allow", "laptop", "attach", "chat")
	if err != nil || strings.TrimSpace(out) != "laptop may now: attach, chat" {
		t.Fatalf("allow: %v %q", err, out)
	}
	out, _, err = omni(t, env, "peers", "allow", "laptop", "approval.decide")
	if err != nil || !strings.Contains(out, "laptop may now: attach, chat, approve") || !strings.Contains(out, "only a no works there") {
		t.Fatalf("allow approve: %v %q", err, out)
	}
	p, _, _ := openPeers(t, home).ByName("laptop")
	if !slices.Equal(p.Remote, []string{"approval.decide", "session.observe", "session.prompt"}) {
		t.Fatalf("stored: %v", p.Remote)
	}
	if out, _, _ := omni(t, env, "peers"); !strings.Contains(out, "remote: attach, chat, approve") {
		t.Errorf("list: %q", out)
	}
	if out, _, _ := omni(t, env, "peers", "show", "laptop"); !strings.Contains(out, "remote control: attach, chat, approve") {
		t.Errorf("show: %q", out)
	}
	out, _, _ = omni(t, env, "peers", "show", "laptop", "--json")
	var shown struct{ Remote []string }
	if err := json.Unmarshal([]byte(out), &shown); err != nil || len(shown.Remote) != 3 {
		t.Errorf("show json: %v %q", err, out)
	}

	out, _, err = omni(t, env, "peers", "deny", "laptop", "chat")
	if err != nil || strings.TrimSpace(out) != "laptop may now: attach, approve\nnote: a yes to an approval on a session that took in outside content still needs a person at a terminal on this device, so from a remote device only a no works there." {
		t.Fatalf("deny one: %v %q", err, out)
	}
	out, _, err = omni(t, env, "peers", "deny", "laptop")
	if err != nil || strings.TrimSpace(out) != "laptop may do nothing on this device as a remote client" {
		t.Fatalf("deny all: %v %q", err, out)
	}
	if p, _, _ := openPeers(t, home).ByName("laptop"); len(p.Remote) != 0 {
		t.Fatalf("still allowed: %v", p.Remote)
	}
	if out, _, _ := omni(t, env, "peers", "show", "laptop", "--json"); !strings.Contains(out, `"remote": []`) {
		t.Errorf("show json empty: %q", out)
	}
}

func TestRewriteAddress(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{
		{"laptop/proj/fix", "Priya-Mac/proj/fix"},
		{"laptop/fix", "Priya-Mac/fix"},
		{"fix", "fix"},
		{"a/b/c/d", "a/b/c/d"},
	} {
		if got := rewriteAddress(c.in, "Priya-Mac"); got != c.want {
			t.Errorf("rewriteAddress(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ in, local, want string }{
		{"fix", "me", ""},
		{"me/fix", "me", ""},
		{"me/p/fix", "me", ""},
		{"laptop/p/fix", "me", "laptop"},
		{"laptop/fix", "me", "laptop"},
		{"", "me", ""},
		{"a/b/c/d", "me", ""},
	} {
		if got := remoteDevice(c.in, c.local); got != c.want {
			t.Errorf("remoteDevice(%q, %q) = %q, want %q", c.in, c.local, got, c.want)
		}
	}
}

func TestPeersMine(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	pin(t, openPeers(t, home), "laptop", "laptop-dev", newKey(t), "", nil)
	if _, _, err := omni(t, env, "peers", "mine"); exitCode(t, err) != exitUsage {
		t.Errorf("no name: %v", err)
	}
	out, _, err := omni(t, env, "peers", "mine", "laptop")
	if err != nil || !strings.Contains(out, "marked as one of your own devices") || !strings.Contains(out, "warning: only do this for a device that is yours") {
		t.Fatalf("mine: %v %q", err, out)
	}
	if p, _, _ := openPeers(t, home).ByName("laptop"); !p.Own {
		t.Fatal("not stored")
	}
	if out, _, _ := omni(t, env, "peers"); !strings.Contains(out, "yours") {
		t.Errorf("list: %q", out)
	}
	var shown []struct {
		Own bool `json:"own"`
	}
	out, _, _ = omni(t, env, "peers", "--json")
	if json.Unmarshal([]byte(out), &shown) != nil || len(shown) != 1 || !shown[0].Own {
		t.Errorf("json: %q", out)
	}
	if _, _, err := omni(t, env, "peers", "notmine", "laptop"); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := openPeers(t, home).ByName("laptop"); p.Own {
		t.Fatal("still marked")
	}
}
