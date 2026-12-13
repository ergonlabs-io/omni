//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

func TestEscalationsCLIListsAndDismisses(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	_, conf := fakeModel(t, modelCalls("message", "escalate", `{"to":"person","type":"escalate","text":"Need your decision","urgent":true}`), modelSays("notified"))
	writeConf(t, home, conf)
	if err := os.WriteFile(config.UserPolicyPath(home), []byte("peer person escalate allow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startServe(t, home)
	if out, stderr, err := omni(t, env, "escalations"); err != nil || out != "" || !strings.Contains(stderr, "no escalations waiting") {
		t.Fatalf("empty list: %q %q %v", out, stderr, err)
	}
	run := startOmniIn(t, workDir(t), true, home, strings.NewReader("go\n"), "chat", "--new")
	if code := run.wait(); code != exitOK {
		t.Fatalf("session: %d %s", code, run.errb)
	}
	var item api.Escalation
	waitUntil(t, "person notification", func() bool {
		out, _, err := omni(t, env, "escalations", "--json")
		if err != nil || out == "" {
			return false
		}
		if err := json.Unmarshal([]byte(out), &item); err != nil {
			t.Fatal(err)
		}
		return true
	})
	if item.Text != "Need your decision" || !item.Urgent || item.Tainted {
		t.Fatalf("item: %+v", item)
	}
	if out, stderr, err := omni(t, env, "escalations"); err != nil || !strings.Contains(out, `they say: "Need your decision"`) {
		t.Fatalf("list: %q %q %v", out, stderr, err)
	}
	if out, stderr, err := omni(t, env, "escalations", "dismiss", item.ID); err != nil || out != "" {
		t.Fatalf("dismiss: %q %q %v", out, stderr, err)
	}
	if out, stderr, err := omni(t, env, "escalations", "--json"); err != nil || out != "" {
		t.Fatalf("dismissed list: %q %q %v", out, stderr, err)
	}
	for _, args := range [][]string{{"--wat"}, {"dismiss"}, {"dismiss", "a", "b"}} {
		if _, _, err := omni(t, env, append([]string{"escalations"}, args...)...); exitCode(t, err) != exitUsage {
			t.Errorf("usage %v: %v", args, err)
		}
	}
}
func TestEscalationCLIQuotesSenderText(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	listEscalations(&out, []api.Escalation{{ID: "item", From: "session", Text: "choose\nforged heading\x1b[2J", Urgent: true}})
	if strings.ContainsRune(out.String(), 0x1b) || !strings.Contains(out.String(), `they say: "choose\nforged heading`) {
		t.Fatalf("unsafe text: %q", out.String())
	}
}

func TestEscalationCLIMarksTaintedSender(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	listEscalations(&out, []api.Escalation{{ID: "clean", From: "a", Text: "x"}, {ID: "dirty", From: "b", Text: "y", Tainted: true}})
	lines := strings.Split(out.String(), "\n")
	if strings.Contains(lines[0], "tainted") || !strings.Contains(out.String(), "dirty from b (tainted") {
		t.Fatalf("taint marks: %q", out.String())
	}
}
