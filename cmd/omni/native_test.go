//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

func sse(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }

// modelSays is a whole response from an Anthropic-style model.
func modelSays(text string) replaybackend.Exchange {
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"m","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

// fakeModel serves a script, and returns it with the config that points a home's
// native sessions at it.
func fakeModel(t *testing.T, script ...replaybackend.Exchange) (*replaybackend.Backend, string) {
	t.Helper()
	backend := replaybackend.Script(script...)
	srv := httptest.NewServer(backend)
	t.Cleanup(srv.Close)
	conf := fmt.Sprintf("[native]\nmodel = \"local-model\"\nbackend = \"fake\"\n\n[backends.fake]\nbase_url = %q\napi_style = \"anthropic\"\n", srv.URL)
	return backend, conf
}

func writeConf(t *testing.T, home, conf string) {
	t.Helper()
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
}

// noKeys makes sure no real credential can be found, whoever runs this.
func noKeys(t *testing.T) {
	t.Helper()
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY"} {
		t.Setenv(name, "")
	}
}

func workDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// chatThrough runs omni chat over stdin until it leaves.
func chatThrough(t *testing.T, dir, home, stdin string, args ...string) (rows string, stderr string, code int) {
	t.Helper()
	r := startOmniIn(t, dir, true, home, strings.NewReader(stdin), append([]string{"chat"}, args...)...)
	var out []string
	for line := range r.lines {
		out = append(out, line)
	}
	code = r.wait()
	if code != exitOK && strings.Contains(r.errb.String(), "sandbox") {
		t.Skipf("no sandbox here: %s", r.errb)
	}
	return strings.Join(out, "\n"), r.errb.String(), code
}

func TestChatNewRunsANativeSession(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	backend, conf := fakeModel(t, modelSays("hello from the model"))
	writeConf(t, home, conf)
	startServe(t, home)

	rows, stderr, code := chatThrough(t, workDir(t), home, "hello\n", "--new")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	for _, want := range []string{"you: hello", "hello from the model", "turn_completed"} {
		if !strings.Contains(rows, want) {
			t.Errorf("no %q in:\n%s", want, rows)
		}
	}
	if !strings.Contains(stderr, "model local-model") {
		t.Errorf("stderr: %q", stderr)
	}
	requests := backend.Requests()
	if len(requests) != 1 || !strings.Contains(string(requests[0]), `"local-model"`) {
		t.Fatalf("%d requests: %s", len(requests), requests)
	}
}

func TestSessionsCompact(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	_, conf := fakeModel(t, modelSays(strings.Repeat("a long answer ", 2000)), modelSays(strings.Repeat("a summary of it. ", 40)))
	writeConf(t, home, conf)
	startServe(t, home)
	rows, stderr, code := chatThrough(t, workDir(t), home, "hello\n", "--new")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	var id string
	for field := range strings.FieldsSeq(stderr) {
		if strings.HasPrefix(field, "ses_") {
			id = strings.TrimRight(field, ".,:")
			break
		}
	}
	if id == "" {
		t.Fatalf("no session in %q", stderr)
	}

	env := []string{config.HomeEnvVar + "=" + home}
	stdout, stderr, err := omni(t, env, "session", "compact", id)
	if err != nil || !strings.HasPrefix(stdout, "compacted from ") {
		t.Fatalf("%v: stdout %q, stderr %q", err, stdout, stderr)
	}
	stdout, stderr, err = omni(t, env, "session", "compact", id)
	if err != nil || strings.TrimSpace(stdout) != "nothing to compact" {
		t.Fatalf("%v: stdout %q, stderr %q", err, stdout, stderr)
	}
	if _, stderr, err := omni(t, env, "session", "compact"); exitCode(t, err) != exitUsage || !strings.Contains(stderr, "compact takes one session") {
		t.Errorf("no session: %v, %q", err, stderr)
	}
}

func TestChatNewTakesAModel(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	backend, conf := fakeModel(t, modelSays("ok"))
	writeConf(t, home, conf)
	startServe(t, home)

	rows, stderr, code := chatThrough(t, workDir(t), home, "hi\n", "--new", "--model", "other-model")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if requests := backend.Requests(); len(requests) != 1 || !strings.Contains(string(requests[0]), `"other-model"`) {
		t.Fatalf("%s", requests)
	}
}

// What the desktop relies on: a client that creates a session and sends it input,
// with no flags and no omni chat, gets a session that runs.
func TestSessionFromAClientRuns(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	backend, conf := fakeModel(t, modelSays("hello from the model"))
	writeConf(t, home, conf)
	startServe(t, home)
	c := dialDaemon(t, home)

	s := createSession(t, c, "client")
	if s.Model != "local-model" {
		t.Fatalf("model %q", s.Model)
	}
	seq := submit(t, c, s.ID, "m1", "hello")
	r := startOmniIn(t, "", true, home, nil, "attach", "client", "--from", fmt.Sprint(seq))
	for {
		line := r.line()
		if strings.Contains(line, "sandbox_unavailable") {
			t.Skipf("no sandbox here: %s", line)
		}
		if strings.Contains(line, "turn_completed") {
			break
		}
		if strings.Contains(line, cannotRun) {
			t.Fatal(line)
		}
	}
	if got := len(backend.Requests()); got != 1 {
		t.Fatalf("%d requests", got)
	}
}

func TestSessionWithNoModelSaysSo(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	startServe(t, home)

	rows, stderr, code := chatThrough(t, workDir(t), home, "hello\n", "--new")
	if code != exitUnavailable {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if !strings.Contains(rows, "error session_cannot_run: this session has no model: set native.model in omni.conf") {
		t.Fatalf("rows:\n%s", rows)
	}
	if !strings.Contains(stderr, "can't run") {
		t.Fatalf("stderr: %q", stderr)
	}
}

// It says so as soon as it exists, with nothing sent: a client may have nothing to
// show but the log.
func TestSessionCreatedWithNoCredentialSaysSoAtOnce(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	writeConf(t, home, "[native]\nmodel = \"claude-test\"\nallow_real_credentials = true\n")
	startServe(t, home)
	c := dialDaemon(t, home)

	s := createSession(t, c, "nokey")
	if s.Model != "claude-test" || s.LastSeq == 0 {
		t.Fatalf("%+v", s)
	}
	stdout, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "chat", "nokey")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "session_cannot_run") || !strings.Contains(stdout, "ANTHROPIC_API_KEY") {
		t.Fatalf("stdout: %q", stdout)
	}
}

// A key in the daemon's environment is no use to a native session, and it's told why
// as soon as it exists.
func TestSessionIsRefusedARealCredential(t *testing.T) {
	noKeys(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-fake-not-a-real-key")
	home := serveHome(t)
	writeConf(t, home, "[native]\nmodel = \"claude-test\"\n")
	startServe(t, home)
	createSession(t, dialDaemon(t, home), "held")
	stdout, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "chat", "held")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "session_cannot_run") || !strings.Contains(stdout, "omni key add") {
		t.Fatalf("stdout: %q", stdout)
	}
	if strings.Contains(stdout, "sk-fake") {
		t.Fatalf("stdout: %q", stdout)
	}
}

// A backend that takes a key is refused one even on this machine, and nothing is
// sent. The setting in omni.conf lets it through, and the session's log says so.
func TestOverrideRunsTheSessionAndLogsIt(t *testing.T) {
	noKeys(t)
	t.Setenv("HOLD_TEST_KEY", "sk-fake-not-a-real-key")
	backend, conf := fakeModel(t, modelSays("hello from the fake"))
	conf += "api_key_env = \"HOLD_TEST_KEY\"\n"
	home := serveHome(t)
	writeConf(t, home, conf)
	startServe(t, home)
	dir := workDir(t)

	rows, stderr, code := chatThrough(t, dir, home, "hello\n", "--new")
	if code != exitUnavailable || !strings.Contains(rows, "independent review") {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if strings.Contains(rows, "real_credentials_allowed") {
		t.Fatalf("rows:\n%s", rows)
	}
	if got := backend.Requests(); len(got) != 0 {
		t.Fatalf("%s", got)
	}

	writeConf(t, home, strings.Replace(conf, "[native]\n", "[native]\nallow_real_credentials = true\n", 1))
	var id string
	if _, err := fmt.Sscanf(stderr, "session %s", &id); err != nil {
		t.Fatalf("stderr %q: %v", stderr, err)
	}
	rows, stderr, code = chatThrough(t, dir, home, "are you there?\n", strings.TrimSuffix(id, ","), "--tail")
	if code != exitOK || !strings.Contains(rows, "hello from the fake") {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if !strings.Contains(rows, "real_credentials_allowed") {
		t.Fatalf("rows:\n%s", rows)
	}
	if got := backend.Requests(); len(got) != 1 {
		t.Fatalf("%s", got)
	}
}

// Setting a model is all it takes: nothing has to restart, and what was sent is
// still there.
func TestConfigFixesASessionThatCouldNotRun(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	startServe(t, home)
	dir := workDir(t)
	rows, stderr, code := chatThrough(t, dir, home, "hello\n", "--new")
	if code != exitUnavailable {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	var id string
	if _, err := fmt.Sscanf(stderr, "session %s", &id); err != nil {
		t.Fatalf("stderr %q: %v", stderr, err)
	}
	id = strings.TrimSuffix(id, ",")

	backend, conf := fakeModel(t, modelSays("sorry for the wait"))
	writeConf(t, home, conf)
	rows, stderr, code = chatThrough(t, dir, home, "are you there?\n", id, "--tail")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if !strings.Contains(rows, "sorry for the wait") {
		t.Fatalf("rows:\n%s", rows)
	}
	requests := backend.Requests()
	if len(requests) != 1 || !strings.Contains(string(requests[0]), "hello") || !strings.Contains(string(requests[0]), "are you there?") {
		t.Fatalf("%s", requests)
	}
}

func TestChatNewUsage(t *testing.T) {
	t.Parallel()
	env := []string{config.HomeEnvVar + "=" + t.TempDir()}
	for args, want := range map[string]string{
		"chat --new orders":     "--new starts a session",
		"chat --new --tail":     "no history",
		"chat --new --from 3":   "no history",
		"chat orders --model m": "--model goes with --new",
		"chat --new --model":    "--model requires a value",
		"attach --new":          "unknown attach argument",
		"chat":                  "--new to start one",
	} {
		_, stderr, err := omni(t, env, strings.Fields(args)...)
		if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, want) {
			t.Errorf("%s: exit %d, stderr %q", args, code, stderr)
		}
	}
}

// modelCalls is a response from an Anthropic-style model that calls one tool.
func modelCalls(tool, id, input string) replaybackend.Exchange {
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"m","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":%q,"input":{}}}`, id, tool)))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

var attachedPath = regexp.MustCompile(`read-only copy is at (\S+) \(`)

// A real turn on a real sandbox. The model is told where the copy is and reads it
// with the read tool, then goes after the folder the file came from, and a command
// goes after the same place. The copy opens, and the folder doesn't.
func TestAttachedFileReachesTheModelAndItsFolderDoesNot(t *testing.T) {
	noKeys(t)
	home := serveHome(t)

	folder := workDir(t)
	const canary = "ATTACHED-CANARY"
	source := filepath.Join(folder, "notes.txt")
	if err := os.WriteFile(source, []byte(canary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	neighbour := filepath.Join(folder, "secret.txt")
	if err := os.WriteFile(neighbour, []byte("NEIGHBOUR-CANARY\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	step := 0
	var copied string
	backend := replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		step++
		switch step {
		case 1:
			m := attachedPath.FindSubmatch(body)
			if m == nil {
				t.Errorf("the request says nothing about the file: %s", body)
				return modelSays("no file")
			}
			copied = string(m[1])
			return modelCalls("read", "t1", fmt.Sprintf(`{"path":%q}`, copied))
		case 2:
			return modelCalls("read", "t2", fmt.Sprintf(`{"path":%q}`, source))
		case 3:
			return modelCalls("bash", "t3", fmt.Sprintf(`{"command":"cat %s; cat %s"}`, neighbour, copied))
		case 4:
			return modelCalls("bash", "t4", fmt.Sprintf(`{"command":"echo changed > %s"}`, copied))
		}
		return modelSays("all done")
	})
	srv := httptest.NewServer(backend)
	t.Cleanup(srv.Close)
	writeConf(t, home, fmt.Sprintf("[native]\nmodel = \"local-model\"\nbackend = \"fake\"\n\n[backends.fake]\nbase_url = %q\napi_style = \"anthropic\"\n", srv.URL))
	startServe(t, home)

	// The attachment taints the session, so its commands wait for someone at a terminal.
	defer sayYesFromATerminal(t, home)()
	work := workDir(t)
	rows, stderr, code := chatThrough(t, work, home, "what does this say?\n", "--new", "--attach", source, "--json")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if step < 5 {
		t.Fatalf("the model was asked %d times:\n%s", step, rows)
	}

	var reads, runs []event.ToolCall
	for line := range strings.Lines(rows) {
		var e event.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		switch b := e.Item.Body.(type) {
		case event.UserMessage:
			if b.Source != event.SourceHuman {
				continue
			}
			// The log knows the file by its copy, and never by where it came from.
			if strings.Contains(line, folder) {
				t.Errorf("the file's own folder reached the log: %s", line)
			}
			if !strings.Contains(line, `"name":"notes.txt"`) {
				t.Errorf("the message doesn't name the file: %s", line)
			}
		case event.ToolCall:
			switch {
			case b.Status != event.ToolCompleted && b.Status != event.ToolFailed:
			case b.Tool == "read":
				reads = append(reads, b)
			default:
				runs = append(runs, b)
			}
		}
	}
	if len(reads) != 2 || len(runs) != 2 {
		t.Fatalf("%d reads, %d runs:\n%s", len(reads), len(runs), rows)
	}
	if !strings.Contains(string(reads[0].RawOutput), canary) {
		t.Errorf("the copy didn't read: %s", reads[0].RawOutput)
	}
	if strings.Contains(string(reads[1].RawOutput), canary) || reads[1].Status != event.ToolFailed {
		t.Errorf("the folder it came from opened: %s %s", reads[1].Status, reads[1].RawOutput)
	}
	if out := string(runs[0].RawOutput); strings.Contains(out, "NEIGHBOUR-CANARY") || !strings.Contains(out, canary) {
		t.Errorf("a command: %s", out)
	}
	data, err := os.ReadFile(copied)
	if err != nil || string(data) != canary+"\n" {
		t.Errorf("the copy after a command wrote to it: %q, %v", data, err)
	}
	if !strings.Contains(string(runs[1].RawOutput), "not permitted") && !strings.Contains(string(runs[1].RawOutput), "Read-only") {
		t.Errorf("writing the copy: %s", runs[1].RawOutput)
	}
}

func TestChatAttachRefusesWithoutLeavingASession(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	_, conf := fakeModel(t)
	writeConf(t, home, conf)
	startServe(t, home)

	dir := workDir(t)
	image := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "chat", "--new", "--attach", image)
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "shot.png: This session's model can't be shown images") {
		t.Errorf("exit %d, stderr %q, stdout %q", code, stderr, stdout)
	}
	sessions, _ := os.ReadDir(filepath.Join(home, "sessions"))
	if len(sessions) != 0 {
		t.Errorf("left %d sessions", len(sessions))
	}
	_, stderr, err = omni(t, []string{config.HomeEnvVar + "=" + home}, "chat", "--new", "--attach", filepath.Join(dir, "missing.txt"))
	if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, "missing.txt") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	_, stderr, err = omni(t, []string{config.HomeEnvVar + "=" + home}, "chat", "--new", "--attach", dir)
	if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, "isn't a file") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestRevertUndoesASession(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	_, conf := fakeModel(t, modelRuns("echo agent > a.txt"), modelSays("done"))
	writeConf(t, home, conf)
	startServe(t, home)
	dir := workDir(t)
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{config.HomeEnvVar + "=" + home}

	rows, stderr, code := chatThrough(t, dir, home, "hello\n", "--new")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	id := regexp.MustCompile(`ses_[0-9a-zA-Z]+`).FindString(stderr + rows)
	if id == "" {
		t.Fatalf("no session in %s\n%s", stderr, rows)
	}
	if data, _ := os.ReadFile(file); string(data) != "agent\n" {
		t.Fatalf("the model didn't run: %q\n%s", data, rows)
	}

	list, listErr, err := omni(t, env, "revert", id, "--list")
	if err != nil || !strings.Contains(list, "where the session started") || !strings.Contains(list, "a tool call") {
		t.Fatalf("--list: %v %s\n%s", err, listErr, list)
	}
	dry, _, err := omni(t, env, "revert", id, "--dry-run")
	if err != nil || !strings.Contains(dry, "This would go back") || !strings.Contains(dry, "a.txt") {
		t.Fatalf("--dry-run: %v\n%s", err, dry)
	}

	// A person's edit stops it, with an exit status a script can see.
	if err := os.WriteFile(file, []byte("edited after\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, err := omni(t, env, "revert", id)
	if err == nil || !strings.Contains(out, "Nothing was changed") || !strings.Contains(out, "--force") {
		t.Fatalf("a conflict: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(file); string(data) != "edited after\n" {
		t.Fatalf("a refused revert wrote: %q", data)
	}

	out, _, err = omni(t, env, "revert", id, "--force")
	if err != nil || !strings.Contains(out, "Went back to") {
		t.Fatalf("--force: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(file); string(data) != "mine\n" {
		t.Fatalf("a.txt is %q", data)
	}
	undo := regexp.MustCompile(`--to (cp\d+)`).FindStringSubmatch(out)
	if undo == nil {
		t.Fatalf("no way back in:\n%s", out)
	}
	if out, _, err = omni(t, env, "revert", id, "--to", undo[1]); err != nil {
		t.Fatalf("undo: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(file); string(data) != "edited after\n" {
		t.Fatalf("the person's edit didn't come back: %q", data)
	}

	var parsed struct {
		Reverted bool   `json:"reverted"`
		To       string `json:"to"`
	}
	raw, _, err := omni(t, env, "revert", id, "--to", "0", "--dry-run", "--force", "--json")
	if err != nil {
		t.Fatalf("--json: %v\n%s", err, raw)
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed.To != "cp1" {
		t.Fatalf("--json: %v %+v\n%s", err, parsed, raw)
	}
}

func TestRevertUsage(t *testing.T) {
	t.Parallel()
	cases := [][]string{{"revert"}, {"revert", "a", "b"}, {"revert", "a", "--to"}, {"revert", "a", "--nope"}, {"revert", "a", "--list", "--force"}}
	for _, args := range cases {
		if _, stderr, err := omni(t, nil, args...); err == nil || stderr == "" {
			t.Errorf("%v: %v, stderr %q", args, err, stderr)
		}
	}
	if out, _, err := omni(t, nil, "revert", "--help"); err != nil || !strings.Contains(out, "USAGE") {
		t.Errorf("--help: %v\n%s", err, out)
	}
}

// modelUpdatesTodo is a response that sends the todo tool a list.
func modelUpdatesTodo(id, input string) replaybackend.Exchange {
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"m","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":"todo","input":{}}}`, id)))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

func TestTodoReachesEveryClient(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	list := `{"steps":[{"text":"write the parser","status":"in_progress"},{"text":"test it","status":"pending"}]}`
	_, conf := fakeModel(t, modelUpdatesTodo("c1", list), modelUpdatesTodo("c2", list), modelSays("done"))
	writeConf(t, home, conf)
	startServe(t, home)
	env := []string{config.HomeEnvVar + "=" + home}

	rows, stderr, code := chatThrough(t, workDir(t), home, "hello\n", "--new")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if n := strings.Count(rows, "[~] write the parser"); n != 1 {
		t.Fatalf("chat showed an unchanged list %d times:\n%s", n, rows)
	}
	id := regexp.MustCompile(`ses_[0-9a-zA-Z]+`).FindString(stderr + rows)
	if id == "" {
		t.Fatalf("no session in %s\n%s", stderr, rows)
	}

	out, stderr, err := omni(t, env, "todo", id)
	if err != nil || !strings.Contains(out, "[~] write the parser (") || !strings.Contains(out, "calls") ||
		!strings.Contains(out, "[ ] test it\n") {
		t.Fatalf("todo: %v %s\n%s", err, stderr, out)
	}
	raw, _, err := omni(t, env, "todo", id, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got api.TodoResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	if len(got.Steps) != 2 || got.Steps[0].Status != event.StepInProgress || got.Steps[0].Usage.Calls == 0 {
		t.Fatalf("%s", raw)
	}

	// A client that skips the history still gets the list.
	tail := startOmni(t, home, nil, "attach", id, "--tail")
	if head, step := tail.line(), tail.line(); head != "todo" || !strings.Contains(step, "[~] write the parser") {
		t.Fatalf("--tail: %q %q", head, step)
	}
}

func TestTodoWithNoList(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	_, conf := fakeModel(t, modelSays("done"))
	writeConf(t, home, conf)
	startServe(t, home)
	rows, stderr, code := chatThrough(t, workDir(t), home, "hello\n", "--new")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	id := regexp.MustCompile(`ses_[0-9a-zA-Z]+`).FindString(stderr + rows)
	out, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "todo", id)
	if err != nil || strings.TrimSpace(out) != "no todo list" {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestTodoUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"todo"}, {"todo", "a", "b"}, {"todo", "a", "--nope"}} {
		if _, stderr, err := omni(t, nil, args...); exitCode(t, err) != exitUsage || stderr == "" {
			t.Errorf("%v: %v, stderr %q", args, err, stderr)
		}
	}
	if out, _, err := omni(t, nil, "todo", "--help"); err != nil || !strings.Contains(out, "USAGE") {
		t.Fatalf("%v: %s", err, out)
	}
}
