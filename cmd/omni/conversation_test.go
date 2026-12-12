package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/record"
)

func TestWhatALaunchAsksOfAnEarlierConversation(t *testing.T) {
	cases := []struct {
		agent string
		args  string
		want  resumeAsk
	}{
		{"claude", "", resumeAsk{}},
		{"claude", "-p hello", resumeAsk{}},
		{"claude", "--continue", resumeAsk{asked: true, how: "claude --continue"}},
		{"claude", "-c -p hi", resumeAsk{asked: true, how: "claude -c"}},
		{"claude", "--resume", resumeAsk{asked: true, how: "claude --resume"}},
		{"claude", "--resume abc", resumeAsk{asked: true, id: "abc", how: "claude --resume"}},
		{"claude", "-r abc --model x", resumeAsk{asked: true, id: "abc", how: "claude -r"}},
		{"claude", "--resume=abc", resumeAsk{asked: true, id: "abc", how: "claude --resume"}},
		{"claude", "--resume --model x", resumeAsk{asked: true, how: "claude --resume"}},
		{"claude", "--resume abc --fork-session", resumeAsk{asked: true, id: "abc", fork: true, how: "claude --resume"}},
		{"claude", "--fork-session -c", resumeAsk{asked: true, fork: true, how: "claude -c"}},
		{"claude", "--fork-session", resumeAsk{}},
		{"claude", "--from-pr 12", resumeAsk{asked: true, how: "claude --from-pr"}},
		{"claude", "-- --resume abc", resumeAsk{}},

		{"codex", "", resumeAsk{}},
		{"codex", "exec hello", resumeAsk{}},
		{"codex", "fix-the-resume-page", resumeAsk{}},
		{"codex", "exec resume-the-work", resumeAsk{}},
		{"codex", "resume", resumeAsk{asked: true, how: "codex resume"}},
		{"codex", "resume --last", resumeAsk{asked: true, how: "codex resume"}},
		{"codex", "resume abc", resumeAsk{asked: true, id: "abc", how: "codex resume"}},
		{"codex", "-m gpt resume abc", resumeAsk{asked: true, id: "abc", how: "codex resume"}},
		{"codex", "-c k=v --model=gpt resume -a never abc", resumeAsk{asked: true, id: "abc", how: "codex resume"}},
		{"codex", "exec resume abc next", resumeAsk{asked: true, id: "abc", how: "codex resume"}},
		{"codex", "e resume --last next", resumeAsk{asked: true, how: "codex resume"}},
		{"codex", "fork abc", resumeAsk{asked: true, id: "abc", fork: true, how: "codex fork"}},
		{"codex", "fork --last", resumeAsk{asked: true, fork: true, how: "codex fork"}},
		// A value omni doesn't know takes one is read as a command: a resume after it
		// is still one, though omni can't tell which conversation.
		{"codex", "--new-flag x resume abc", resumeAsk{asked: true, how: "codex resume"}},
		{"other", "--resume abc", resumeAsk{}},
	}
	for _, c := range cases {
		if got := resumeOf(c.agent, strings.Fields(c.args)); got != c.want {
			t.Errorf("%s %s: %+v, want %+v", c.agent, c.args, got, c.want)
		}
	}
}

// launchHost is a launch's session writer, as hostWriter makes it, with no daemon.
func launchHost(t *testing.T, home string) *api.Host {
	t.Helper()
	var taint taintWatch
	r, err := record.New(filepath.Join(home, "sessions"), "claude", "test", record.WithLogHost(hostWriter(home, nil, nil, &taint)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return taint.host.Load()
}

// conversationHome is a home with a short path, for the writer's socket.
func conversationHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	return home
}

// launchWith is a launch of agent with args, as far as conversations go: its taint
// carried in before the agent starts.
func launchWith(t *testing.T, home, agent string, args ...string) (*api.Host, *conversations) {
	t.Helper()
	host := launchHost(t, home)
	c := planConversations(home, agent, args, host)
	if err := c.atLaunch(context.Background()); err != nil {
		t.Fatal(err)
	}
	return host, c
}

func conversationNotices(t *testing.T, host *api.Host) []event.Notice {
	t.Helper()
	entries, err := host.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []event.Notice
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && strings.HasPrefix(n.Code, "conversation_") {
			out = append(out, n)
		}
	}
	return out
}

func taintIt(t *testing.T, host *api.Host) {
	t.Helper()
	if err := host.Mark(context.Background(), "tool", "mcp:demo"); err != nil {
		t.Fatal(err)
	}
}

// What one launch takes into a conversation, the next one that resumes it starts
// with, for both agents. Where omni can't tell which conversation is resumed, or has
// never seen it, the session starts tainted and says so.
func TestAResumedConversationCarriesItsTaint(t *testing.T) {
	for _, agent := range []struct {
		name                 string
		resume, cont, forkOf func(id string) []string
	}{
		{"claude",
			func(id string) []string { return []string{"--resume", id} },
			func(string) []string { return []string{"--continue"} },
			func(id string) []string { return []string{"--resume", id, "--fork-session"} }},
		{"codex",
			func(id string) []string { return []string{"resume", id} },
			func(string) []string { return []string{"resume", "--last"} },
			func(id string) []string { return []string{"fork", id} }},
	} {
		t.Run(agent.name, func(t *testing.T) {
			home := conversationHome(t)
			// One run holds a conversation and is tainted; another holds one and isn't.
			dirty, c := launchWith(t, home, agent.name)
			if err := c.seen(context.Background(), "dirty", false); err != nil {
				t.Fatal(err)
			}
			taintIt(t, dirty)
			clean, c := launchWith(t, home, agent.name)
			if err := c.seen(context.Background(), "clean", false); err != nil {
				t.Fatal(err)
			}
			if clean.Tainted() {
				t.Fatal("a new conversation tainted its session")
			}

			for _, run := range []struct {
				what    string
				args    []string
				tainted bool
				says    string
			}{
				{"a tainted conversation", agent.resume("dirty"), true, "took in untrusted content in an earlier session"},
				{"a clean one", agent.resume("clean"), false, ""},
				{"one omni can't tell", agent.cont(""), true, "without saying which"},
				{"one omni hasn't seen", agent.resume("never"), true, "a conversation omni hasn't seen"},
				{"a fork of a tainted one", agent.forkOf("dirty"), true, "took in untrusted content"},
				{"a fork of a clean one", agent.forkOf("clean"), false, ""},
			} {
				host, _ := launchWith(t, home, agent.name, run.args...)
				if host.Tainted() != run.tainted {
					t.Errorf("resuming %s (%q): tainted %t", run.what, run.args, host.Tainted())
				}
				said := conversationNotices(t, host)
				if run.says == "" && len(said) != 0 || run.says != "" && (len(said) != 1 || !strings.Contains(said[0].Text, run.says) || !strings.Contains(said[0].Text, "risky actions need a person's yes")) {
					t.Errorf("resuming %s: %+v", run.what, said)
				}
			}

			// A resume goes on under the conversation's ID, and what it takes in goes
			// into the conversation for the next resume, though no hook ever reported
			// the ID, as with no gate.
			_, c = launchWith(t, home, agent.name, agent.resume("clean")...)
			taintIt(t, c.host)
			if host, _ := launchWith(t, home, agent.name, agent.resume("clean")...); !host.Tainted() {
				t.Error("the taint a resumed conversation took in didn't carry to the next resume")
			}
		})
	}
}

// A conversation reported by the agent's hooks carries in its taint too, so an ID
// reused without a resume flag can't start clean. A second conversation in one run may
// be an earlier one, so unless omni saw it clean, the session is tainted.
func TestAConversationAHookReportsCarriesItsTaint(t *testing.T) {
	home := conversationHome(t)
	dirty, c := launchWith(t, home, "claude")
	if err := c.seen(context.Background(), "dirty", false); err != nil {
		t.Fatal(err)
	}
	taintIt(t, dirty)
	_, c = launchWith(t, home, "claude")
	if err := c.seen(context.Background(), "clean", false); err != nil {
		t.Fatal(err)
	}

	host, c := launchWith(t, home, "claude")
	if err := c.seen(context.Background(), "dirty", false); err != nil {
		t.Fatal(err)
	}
	if !host.Tainted() || len(conversationNotices(t, host)) != 1 {
		t.Fatalf("a tainted conversation came back clean: %+v", conversationNotices(t, host))
	}

	host, c = launchWith(t, home, "claude")
	for _, id := range []string{"new", "new", "clean"} {
		if err := c.seen(context.Background(), id, false); err != nil {
			t.Fatal(err)
		}
	}
	if host.Tainted() {
		t.Fatal("moving to a conversation omni saw clean tainted the session")
	}
	if err := c.seen(context.Background(), "other", false); err != nil {
		t.Fatal(err)
	}
	if said := conversationNotices(t, host); !host.Tainted() || len(said) != 1 || !strings.Contains(said[0].Text, "moved to another conversation") {
		t.Fatalf("moving to a conversation omni hasn't seen: %t %+v", host.Tainted(), said)
	}
	// Every conversation the session held now carries its taint.
	for _, id := range []string{"new", "clean", "other"} {
		if next, _ := launchWith(t, home, "claude", "--resume", id); !next.Tainted() {
			t.Errorf("%s doesn't carry the taint of the session that held it", id)
		}
	}
	// Another agent's conversation of the same ID is another conversation.
	if next, _ := launchWith(t, home, "codex", "resume", "dirty"); !next.Tainted() {
		t.Error("codex has never seen dirty, so its resume is one omni can't tell")
	}
}

// A conversation is noted as tainted before the taint is in the session's log, and
// one the session takes up after it was tainted is noted as such too.
func TestATaintIsNotedAgainstEveryConversationHeld(t *testing.T) {
	home := conversationHome(t)
	host, c := launchWith(t, home, "codex")
	if err := c.seen(context.Background(), "before", false); err != nil {
		t.Fatal(err)
	}
	past, _ := c.store.Look("codex", "before", "someone else")
	if past.Tainted {
		t.Fatal("clean")
	}
	taintIt(t, host)
	if past, _ := c.store.Look("codex", "before", "someone else"); !past.Tainted {
		t.Fatal("the taint wasn't noted against the conversation held")
	}
	if err := c.seen(context.Background(), "after", false); err != nil {
		t.Fatal(err)
	}
	if past, _ := c.store.Look("codex", "after", "someone else"); !past.Tainted {
		t.Fatal("a conversation taken up by a tainted session reads as clean")
	}
}

// With no session to tie there is nothing to do, and nothing breaks.
func TestNoConversationsWithoutASession(t *testing.T) {
	if c := planConversations("", "claude", []string{"--continue"}, nil); c != nil {
		t.Fatal(c)
	}
	var c *conversations
	if err := c.atLaunch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.seen(context.Background(), "x", false); err != nil {
		t.Fatal(err)
	}
}

// A child the agent starts may call from a conversation of its own, which is new and
// doesn't taint the session: one for each child started, and no more.
func TestAChildsConversationIsNotASwitch(t *testing.T) {
	home := conversationHome(t)
	host, c := launchWith(t, home, "codex")
	for _, call := range []struct {
		id    string
		spawn bool
	}{{"parent", false}, {"parent", true}, {"child", false}, {"child", false}, {"parent", false}} {
		if err := c.seen(context.Background(), call.id, call.spawn); err != nil {
			t.Fatal(err)
		}
	}
	if host.Tainted() {
		t.Fatal("a child's conversation tainted the session")
	}
	if err := c.seen(context.Background(), "another", false); err != nil {
		t.Fatal(err)
	}
	if !host.Tainted() {
		t.Fatal("a second new conversation with one child started didn't taint the session")
	}
}
