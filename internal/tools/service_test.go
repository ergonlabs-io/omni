//go:build unix

package tools

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// refusing is a sandbox that won't run anything.
type refusing struct{ Unconfined }

func (refusing) Confine(Command) (Command, error) { return Command{}, errors.New("no") }

func TestServiceTalksOverStdio(t *testing.T) {
	s, err := StartService(Env{Sandbox: Unconfined{}}, Command{Argv: []string{"cat"}, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop(time.Second)
	if _, err := s.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(s).ReadString('\n')
	if err != nil || line != "hello\n" {
		t.Fatalf("%q, %v", line, err)
	}
}

func TestServiceNeedsASandbox(t *testing.T) {
	if _, err := StartService(Env{}, Command{Argv: []string{"cat"}}); !errors.Is(err, errNoSandbox) {
		t.Fatalf("err = %v", err)
	}
	if _, err := StartService(Env{Sandbox: refusing{}}, Command{Argv: []string{"cat"}}); err == nil {
		t.Fatal("ran what the sandbox refused")
	}
}

func TestServiceKeepsItsLastWords(t *testing.T) {
	script := "head -c 10000 /dev/zero | tr '\\0' x >&2; echo; echo the end >&2"
	s, err := StartService(Env{Sandbox: Unconfined{}}, Command{Argv: []string{"/bin/sh", "-c", script}, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(s); err != nil {
		t.Fatal(err)
	}
	s.Stop(time.Second)
	got := s.Stderr()
	if len(got) > maxServiceStderr || !strings.HasSuffix(got, "the end\n") {
		t.Fatalf("%d bytes: %q", len(got), got[max(0, len(got)-40):])
	}
}

func TestStopEndsAServiceThatIgnoresItsStdin(t *testing.T) {
	s, err := StartService(Env{Sandbox: Unconfined{}}, Command{Argv: []string{"/bin/sh", "-c", "trap '' TERM; sleep 60"}, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	s.Stop(100 * time.Millisecond)
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("took %v", took)
	}
	if _, err := s.Read(make([]byte, 1)); err == nil {
		t.Fatal("still readable after Stop")
	}
}

func TestClip(t *testing.T) {
	if got, total, file, _ := Clip("short", t.TempDir(), nil); got != "short" || total != 5 || file != "" {
		t.Fatalf("%q, %d, %q", got, total, file)
	}
	long := strings.Repeat("0123456789", 5000)
	got, total, file, _ := Clip(long, t.TempDir(), nil)
	if len(got) > maxBashOutput+200 || total != int64(len(long)) {
		t.Fatalf("%d bytes of %d", len(got), total)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != long {
		t.Fatalf("the full copy: %d bytes, %v", len(data), err)
	}
}

func TestReportSaysWhenAnOutcomeIsUnknown(t *testing.T) {
	env, sink := newEnv(t)
	_, err := Report(Call{ID: "c1", Name: "x"}, env, CallInfo{}, func() (Result, error) {
		return Result{Output: json.RawMessage(`{}`), IsError: true, Unknown: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := sink.lastCall(t); got.Status != event.ToolUnknown {
		t.Fatalf("status: %s", got.Status)
	}
}

// What the sandbox couldn't take back after a service, a sandboxed MCP server say,
// reaches the person once it has ended, as it does after a command.
func TestWhatTheSandboxCouldntTakeBackAfterAServiceReachesThePerson(t *testing.T) {
	env, sink := newEnv(t)
	env.Sandbox = alertSandbox{}
	s, err := StartService(env, Command{Argv: []string{"cat"}, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	s.Stop(time.Second)
	eventually(t, "the service's notice", func() bool {
		for _, item := range sink.snapshot() {
			if n, ok := item.Body.(event.Notice); ok && n.Code == NoticeSandboxLeftover && n.Level == "warn" {
				if n.Text != "remove .git/commondir yourself" {
					t.Fatalf("notice %q", n.Text)
				}
				return true
			}
		}
		return false
	})
}
