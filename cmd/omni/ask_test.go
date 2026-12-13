//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

func item(b event.Body) event.Entry { return event.Entry{Item: event.Item{Body: b}} }

func spoke(text string) event.Entry {
	return item(event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: text}}})
}

func notice(code string) event.Entry {
	return item(event.Notice{Code: code, Text: "because"})
}

var (
	emptySlot = item(event.ModelOutput{Items: []json.RawMessage{}})
	filled    = item(event.ModelOutput{Items: []json.RawMessage{json.RawMessage(`{}`)}})
)

func TestAskWaitsForTheTurnThatReadTheQuestion(t *testing.T) {
	t.Parallel()
	const new, old = "the answer", "from before the question"
	for name, tc := range map[string]struct {
		log []event.Entry
		end string
		say string
	}{
		"a turn of its own": {
			log: []event.Entry{notice(api.NoticeTurnStarted), emptySlot, spoke(new), filled, notice(api.NoticeTurnCompleted)},
			end: api.NoticeTurnCompleted, say: new,
		},
		// The response in flight when the question landed was written without it.
		"a turn that finishes first": {
			log: []event.Entry{spoke(old), filled, notice(api.NoticeTurnCompleted),
				notice(api.NoticeTurnStarted), emptySlot, spoke(new), filled, notice(api.NoticeTurnCompleted)},
			end: api.NoticeTurnCompleted, say: new,
		},
		// A step after the question reads it, in the same turn.
		"the next step of a turn": {
			log: []event.Entry{spoke(old), filled, emptySlot, spoke(new), filled, notice(api.NoticeTurnCompleted)},
			end: api.NoticeTurnCompleted, say: new,
		},
		"a last step with nothing to say": {
			log: []event.Entry{emptySlot, spoke(new), filled, emptySlot, filled, notice(api.NoticeTurnCompleted)},
			end: api.NoticeTurnCompleted, say: new,
		},
		"a turn that failed first": {
			log: []event.Entry{notice("turn_failed"), notice(api.NoticeTurnStarted), emptySlot, spoke(new), filled, notice(api.NoticeTurnCompleted)},
			end: api.NoticeTurnCompleted, say: new,
		},
		"a failure after reading it": {
			log: []event.Entry{notice(api.NoticeTurnStarted), notice("turn_failed")},
			end: "turn_failed",
		},
		"stopped before reading it": {
			log: []event.Entry{spoke(old), filled, notice(api.NoticeTurnInterrupted)},
			end: api.NoticeTurnInterrupted,
		},
		"a run that can't start": {
			log: []event.Entry{notice("session_cannot_run")},
			end: "session_cannot_run",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := &awaited{warn: &bytes.Buffer{}}
			for i, e := range tc.log {
				if w.take(e) != (i == len(tc.log)-1) {
					t.Fatalf("entry %d", i)
				}
			}
			if w.end != tc.end || w.answer != tc.say {
				t.Fatalf("%+v", w)
			}
		})
	}
}

func TestAskSaysWhatItsWaitingOn(t *testing.T) {
	t.Parallel()
	var warn bytes.Buffer
	w := &awaited{warn: &warn}
	request := item(event.ApprovalRequest{ApprovalID: "apr-1"})
	w.take(request)
	w.take(request)
	w.take(notice(api.NoticeResponseStopped)) // not about the question
	w.take(emptySlot)
	w.take(notice(api.NoticeResponseStopped))
	want := "the session is waiting on approval apr-1: omni approve\nbecause\n"
	if warn.String() != want {
		t.Fatalf("%q", warn.String())
	}
}

func TestAnAnswerGoesOutWithNothingForATerminalToActOn(t *testing.T) {
	t.Parallel()
	got := said([]event.Part{{Type: event.PartText, Text: "one\n  two\x1b[2J\n"}, {Type: event.PartText, Text: "three"}})
	if got != "one\n  two[2J\n\nthree" {
		t.Fatalf("%q", got)
	}
}

func TestAskPrintsTheAnswer(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	_, conf := fakeModel(t, modelSays("hello"), modelSays("line one\nline two"), modelSays("again"))
	writeConf(t, home, conf)
	startServe(t, home)
	r := startOmniIn(t, workDir(t), true, home, strings.NewReader("go\n"), "chat", "--new")
	if code := r.wait(); code != exitOK {
		t.Skipf("no session here, probably no sandbox: %d: %s", code, r.errb)
	}
	s := onlySession(t, home)

	out, stderr, err := omni(t, env, "ask", string(s.ID), "what now?")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if out != "line one\nline two\n" {
		t.Fatalf("%q", out)
	}
	if stderr != "" {
		t.Fatalf("%q", stderr)
	}

	// A local address reaches it too, and a question can start with a dash.
	out, stderr, err = omni(t, env, "ask", "--timeout=20s", s.Address, "--", "-why?")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if out != "again\n" {
		t.Fatalf("%q", out)
	}
}

func TestAskExitsNonZeroOnTimeout(t *testing.T) {
	home, _, pending := waitingOn(t)
	env := []string{config.HomeEnvVar + "=" + home}
	start := time.Now()
	out, stderr, err := omni(t, env, "ask", string(pending.SessionID), "are you there", "--timeout", "300ms")
	if exitCode(t, err) != exitTimeout || out != "" {
		t.Fatalf("%q, %q, %v", out, stderr, err)
	}
	for _, want := range []string{"no answer from", "within 300ms", "omni attach", "omni approve"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("no %q in: %s", want, stderr)
		}
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Fatalf("gave up after %s", elapsed)
	}
}

func TestAskWaitsOutATurnAlreadyRunning(t *testing.T) {
	home, dir, pending := waitingOn(t)
	env := []string{config.HomeEnvVar + "=" + home}
	type result struct {
		out, stderr string
		err         error
	}
	asked := make(chan result, 1)
	go func() {
		out, stderr, err := omni(t, env, "ask", string(pending.SessionID), "and then?", "--timeout", "25s")
		asked <- result{out, stderr, err}
	}()
	before := pendingSeq(t, home, pending)
	waitUntil(t, "the question to land", func() bool { return pendingSeq(t, home, pending) > before })
	if _, stderr, err := omni(t, env, "approve", string(pending.Request.ApprovalID)); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	waitToRun(t, dir)
	r := <-asked
	if r.err != nil || r.out != "done\n" {
		t.Fatalf("%q, %q, %v", r.out, r.stderr, r.err)
	}
}

func pendingSeq(t *testing.T, home string, pending api.PendingApproval) uint64 {
	t.Helper()
	for _, s := range sessionsOn(t, home) {
		if s.ID == pending.SessionID {
			return s.LastSeq
		}
	}
	t.Fatal("no session")
	return 0
}

func TestAskRefusesASessionThatCantRead(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	run := startWrapped(t, home, t.TempDir(), nil, "--record")
	s := onlySession(t, home)
	_, stderr, err := omni(t, env, "ask", string(s.ID), "are you there")
	if exitCode(t, err) != exitUnavailable || !strings.Contains(stderr, "Type it there instead") {
		t.Fatalf("%q, %v", stderr, err)
	}
	run.finish()
}

func TestAskUsage(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	startServe(t, home)
	for _, args := range [][]string{
		{"ask"},
		{"ask", "s"},
		{"ask", "s", "q", "more"},
		{"ask", "s", "  "},
		{"ask", "s", "q", "--wat"},
		{"ask", "s", "q", "--timeout"},
		{"ask", "s", "q", "--timeout", "soon"},
		{"ask", "s", "q", "--timeout=0s"},
		{"ask", "s", "q", "--timeout", "-1s"},
		{"ask", "no-such-session", "q"},
	} {
		if _, _, err := omni(t, env, args...); exitCode(t, err) != exitUsage {
			t.Errorf("%q: %v", args, err)
		}
	}
	out, _, err := omni(t, env, "ask", "--help")
	if err != nil || !strings.Contains(out, "USAGE") {
		t.Errorf("%q, %v", out, err)
	}
}

func TestAskNowFlag(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		args []string
		now  bool
	}{
		{[]string{"s", "q"}, false},
		{[]string{"s", "q", "--now"}, true},
		{[]string{"--now", "s", "q"}, true},
		{[]string{"s", "--", "--now"}, false},
	} {
		a, code := parseAsk(tt.args)
		if a == nil {
			t.Fatalf("%q: exit %d", tt.args, code)
		}
		if a.now != tt.now {
			t.Errorf("%q: now = %v", tt.args, a.now)
		}
	}
	if a, _ := parseAsk([]string{"s", "--", "--now"}); a.question != "--now" {
		t.Errorf("question = %q", a.question)
	}
}
