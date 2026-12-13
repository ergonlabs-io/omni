package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// recordedBodies are requests whose bytes a reformatting would change: odd
// spacing, a trailing newline, non-UTF-8, and a long shared start.
func recordedBodies() [][]byte {
	long := strings.Repeat(`{"role":"user","content":"hello"} , `, 400)
	return [][]byte{
		[]byte(`{"model":"m",  "messages":[` + long + `]}` + "\n"),
		[]byte(`{"model":"m",  "messages":[` + long + `{"x":1}]}`),
		[]byte(`{"model":"m",  "messages":[` + long + `{"x":1},{"y":"\xff` + "\xff\x00" + `"}]}`),
	}
}

func writeIndex(t *testing.T, dir string, lines []string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "exchanges.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func recordedHome(t *testing.T) (home string) {
	t.Helper()
	home = t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestSessionsRequestPrintsDeltaAndFileRecordingsByteForByte(t *testing.T) {
	t.Parallel()
	home := recordedHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	bodies := recordedBodies()

	deltaDir := filepath.Join(home, "sessions", "2026-08-31T09-14-02-claude")
	if err := os.MkdirAll(deltaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store := sessionlog.OpenRequests(deltaDir)
	var lines []string
	for i, b := range bodies {
		ref, err := store.PutRequest("main", b)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprintf(`{"seq":%d,"type":"request","method":"POST","url":"/v1/messages","body_ref":%q}`, i+1, ref))
		lines = append(lines, fmt.Sprintf(`{"seq":%d,"type":"response","status":200,"body_file":"%03d.response.json"}`, i+1, i+1))
	}
	// An exchange that sent nothing.
	lines = append(lines, `{"seq":4,"type":"request","method":"GET","url":"/v1/models"}`)
	writeIndex(t, deltaDir, lines)

	fileDir := filepath.Join(home, "sessions", "2026-07-01T08-00-00-codex")
	if err := os.MkdirAll(fileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lines = nil
	for i, b := range bodies {
		name := fmt.Sprintf("%03d.request.json", i+1)
		if err := os.WriteFile(filepath.Join(fileDir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprintf(`{"seq":%d,"type":"request","method":"POST","url":"/v1/responses","body_file":%q}`, i+1, name))
	}
	writeIndex(t, fileDir, lines)

	for _, session := range []string{"2026-08-31T09-14-02-claude", "2026-08-31", fileDir[strings.LastIndex(fileDir, "/")+1:], fileDir} {
		for i, want := range bodies {
			out, stderr, err := omni(t, env, "session", "request", session, fmt.Sprint(i+1))
			if err != nil || stderr != "" {
				t.Fatalf("%s %d: %v: %s", session, i+1, err, stderr)
			}
			if !bytes.Equal([]byte(out), want) {
				t.Errorf("%s %d: %d bytes, want %d", session, i+1, len(out), len(want))
			}
		}
	}

	out, stderr, err := omni(t, env, "session", "request", "2026-08-31", "4")
	if err != nil || out != "" || stderr != "" {
		t.Errorf("no body: %q %q %v", out, stderr, err)
	}
}

func TestSessionsRequestErrors(t *testing.T) {
	t.Parallel()
	home := recordedHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	dir := filepath.Join(home, "sessions", "2026-08-31T09-14-02-claude")
	other := filepath.Join(home, "sessions", "2026-08-31T10-00-00-claude")
	for _, d := range []string{dir, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeIndex(t, dir, []string{`{"seq":1,"type":"request","body_file":"001.request.json"}`})

	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"sessions", "request"}, exitUsage, "a session and an exchange number"},
		{[]string{"sessions", "request", "x", "0"}, exitUsage, "not an exchange number"},
		{[]string{"sessions", "request", "x", "one"}, exitUsage, "not an exchange number"},
		{[]string{"sessions", "request", "--bogus", "1"}, exitUsage, "unknown flag"},
		{[]string{"sessions", "request", "2026-08-31", "1"}, exitUsage, "starts more than one session"},
		{[]string{"sessions", "request", "2026-08-31T09-14-02-claud", "9"}, exitNoInput, "no exchange 9"},
		{[]string{"sessions", "request", "2026-08-31T09-14-02-claudf", "1"}, exitNoInput, "did you mean: 2026-08-31T09-14-02-claude"},
		{[]string{"sessions", "request", "2026-08-31T10", "1"}, exitNoInput, "has no exchanges.jsonl"},
		{[]string{"sessions", "request", "2026-08-31T09", "1"}, exitNoInput, "cannot read request 1"},
	} {
		out, stderr, err := omni(t, env, tc.args...)
		if code := exitCode(t, err); code != tc.code || out != "" {
			t.Errorf("%v: exit %d, stdout %q: %s", tc.args, code, out, stderr)
		}
		if !strings.HasPrefix(stderr, "omni: ") || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v: %q is missing %q", tc.args, stderr, tc.want)
		}
	}
}

func TestSessionsRequestRefusesANewerRecording(t *testing.T) {
	t.Parallel()
	home := recordedHome(t)
	dir := filepath.Join(home, "sessions", "2026-08-31T09-14-02-claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeIndex(t, dir, []string{`{"seq":1,"type":"request"}`})
	if err := os.WriteFile(filepath.Join(dir, sessionlog.RecordingFile), []byte(`{"format":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "session", "request", dir, "1")
	if code := exitCode(t, err); code != exitNoInput || out != "" || !strings.Contains(stderr, "format 99") {
		t.Errorf("exit %d, stdout %q: %s", code, out, stderr)
	}
}
