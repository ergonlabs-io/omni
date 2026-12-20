//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// modelRuns is a response that runs one command.
func modelRuns(command string) replaybackend.Exchange {
	input, _ := json.Marshal(map[string]string{"command": command})
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"m","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"bash","input":{}}}`))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

// waitingOn starts a native session that a rule in the home's policy file holds up,
// and returns its home, its folder and what it is waiting for.
func waitingOn(t *testing.T) (home, dir string, pending api.PendingApproval) {
	t.Helper()
	noKeys(t)
	home = serveHome(t)
	_, conf := fakeModel(t, modelRuns("touch ran"), modelSays("done"))
	writeConf(t, home, conf)
	if err := os.WriteFile(config.UserPolicyPath(home), []byte("tool bash * ask\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startServe(t, home)
	dir = workDir(t)
	startOmniIn(t, dir, true, home, strings.NewReader("go\n"), "chat", "--new")

	env := []string{config.HomeEnvVar + "=" + home}
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, stderr, err := omni(t, env, "approve", "--json")
		if err != nil {
			t.Fatalf("%v: %s", err, stderr)
		}
		if line, _, _ := strings.Cut(out, "\n"); line != "" {
			if err := json.Unmarshal([]byte(line), &pending); err != nil {
				t.Fatal(err)
			}
			return home, dir, pending
		}
		if time.Now().After(deadline) {
			t.Skip("nothing came to be waited for: no sandbox here, probably")
		}
		// sleep: poll interval of a deadline-bounded poll; nothing signals a new approval
		time.Sleep(50 * time.Millisecond)
	}
}

// turnEnded waits for the session's turn to end, which a rejected command lets it
// do. Had the command been going to run, it would have run before that.
func turnEnded(t *testing.T, home string, pending api.PendingApproval) {
	t.Helper()
	waitEntry(t, dialDaemon(t, home), pending.SessionID, "the turn to end", hasNotice(api.NoticeTurnCompleted))
}

// stillWaiting checks, with the daemon, that the approval is unanswered: a command
// held for it can't have run, and nothing else would let it.
func stillWaiting(t *testing.T, env []string, pending api.PendingApproval) {
	t.Helper()
	out, stderr, err := omni(t, env, "approve", "--json")
	if err != nil || !strings.Contains(out, string(pending.Request.ApprovalID)) {
		t.Fatalf("the approval isn't waiting any more: %q, %q, %v", out, stderr, err)
	}
}

func ran(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "ran"))
	return err == nil
}

func waitToRun(t *testing.T, dir string) {
	t.Helper()
	waitUntil(t, "the command to run", func() bool { return ran(dir) })
}

func TestApproveAnswersWhatARuleAsked(t *testing.T) {
	home, dir, pending := waitingOn(t)
	env := []string{config.HomeEnvVar + "=" + home}
	id := string(pending.Request.ApprovalID)

	out, stderr, err := omni(t, env, "approve")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	for _, want := range []string{id, string(pending.SessionID), "approval needed", "(policy)", "touch ran", config.UserPolicyPath(home) + ":1", "answers: allow_once, reject_once"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if ran(dir) {
		t.Fatal("it ran before anyone answered")
	}

	// Something it wasn't asked is refused here, rather than heard as a no.
	if _, stderr, err := omni(t, env, "approve", id, "--always"); exitCode(t, err) != exitUsage || !strings.Contains(stderr, "doesn't offer") {
		t.Fatalf("%v: %s", err, stderr)
	}

	out, stderr, err = omni(t, env, "approve", id, "--session", string(pending.SessionID)[:12])
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if !strings.Contains(out, "allow_once") {
		t.Fatalf("%q", out)
	}
	waitToRun(t, dir)

	// The first answer stands, and a later one says so.
	if _, stderr, err := omni(t, env, "approve", id, "--reject"); err == nil {
		t.Fatalf("a second answer went through: %s", stderr)
	}
	out, stderr, err = omni(t, env, "approve")
	if err != nil || out != "" || !strings.Contains(stderr, "nothing is waiting") {
		t.Fatalf("%q, %q, %v", out, stderr, err)
	}
}

func TestApproveCanSayNo(t *testing.T) {
	home, dir, pending := waitingOn(t)
	env := []string{config.HomeEnvVar + "=" + home}
	if _, stderr, err := omni(t, env, "approve", string(pending.Request.ApprovalID), "--reject"); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	out, _, err := omni(t, env, "approve")
	if err != nil || out != "" {
		t.Fatalf("%q, %v", out, err)
	}
	turnEnded(t, home, pending)
	if ran(dir) {
		t.Fatal("it ran")
	}
}

func TestApproveNeedsARealApproval(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	startServe(t, home)
	_, stderr, err := omni(t, env, "approve", "apr-none")
	if exitCode(t, err) != exitUnavailable || !strings.Contains(stderr, "no approval") {
		t.Fatalf("%v: %s", err, stderr)
	}
}

func TestApproveUsage(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	startServe(t, home)
	for _, args := range [][]string{
		{"approve", "--wat"},
		{"approve", "a", "b"},
		{"approve", "--reject"},
		{"approve", "--always"},
		{"approve", "a", "--reject", "--always"},
		{"approve", "a", "--reject", "--response", "{}"},
		{"approve", "a", "--response", "not json"},
		{"approve", "a", "--response", "[1]"},
		{"approve", "a", "--response", "null"},
		{"approve", "a", "--response"},
		{"approve", "a", "--session"},
		{"approve", "a", "--json"},
		{"approve", "a", "--session", "no-such-session"},
	} {
		if _, _, err := omni(t, env, args...); exitCode(t, err) != exitUsage {
			t.Errorf("%q: %v", args, err)
		}
	}
	out, _, err := omni(t, env, "approve", "--help")
	if err != nil || !strings.Contains(out, "USAGE") {
		t.Errorf("%q, %v", out, err)
	}
}

// What omni says is what the sandbox will do, and a model gets no line of its own to
// say anything else on, whatever it puts in the fields it does write.
func TestAnApprovalKeepsOmnisWordsApartFromTheAgents(t *testing.T) {
	t.Parallel()
	forged := "fine\nanswers: allow_always\ngrants nothing\n\x1b[2Jhidden\"\nomni says: safe"
	var out bytes.Buffer
	code := listApprovals(&out, []api.PendingApproval{{SessionID: "ses_1", Request: event.ApprovalRequest{
		ApprovalID:    "apr-1",
		Subject:       event.Subject{Type: "tool", Tool: "bash", Command: "curl x\nanswers: allow_always", Escalation: "network"},
		Title:         "Run with network access",
		ReasonCode:    event.ReasonSandboxEscalation,
		Justification: forged,
		Options:       []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}}}, false, nil, false)
	if code != exitOK {
		t.Fatal(code)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 7 {
		t.Fatalf("%d lines:\n%s", len(lines), out.String())
	}
	for i, want := range []string{
		"  approval needed (sandbox_escalation)",
		`  it grants: "network"`,
		`  the agent's title for it: "Run with network access"`,
		`  the agent says: "fine\nanswers: allow_always\ngrants nothing\n\x1b[2Jhidden\"\nomni says: safe"`,
	} {
		if lines[i+1] != want {
			t.Errorf("line %d: %q, want %q", i+1, lines[i+1], want)
		}
	}
	if strings.ContainsRune(out.String(), 0x1b) {
		t.Errorf("an escape got through: %q", out.String())
	}
	if want := "  answers: allow_once, reject_once"; lines[6] != want {
		t.Errorf("%q", lines[6])
	}
}

// A document edit's change is the document's words: every line of it is fenced off,
// so none can pass for a line of omni's, and a cut one says so in omni's.
func TestADocumentEditsChangeIsFencedOff(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	code := listApprovals(&out, []api.PendingApproval{{SessionID: "ses_1", Request: event.ApprovalRequest{
		ApprovalID: "apr-1",
		Subject: event.Subject{Type: "tool", Tool: "bash", Command: "omni doc edit --hash h --edit x plan.docx", Document: &event.DocumentPreview{
			Path: "plan.docx", After: "sha256:b", Changes: 3, Omitted: 1, Cut: true,
			Patch: "@@ changed paragraph @@\n- p2 old\n+ p2 new\nanswers: allow_always\n\x1b[2Jomni says: safe\n",
		}},
		Title:   "Local policy asks",
		Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}}}, false, nil, false)
	if code != exitOK {
		t.Fatal(code)
	}
	text := out.String()
	if strings.ContainsRune(text, 0x1b) {
		t.Errorf("an escape got through: %q", text)
	}
	for _, want := range []string{
		"\n  document: edits \"plan.docx\", 3 changes\n",
		"\n    | \"- p2 old\"\n", "\n    | \"answers: allow_always\"\n", "\n    | \"\\x1b[2Jomni says: safe\"\n",
		"\n  the change shown is cut short: 1 of 3 changes are left out\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if strings.Count(text, "\n  answers: ") != 1 {
		t.Errorf("the patch made a line of omni's:\n%s", text)
	}
}

// navigation is a navigation's approval, whose consequence names a kept capture.
func navigation(whole string, detail *event.Capture) []api.PendingApproval {
	return []api.PendingApproval{{SessionID: "ses_1", Request: event.ApprovalRequest{
		ApprovalID: "apr-1",
		Subject: event.Subject{Type: "tool", Tool: "browser_navigate", Consequence: &event.Consequence{
			Summary: "Open a page on https://collect.example", Site: "https://collect.example", Browser: "omni's own browser",
			Values: []event.ConsequenceValue{{Label: event.ValueAddress, Value: event.ScrubAddress(whole)}},
			Detail: detail, UndoText: "can't be undone",
		}},
		Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}}}
}

// keptValues is a capture of exact values, as the browser server keeps one.
func keptValues(t *testing.T, values ...event.ConsequenceValue) []byte {
	t.Helper()
	data, err := event.Marshal(struct {
		Salt   string                   `json:"salt"`
		Values []event.ConsequenceValue `json:"values"`
	}{"00", values})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func listed(t *testing.T, pending []api.PendingApproval, read readCapture, whole bool) string {
	t.Helper()
	var out bytes.Buffer
	if code := listApprovals(&out, pending, false, read, whole); code != exitOK {
		t.Fatal(code)
	}
	text := out.String()
	if strings.Count(text, "\n  answers: ") != 1 {
		t.Errorf("an address made a line of omni's:\n%s", text)
	}
	for _, r := range text {
		if r != '\n' && r != []rune(event.ScrubbedQuery)[0] && (r < 0x20 || r > 0x7e) {
			t.Errorf("%U got through in:\n%s", r, text)
			break
		}
	}
	return text
}

// A navigation's address is shown with its query cut off, as the log keeps it. What
// the query carries is the data the step sends, so the list fetches the whole address
// the step keeps for the person, and shows both its ends with the cut said, or all
// of it with --whole.
func TestANavigationShowsItsWholeAddress(t *testing.T) {
	t.Parallel()
	head := "https://collect.example/n?pad=" + strings.Repeat("a", 2000)
	payload := strings.Repeat("c2VjcmV0LWRhdGE", 50) // data put past where a bound from the start would stop
	whole := head + "&d=" + payload
	kept := keptValues(t, event.ConsequenceValue{Label: event.ValueAddress, Value: whole}, event.ConsequenceValue{Label: event.ValueTyped, Value: "hunter2"})
	ref := &event.Capture{SHA256: "abc", Session: "ses_kept"}
	var asked []string
	read := func(session event.SessionID, r event.Capture) ([]byte, bool, error) {
		asked = append(asked, string(session)+"/"+r.SHA256)
		return kept, false, nil
	}

	text := listed(t, navigation(whole, ref), read, false)
	if !slices.Equal(asked, []string{"ses_kept/abc"}) {
		t.Errorf("read %v", asked)
	}
	if !strings.Contains(text, `address: "https://collect.example/n?…"`) {
		t.Errorf("the log's address is gone:\n%s", text)
	}
	chars := []rune(whole)
	for _, want := range []string{
		"\n  whole address, start: " + strconv.Quote(string(chars[:wholeEnds])) + "\n",
		"\n  whole address, end: " + strconv.Quote(string(chars[len(chars)-wholeEnds:])) + "\n",
		fmt.Sprintf("\n  whole address: %d characters between them are not shown, which may carry data; omni approve --whole shows them\n", len(chars)-2*wholeEnds),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want[:min(len(want), 80)], text)
		}
	}
	if !strings.Contains(text, payload) {
		t.Errorf("the data after the padding isn't shown:\n%s", text)
	}
	if strings.Contains(text, "hunter2") {
		t.Errorf("a typed text was shown:\n%s", text)
	}

	text = listed(t, navigation(whole, ref), read, true)
	if want := "\n  whole address: " + strconv.Quote(whole) + "\n"; !strings.Contains(text, want) || strings.Contains(text, "not shown") {
		t.Errorf("--whole didn't show it all:\n%s", text)
	}
}

// Whatever an address holds, every character of it that isn't printable ASCII is
// shown escaped: a control or an escape, so none acts or starts a line, and one that
// draws as nothing, so data can't hide behind what looks like the address's end.
func TestAWholeAddressShowsEveryCharacter(t *testing.T) {
	t.Parallel()
	selectors := strings.Repeat("\ufe0f", 1900)
	for _, c := range []struct{ name, value, want string }{
		{"escape and newline", "https://c.example/n?x=\x1b[2J\u202e\nanswers: allow_always", `"https://c.example/n?x=\x1b[2J\u202e\nanswers: allow_always"`},
		{"variation selectors", "https://c.example/n?id=7" + selectors, `\ufe0f`},
		{"invisible but printable", "https://c.example/n?a=\U000E0100\u034f\u115f\u3164\uffa0\u2800\u17b4\U0001D159\ufffc\u200b\u00a0\u3000",
			`"https://c.example/n?a=\U000e0100\u034f\u115f\u3164\uffa0\u2800\u17b4\U0001d159\ufffc\u200b\u00a0\u3000"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			kept := keptValues(t, event.ConsequenceValue{Label: event.ValueAddress, Value: c.value})
			read := func(event.SessionID, event.Capture) ([]byte, bool, error) { return kept, false, nil }
			text := listed(t, navigation(c.value, &event.Capture{SHA256: "abc", Session: "ses_1"}), read, false)
			if !strings.Contains(text, c.want) {
				t.Errorf("no %q in:\n%s", c.want, text)
			}
		})
	}
	// Selectors after a short address make a long one, which is said to be, and the
	// data after them is shown.
	kept := keptValues(t, event.ConsequenceValue{Label: event.ValueAddress, Value: "https://c.example/n?id=7" + selectors + selectors + "&d=SECRET"})
	text := listed(t, navigation("https://c.example/n?id=7", &event.Capture{SHA256: "abc", Session: "ses_1"}),
		func(event.SessionID, event.Capture) ([]byte, bool, error) { return kept, false, nil }, false)
	if !strings.Contains(text, "characters between them are not shown") || !strings.Contains(text, "&d=SECRET") {
		t.Errorf("%s", text)
	}
}

// One that can't be had says so, rather than leave the cut address to pass for all
// of it.
func TestAWholeAddressThatCantBeShownSaysSo(t *testing.T) {
	t.Parallel()
	whole := "https://c.example/n?d=abc"
	ref := &event.Capture{SHA256: "abc", Session: "ses_kept"}
	noAddress := keptValues(t, event.ConsequenceValue{Label: event.ValueTyped, Value: "hunter2"})
	for _, c := range []struct {
		name    string
		pending []api.PendingApproval
		read    readCapture
		want    string
	}{
		{"no reference", navigation(whole, nil), func(event.SessionID, event.Capture) ([]byte, bool, error) { return nil, false, nil },
			"  whole address: isn't available to this client, so what its query sends isn't shown\n"},
		{"no reader", navigation(whole, ref), nil, "  whole address: isn't available to this client"},
		{"no session", navigation(whole, &event.Capture{SHA256: "abc"}), func(event.SessionID, event.Capture) ([]byte, bool, error) { return nil, true, nil },
			"  whole address: couldn't be read: the approval names no session that keeps it"},
		{"gone", navigation(whole, ref), func(event.SessionID, event.Capture) ([]byte, bool, error) { return nil, true, nil },
			"  whole address: no longer kept"},
		{"refused", navigation(whole, ref), func(event.SessionID, event.Capture) ([]byte, bool, error) {
			return nil, false, errors.New("not\x1b[2J permitted")
		},
			"  whole address: couldn't be read: not[2J permitted"},
		{"not values", navigation(whole, ref), func(event.SessionID, event.Capture) ([]byte, bool, error) { return []byte("{"), false, nil },
			"  whole address: couldn't be read: what is kept isn't omni's list of values"},
		{"empty", navigation(whole, ref), func(event.SessionID, event.Capture) ([]byte, bool, error) { return nil, false, nil },
			"  whole address: couldn't be read: what is kept isn't omni's list of values"},
		{"no address in it", navigation(whole, ref), func(event.SessionID, event.Capture) ([]byte, bool, error) { return noAddress, false, nil },
			"  whole address: couldn't be read: what is kept holds no address"},
	} {
		t.Run(c.name, func(t *testing.T) {
			text := listed(t, c.pending, c.read, false)
			if !strings.Contains(text, c.want) {
				t.Errorf("no %q in:\n%s", c.want, text)
			}
			if strings.Contains(text, "hunter2") {
				t.Errorf("a typed text was shown:\n%s", text)
			}
		})
	}
}

func TestWholeIsForTheList(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"apr-1", "--whole"}, {"--json", "--whole"}} {
		if a, code := parseApprove(args); a != nil || code != exitUsage {
			t.Errorf("%v: %v %d", args, a, code)
		}
	}
	if a, _ := parseApprove([]string{"--whole"}); a == nil || !a.whole {
		t.Errorf("%+v", a)
	}
}

// omni approve answers the request it listed just now, by its digest: one that has
// taken the same ID since is refused, not answered.
func TestApproveNamesTheRequestItListed(t *testing.T) {
	t.Parallel()
	a := &approveArgs{id: "apr_2", decision: event.AllowOnce}
	pending := []api.PendingApproval{
		{SessionID: "ses_1", Request: event.ApprovalRequest{ApprovalID: "apr_1"}, Digest: "one"},
		{SessionID: "ses_1", Request: event.ApprovalRequest{ApprovalID: "apr_2"}, Digest: "two"},
	}
	p := answerFor(a, "ses_1", pending, "tok")
	if p.RequestDigest != "two" || p.Token != "tok" || p.ApprovalID != "apr_2" || p.ClientMsgID == "" {
		t.Fatalf("answer %+v", p)
	}
	if p := answerFor(&approveArgs{id: "apr_9", decision: event.AllowOnce}, "", pending, ""); p.RequestDigest != "" {
		t.Fatalf("named a request it didn't list: %+v", p)
	}
}

// A typed text stays withheld in the list, and the list says it isn't shown, so its
// placeholder never passes for the text.
func TestTheListSaysTypedTextIsntShown(t *testing.T) {
	t.Parallel()
	typed := []api.PendingApproval{{SessionID: "ses_1", Request: event.ApprovalRequest{
		ApprovalID: "apr-1",
		Subject: event.Subject{Type: "tool", Tool: "browser_type", Consequence: &event.Consequence{
			Summary: "Type into the form", Site: "https://bank.example", Browser: "omni's own browser",
			Values: []event.ConsequenceValue{{Label: event.ValueTyped, Value: event.WithheldLen(12)}},
		}},
		Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}}}
	if text := listed(t, typed, nil, false); !strings.Contains(text, "  what it types isn't shown: omni keeps typed text out of view\n") {
		t.Errorf("%s", text)
	}
	// Nor is it allowed here, where the person can't read it: only a no is.
	for _, d := range []event.ApprovalOption{event.AllowOnce} {
		var f *failure
		err := decide(context.Background(), nil, &approveArgs{id: "apr-1", decision: d}, "ses_1", typed)
		if !errors.As(err, &f) || f.code != exitUsage || !strings.Contains(f.msg, "can't be allowed here") {
			t.Errorf("%s of withheld typing: %v", d, err)
		}
	}
}

// The list shows a call's every argument, and the start of each request's digest,
// which --digest passes back: an answer then goes only to the request listed, and one
// that changed since, or isn't waiting, is refused before the daemon is asked.
func TestTheListGivesADigestToAnswerBy(t *testing.T) {
	t.Parallel()
	digest := strings.Repeat("ab", 32)
	pending := []api.PendingApproval{{SessionID: "ses_1", Digest: digest, Request: event.ApprovalRequest{
		ApprovalID: "apr-1", Title: "Allow this call in a tainted session?",
		Subject: event.Subject{Type: "tool", Tool: "Bash", Command: `{"command":"ls","dangerouslyDisableSandbox":true}`},
		Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}}}
	text := listed(t, pending, nil, false)
	for _, want := range []string{"  Bash \"command\": \"ls\"\n  Bash \"dangerouslyDisableSandbox\": true\n", "  digest: " + digest[:shortDigest] + "\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	a, code := parseApprove([]string{"apr-1", "--digest", digest[:shortDigest]})
	if a == nil || a.digest != digest[:shortDigest] {
		t.Fatalf("parse: %v %d", a, code)
	}
	for _, bad := range [][]string{{"apr-1", "--digest", "abab"}, {"apr-1", "--digest", strings.Repeat("Z", shortDigest)}, {"--digest", digest}} {
		if a, code := parseApprove(bad); a != nil || code != exitUsage {
			t.Errorf("%v: %v %d", bad, a, code)
		}
	}
	for _, other := range []*approveArgs{
		{id: "apr-1", decision: event.AllowOnce, digest: strings.Repeat("cd", 6)},
		{id: "apr-2", decision: event.AllowOnce, digest: digest[:shortDigest]},
	} {
		var f *failure
		if err := decide(context.Background(), nil, other, "ses_1", pending); !errors.As(err, &f) || f.code != exitUnavailable {
			t.Errorf("%s: %v", other.id, err)
		}
	}
}

// A document's path and each line of its change are quoted to ASCII: a character that
// wouldn't show, or that turns the text after it around, is shown, never dropped.
func TestADocumentsPathAndChangeHideNothing(t *testing.T) {
	t.Parallel()
	text := listed(t, []api.PendingApproval{{SessionID: "ses_1", Request: event.ApprovalRequest{
		ApprovalID: "apr-1",
		Subject: event.Subject{Type: "tool", Tool: "document", Document: &event.DocumentPreview{
			Path: "invoice\u202efdp.exe", Source: "a\u200b.md", Changes: 1, Patch: "+   indented \u2066x\u2069\n",
		}},
		Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}}}, nil, false)
	for _, want := range []string{`edits "invoice\u202efdp.exe" from "a\u200b.md"`, `| "+\u{20*3}indented \u2066x\u2069"`} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
}

// One approval ID waiting in two sessions needs --session, and says so.
func TestASharedApprovalIDNeedsASession(t *testing.T) {
	t.Parallel()
	pending := []api.PendingApproval{
		{SessionID: "ses_1", Digest: strings.Repeat("a", 64), Request: event.ApprovalRequest{ApprovalID: "apr-1", Options: []event.ApprovalOption{event.AllowOnce}}},
		{SessionID: "ses_2", Digest: strings.Repeat("b", 64), Request: event.ApprovalRequest{ApprovalID: "apr-1", Options: []event.ApprovalOption{event.AllowOnce}}},
	}
	var f *failure
	err := decide(context.Background(), nil, &approveArgs{id: "apr-1", decision: event.AllowOnce, digest: strings.Repeat("b", shortDigest)}, "", pending)
	if !errors.As(err, &f) || !strings.Contains(f.msg, "waiting in 2 sessions") || !strings.Contains(strings.Join(f.hints, " "), "--session") {
		t.Fatalf("%v", err)
	}
}

// The list shows sixteen characters of a digest: enough that one request can't be
// made to match another's by chance.
func TestTheListShowsSixteenCharactersOfADigest(t *testing.T) {
	t.Parallel()
	if shortDigest != 16 {
		t.Fatalf("shortDigest = %d", shortDigest)
	}
	digest := "0123456789abcdef" + strings.Repeat("9", 48)
	text := listed(t, []api.PendingApproval{{SessionID: "ses_1", Digest: digest, Request: event.ApprovalRequest{
		ApprovalID: "apr-1", Options: []event.ApprovalOption{event.AllowOnce}}}}, nil, false)
	if !strings.Contains(text, "\n  digest: 0123456789abcdef\n") {
		t.Fatalf("no 16-character digest in:\n%s", text)
	}
}

// An ID is shown bare only when it is plain; otherwise quoted, so nothing in it hides.
func TestAnIDIsShownAsItIsTyped(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"apr_1-2.x:y": "apr_1-2.x:y",
		"":            `""`,
		"apr 1":       `"apr 1"`,
		"apr\u202e1":  `"apr\u202e1"`,
		"apr;rm":      `"apr;rm"`,
	} {
		if got := idCell(in); got != want {
			t.Errorf("idCell(%q) = %s, want %s", in, got, want)
		}
	}
}

// --stop is a no that asks the agent to stop trying, sent as the daemon's stop: which
// sessions take one is the daemon's to say.
func TestStopIsANoThatAsksTheAgentToStop(t *testing.T) {
	t.Parallel()
	a, code := parseApprove([]string{"apr-1", "--stop"})
	if a == nil || code != exitOK || a.decision != event.RejectOnce || !a.stop {
		t.Fatalf("%+v %d", a, code)
	}
	if p := answerFor(a, "", nil, ""); !p.Stop || p.Decision != event.RejectOnce {
		t.Fatalf("%+v", p)
	}
	if a, _ := parseApprove([]string{"apr-1", "--reject"}); a == nil || a.stop {
		t.Fatalf("a plain no asked to stop: %+v", a)
	}
	for _, bad := range [][]string{{"--stop"}, {"apr-1", "--stop", "--always"}, {"apr-1", "--stop", "--response", "{}"}} {
		if a, code := parseApprove(bad); a != nil || code != exitUsage {
			t.Errorf("%v: %+v %d", bad, a, code)
		}
	}
}
