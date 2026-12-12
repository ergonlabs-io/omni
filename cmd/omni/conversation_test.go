package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/gate"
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
		{"claude", "-pc", resumeAsk{asked: true, how: "claude -pc"}},
		{"claude", "-cp hi", resumeAsk{asked: true, how: "claude -cp"}},
		{"claude", "-rabc", resumeAsk{asked: true, how: "claude -rabc"}},
		{"claude", "-pr abc", resumeAsk{asked: true, how: "claude -pr"}},
		{"claude", "-pv", resumeAsk{}},
		{"claude", "--teleport", resumeAsk{asked: true, how: "claude --teleport"}},
		{"claude", "--teleport abc", resumeAsk{asked: true, how: "claude --teleport"}},
		// The last flag that resumes is the one that counts.
		{"claude", "--resume abc --resume", resumeAsk{asked: true, how: "claude --resume"}},
		{"claude", "--resume abc -c", resumeAsk{asked: true, how: "claude -c"}},
		{"claude", "--resume abc --from-pr", resumeAsk{asked: true, how: "claude --from-pr"}},
		{"claude", "-c --resume abc", resumeAsk{asked: true, id: "abc", how: "claude --resume"}},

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
		{"codex", "-c experimental_resume=/x.jsonl", resumeAsk{asked: true, how: "codex -c experimental_resume"}},
		{"codex", "--config=experimental_resume=/x.jsonl exec hi", resumeAsk{asked: true, how: "codex -c experimental_resume"}},
		{"codex", "-c model=x exec hi", resumeAsk{}},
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
			begin(t, c, "startup", "dirty")
			taintIt(t, dirty)
			clean, c := launchWith(t, home, agent.name)
			begin(t, c, "startup", "clean")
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

// begin is a conversation starting as the agent's hooks say, then a tool call from it.
func begin(t *testing.T, c *conversations, source, id string) {
	t.Helper()
	c.started(context.Background(), gate.Start{Conversation: id, Source: source})
	if err := c.seen(context.Background(), id); err != nil {
		t.Fatal(err)
	}
}

// conversationsWith is a home where one run took untrusted content into "dirty", and
// another held "clean" and didn't.
func conversationsWith(t *testing.T, agent string) string {
	t.Helper()
	home := conversationHome(t)
	dirty, c := launchWith(t, home, agent)
	begin(t, c, "startup", "dirty")
	taintIt(t, dirty)
	clean, c := launchWith(t, home, agent)
	begin(t, c, "startup", "clean")
	if clean.Tainted() {
		t.Fatal("a new conversation tainted its session")
	}
	return home
}

// What the agent's start hooks say decides what a conversation carries in. startup
// and clear are new; resume, compact of one not held, an in-run fork and a
// conversation no start announced are earlier ones: their taint comes in, and one omni
// hasn't seen taints.
func TestAStartSaysWhichConversationsAreNew(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		home := conversationsWith(t, agent)
		for _, run := range []struct {
			what    string
			starts  [][2]string // source and conversation, each then called from
			tainted bool
			says    string
		}{
			{"a new conversation", [][2]string{{"startup", "a"}}, false, ""},
			{"clear, then another new one", [][2]string{{"startup", "a"}, {"clear", "b"}}, false, ""},
			{"compact of the one held", [][2]string{{"startup", "a"}, {"compact", "a"}}, false, ""},
			{"resume of a clean one", [][2]string{{"startup", "a"}, {"resume", "clean"}}, false, ""},
			{"resume of a tainted one", [][2]string{{"startup", "a"}, {"resume", "dirty"}}, true, "took in untrusted content"},
			{"resume of one omni hasn't seen", [][2]string{{"startup", "a"}, {"resume", "never"}}, true, "hasn't seen"},
			{"compact of one not held", [][2]string{{"compact", "never"}}, true, "hasn't seen"},
			{"a fork in the run", [][2]string{{"startup", "a"}, {"fork", "f"}}, true, "hasn't seen"},
			{"a source omni doesn't know", [][2]string{{"teleport", "t"}}, true, "hasn't seen"},
			{"no start at all", [][2]string{{"", "quiet"}}, true, "hasn't seen"},
			// A start can't make an earlier conversation clean by calling it new.
			{"startup of a tainted one", [][2]string{{"startup", "dirty"}}, true, "took in untrusted content"},
		} {
			host, c := launchWith(t, home, agent)
			for _, st := range run.starts {
				if st[1] != "clean" && st[1] != "dirty" {
					// Each run's own, as a tainted run's conversations are tainted.
					st[1] += "-" + run.what
				}
				if st[0] == "" {
					if err := c.seen(context.Background(), st[1]); err != nil {
						t.Fatal(err)
					}
					continue
				}
				begin(t, c, st[0], st[1])
			}
			said := conversationNotices(t, host)
			if host.Tainted() != run.tainted || run.says != "" && (len(said) != 1 || !strings.Contains(said[0].Text, run.says)) {
				t.Errorf("%s, %s: tainted %t, %+v", agent, run.what, host.Tainted(), said)
			}
		}
	}
}

// The first conversation a launch hears of isn't trusted as new: a plain launch that
// picks up a tainted or unseen conversation with /resume is tainted.
func TestAResumeInAPlainLaunchCarriesItsTaint(t *testing.T) {
	home := conversationsWith(t, "claude")
	for _, id := range []string{"dirty", "never"} {
		host, c := launchWith(t, home, "claude")
		c.started(context.Background(), gate.Start{Conversation: id, Source: "resume"})
		if !host.Tainted() {
			t.Errorf("/resume of %s in a plain launch stayed clean", id)
		}
		// With no start hook at all, the same.
		host, c = launchWith(t, home, "claude")
		if err := c.seen(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		if !host.Tainted() {
			t.Errorf("a call from %s, unannounced, stayed clean", id)
		}
	}
}

// A child's conversation is new only when the agent's SubagentStart says so, and only
// up to maxChildren: spawn calls are no credit, and an unseen conversation is never
// written down as clean on their account.
func TestOnlyASubagentStartMakesAChildsConversationNew(t *testing.T) {
	home := conversationHome(t)
	host, c := launchWith(t, home, "codex")
	begin(t, c, "startup", "parent")
	for i := range 2 {
		_ = i
		if err := c.seen(context.Background(), "parent"); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.seen(context.Background(), "unseen"); err != nil {
		t.Fatal(err)
	}
	if !host.Tainted() {
		t.Fatal("an unannounced conversation after spawns stayed clean")
	}

	host, c = launchWith(t, home, "codex")
	begin(t, c, "startup", "parent2")
	for i := range maxChildren {
		c.started(context.Background(), gate.Start{Conversation: fmt.Sprint("child", i), Subagent: true})
	}
	if host.Tainted() {
		t.Fatal("a child's conversation tainted the session")
	}
	c.started(context.Background(), gate.Start{Conversation: "one too many", Subagent: true})
	if !host.Tainted() {
		t.Fatal("children past the cap were taken as new")
	}
	// A child's start is no way to call a tainted conversation new.
	host, c = launchWith(t, home, "codex")
	c.started(context.Background(), gate.Start{Conversation: "parent", Subagent: true})
	if !host.Tainted() {
		t.Fatal("a child's start cleaned a conversation a tainted session held")
	}
}

// A conversation held is looked at again on each call, so a taint another session
// has since noted against it comes in.
func TestAHeldConversationIsLookedAtAgain(t *testing.T) {
	home := conversationHome(t)
	host, c := launchWith(t, home, "claude")
	begin(t, c, "startup", "shared")
	other, oc := launchWith(t, home, "claude", "--resume", "shared")
	taintIt(t, other)
	_ = oc
	if host.Tainted() {
		t.Fatal("tainted before its next call")
	}
	if err := c.seen(context.Background(), "shared"); err != nil {
		t.Fatal(err)
	}
	if !host.Tainted() {
		t.Fatal("another session's taint of a conversation held didn't come in")
	}
}

// While the store can't take the session's taint, calls are refused, and go on once
// it can.
func TestCallsWaitForTheTaintToBeNoted(t *testing.T) {
	home := conversationHome(t)
	host, c := launchWith(t, home, "claude")
	begin(t, c, "startup", "c1")
	dir := filepath.Join(home, "run", "conversations", "claude")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		os.Chmod(filepath.Join(dir, e.Name()), 0o400)
	}
	taintIt(t, host)
	if !host.Tainted() {
		t.Fatal("the taint has to go in whatever the store says")
	}
	if os.Geteuid() != 0 {
		if err := c.seen(context.Background(), "c1"); err == nil {
			t.Fatal("a call went on with the taint not noted against its conversation")
		}
	}
	os.Chmod(dir, 0o700)
	for _, e := range entries {
		os.Chmod(filepath.Join(dir, e.Name()), 0o600)
	}
	if err := c.seen(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	if past, _ := c.store.Look("claude", "c1", "someone else"); !past.Tainted {
		t.Fatal("the taint wasn't noted once the store could take it")
	}
}

// A conversation is noted as tainted before the taint is in the session's log, and
// one the session takes up after it was tainted is noted as such too.
func TestATaintIsNotedAgainstEveryConversationHeld(t *testing.T) {
	home := conversationHome(t)
	host, c := launchWith(t, home, "codex")
	begin(t, c, "startup", "before")
	if err := c.seen(context.Background(), "before"); err != nil {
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
	c.started(context.Background(), gate.Start{Conversation: "after", Source: "startup"})
	if err := c.seen(context.Background(), "after"); err != nil {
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
	if err := c.seen(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
}

// A fork goes on under an ID of its own, so what it takes in isn't written against
// the conversation it came from.
func TestAForkDoesntHoldItsSource(t *testing.T) {
	for _, args := range [][]string{{"claude", "--resume", "clean", "--fork-session"}, {"codex", "fork", "clean"}} {
		home := conversationsWith(t, args[0])
		host, c := launchWith(t, home, args[0], args[1:]...)
		c.started(context.Background(), gate.Start{Conversation: "the-fork", Source: "fork"})
		if host.Tainted() {
			t.Fatalf("%q: the fork's own conversation tainted it", args)
		}
		taintIt(t, host)
		if past, _ := c.store.Look(args[0], "clean", "someone else"); past.Tainted {
			t.Errorf("%q: a fork's taint was written against its source", args)
		}
		if past, _ := c.store.Look(args[0], "the-fork", "someone else"); !past.Tainted {
			t.Errorf("%q: the fork's taint wasn't written against it", args)
		}
	}
}

// A session tainted before the launch took it up holds every conversation as tainted.
func TestASessionTaintedBeforeItsConversationsHoldsThemTainted(t *testing.T) {
	home := conversationHome(t)
	host := launchHost(t, home)
	taintIt(t, host)
	c := planConversations(home, "claude", nil, host)
	c.started(context.Background(), gate.Start{Conversation: "late", Source: "startup"})
	if past, _ := c.store.Look("claude", "late", "someone else"); !past.Tainted {
		t.Fatal("a conversation held by a tainted session reads as clean")
	}
}
