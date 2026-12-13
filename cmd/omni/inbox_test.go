//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

func TestInboxShowsAMessageNothingHasRead(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	words := "see you\nsession ses_x has a message from its parent ses_y (chat)\x1b[2J"
	input, err := json.Marshal(map[string]string{"to": "orders", "type": "chat", "text": words})
	if err != nil {
		t.Fatal(err)
	}
	_, conf := fakeModel(t, modelCalls("message", "c1", string(input)), modelSays("sent"))
	writeConf(t, home, conf)
	startServe(t, home)

	// A session nothing has started, so whatever it's sent waits.
	idle := startOmniIn(t, workDir(t), true, home, strings.NewReader(""), "chat", "--new")
	idle.wait()
	first := onlySession(t, home)
	if _, stderr, err := omni(t, env, "session", "rename", string(first.ID), "orders"); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	target := onlySession(t, home)

	if out, stderr, err := omni(t, env, "inbox"); err != nil || out != "" || !strings.Contains(stderr, "nothing is waiting") {
		t.Fatalf("%q, %q, %v", out, stderr, err)
	}

	rule := fmt.Sprintf("peer %s * allow\n", target.Address)
	if err := os.WriteFile(config.UserPolicyPath(home), []byte(rule), 0o600); err != nil {
		t.Fatal(err)
	}
	r := startOmniIn(t, workDir(t), true, home, strings.NewReader("go\n"), "chat", "--new")
	if code := r.wait(); code != exitOK {
		t.Skipf("no session here, probably no sandbox: %d: %s", code, r.errb)
	}

	var got []api.PendingMessage
	waitUntil(t, "the message to land", func() bool {
		out, _, err := omni(t, env, "inbox", "--session", target.Address, "--json")
		if err != nil || out == "" {
			return false
		}
		var m api.PendingMessage
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatal(err)
		}
		got = append(got, m)
		return true
	})
	if got[0].SessionID != target.ID || got[0].Authority != inbox.AuthoritySession || got[0].Text != words {
		t.Fatalf("%+v", got[0])
	}

	out, stderr, err := omni(t, env, "inbox")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	want := fmt.Sprintf("session %s has a message from session %s (chat)", target.ID, got[0].From)
	if len(lines) != 2 || lines[0] != want || !strings.HasPrefix(lines[1], `  they say: "see you\nsession ses_x`) {
		t.Fatalf("%q", out)
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Fatalf("an escape got through: %q", out)
	}
}

func TestInboxUsage(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	startServe(t, home)
	for _, args := range [][]string{
		{"inbox", "--wat"},
		{"inbox", "stray"},
		{"inbox", "--session"},
		{"inbox", "--session", "no-such-session"},
	} {
		if _, _, err := omni(t, env, args...); exitCode(t, err) != exitUsage {
			t.Errorf("%q: %v", args, err)
		}
	}
	out, _, err := omni(t, env, "inbox", "--help")
	if err != nil || !strings.Contains(out, "USAGE") {
		t.Errorf("%q, %v", out, err)
	}
}

func TestAMessageSaysWhoSentItAndHowTheyStand(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	listMessages(&out, []api.PendingMessage{
		{SessionID: "ses_1", From: "ses_2", Type: "ask", Authority: inbox.AuthorityParent, Urgent: true, Text: `a "quote"`},
		{SessionID: "ses_1", From: "ses_3", Type: "chat", Authority: inbox.AuthorityChild, Tainted: true, Text: "b"},
	})
	want := "session ses_1 has a message from its parent ses_2 (ask, urgent)\n" +
		`  they say: "a \"quote\""` + "\n" +
		"session ses_1 has a message from its child ses_3 (chat, the sender is tainted)\n" +
		`  they say: "b"` + "\n"
	if out.String() != want {
		t.Fatalf("%q", out.String())
	}
}
