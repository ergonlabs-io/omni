//go:build unix

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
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
	if !strings.Contains(stdout, "session_cannot_run") || !strings.Contains(stdout, "independent review") {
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
