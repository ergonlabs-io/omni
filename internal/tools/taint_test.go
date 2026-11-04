//go:build unix

package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// networked is a sandbox that says its commands reach the network, as a session's does
// with a network grant or an escalation.
type networked struct{ Unconfined }

func (networked) Confine(cmd Command) (Command, error) {
	cmd.Network = true
	return cmd, nil
}

// escalating gives the network only to a command that escalates, as a session with no
// grant does.
type escalating struct{ Unconfined }

func (escalating) Confine(cmd Command) (Command, error) {
	cmd.Network = cmd.Escalation != EscalateNone
	return cmd, nil
}

// unmarkable is a log that takes everything but a taint mark.
type unmarkable struct{ recordingSink }

func (s *unmarkable) Emit(item event.Item) error {
	if _, ok := item.Body.(event.Taint); ok {
		return errors.New("disk full")
	}
	return s.recordingSink.Emit(item)
}

// taints lists the taint marks a sink has, by source, in order.
func taints(items []event.Item) []string {
	var out []string
	for _, item := range items {
		if t, ok := item.Body.(event.Taint); ok {
			out = append(out, t.Source)
		}
	}
	return out
}

// markedBeforeOutput says the session was marked before any output of the call.
func markedBeforeOutput(t *testing.T, items []event.Item, source string) {
	t.Helper()
	marked := false
	for _, item := range items {
		switch b := item.Body.(type) {
		case event.Taint:
			if b.Source == source {
				marked = true
			}
		case event.ToolCall:
			if b.RawOutput != nil && !marked {
				t.Fatalf("output before the mark: %+v", items)
			}
		}
	}
	if !marked {
		t.Fatalf("no %s mark: %v", source, taints(items))
	}
}

func TestACommandWithNetworkTaintsBeforeItsOutput(t *testing.T) {
	env, sink := newEnv(t)
	env.Sandbox = networked{}
	out, _ := runBash(t, newBash(t), env, bashInput{Command: "echo fetched"})
	if !strings.Contains(out.Output, "fetched") {
		t.Fatalf("%+v", out)
	}
	markedBeforeOutput(t, sink.snapshot(), "bash:network")
	got := sink.snapshot()
	for _, item := range got {
		if tt, ok := item.Body.(event.Taint); ok && (tt.By != event.TaintPeer || item.ID != "taint:bash:network") {
			t.Fatalf("%+v", item)
		}
	}
}

func TestACommandWithNoNetworkDoesntTaint(t *testing.T) {
	env, sink := newEnv(t)
	env.Sandbox = escalating{}
	runBash(t, newBash(t), env, bashInput{Command: "echo local"})
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatal(got)
	}
}

// An approved escalation is network the session didn't start with, and taints the same.
func TestAnEscalationToNetworkTaints(t *testing.T) {
	env, sink := newEnv(t)
	env.Sandbox = escalating{}
	env.Gate = decide(event.AllowOnce)
	_, res := runBash(t, newBash(t), env, bashInput{Command: "echo fetched", Escalate: EscalateNetwork, Justification: "fetch"})
	if res.IsError {
		t.Fatal(string(res.Output))
	}
	markedBeforeOutput(t, sink.snapshot(), "bash:network")
}

// Partial output carries words as well as whole output does.
func TestAFailedOrTimedOutNetworkedCommandStillTaints(t *testing.T) {
	for name, in := range map[string]bashInput{
		"failed":     {Command: "echo partial; exit 3"},
		"timed out":  {Command: "echo partial; sleep 30", TimeoutMs: 50},
		"background": {Command: "echo later", Background: true},
	} {
		t.Run(name, func(t *testing.T) {
			env, sink := newEnv(t)
			env.Sandbox = networked{}
			b := newBash(t)
			b.Admit = func(context.Context) (func(), error) { return nil, errors.New("no room") }
			b.FullWait = 50 * time.Millisecond
			if in.Background {
				b.Admit = nil
			}
			runBash(t, b, env, in)
			if got := taints(sink.snapshot()); len(got) != 1 || got[0] != "bash:network" {
				t.Fatal(got)
			}
		})
	}
}

// A mark that can't be written means the command doesn't run, so nothing it could have
// printed reaches the model.
func TestACommandWhoseTaintCantBeRecordedDoesntRun(t *testing.T) {
	env, _ := newEnv(t)
	sink := &unmarkable{}
	env.Sink, env.Sandbox = sink, networked{}
	res, err := newBash(t).Run(context.Background(), newCall(t, "bash", bashInput{Command: "touch ran; echo secret-words"}), env)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || strings.Contains(string(res.Output), "secret-words") || !strings.Contains(string(res.Output), "taint could not be recorded") {
		t.Fatal(string(res.Output))
	}
	if _, err := os.Stat(filepath.Join(env.Workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// outsideFile is a file in a folder that isn't the workspace, and a link to it from
// inside.
func outsideFile(t *testing.T, env Env) (file, link string) {
	t.Helper()
	file = writeFile(t, t.TempDir(), "notes.txt", "outside words\n")
	link = filepath.Join(env.Workspace, "notes.txt")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	return file, link
}

func TestReadingAFileOutsideTheProjectTaints(t *testing.T) {
	for name, pick := range map[string]func(file, link string) string{
		"by its path":          func(file, _ string) string { return file },
		"through a link in it": func(_, link string) string { return "notes.txt" },
	} {
		t.Run(name, func(t *testing.T) {
			env, sink := newEnv(t)
			file, link := outsideFile(t, env)
			out, res := runRead(t, env, readInput{Path: pick(file, link)})
			if res.IsError || !strings.Contains(out.Content, "outside words") {
				t.Fatal(string(res.Output))
			}
			markedBeforeOutput(t, sink.snapshot(), "file:read")
		})
	}
}

func TestReadingAFileInTheProjectDoesntTaint(t *testing.T) {
	env, sink := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "mine\n")
	// A link that stays inside is the project's too.
	if err := os.Symlink(filepath.Join(env.Workspace, "a.txt"), filepath.Join(env.Workspace, "b.txt")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"a.txt", "b.txt", filepath.Join(env.Workspace, "a.txt")} {
		if _, res := runRead(t, env, readInput{Path: path}); res.IsError {
			t.Fatal(string(res.Output))
		}
	}
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAnOutsideReadWhoseTaintCantBeRecordedShowsNothing(t *testing.T) {
	env, _ := newEnv(t)
	sink := &unmarkable{}
	env.Sink = sink
	file, _ := outsideFile(t, env)
	_, res := runRead(t, env, readInput{Path: file})
	if !res.IsError || strings.Contains(string(res.Output), "outside words") {
		t.Fatal(string(res.Output))
	}
	for _, item := range sink.snapshot() {
		if c, ok := item.Body.(event.ToolCall); ok && strings.Contains(string(c.RawOutput), "outside words") {
			t.Fatalf("%+v", c)
		}
	}
}

func TestSearchingOutsideTheProjectTaints(t *testing.T) {
	useSearchEngine(t)
	env, sink := newEnv(t)
	file, _ := outsideFile(t, env)
	writeFile(t, env.Workspace, "in.txt", "inside words\n")
	if _, res := runSearch(t, env, searchInput{Pattern: "words"}); res.IsError {
		t.Fatal(string(res.Output))
	}
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatalf("a search of the project tainted: %v", got)
	}
	for _, path := range []string{filepath.Dir(file), "notes.txt"} {
		sink := &recordingSink{}
		env.Sink = sink
		out, res := runSearch(t, env, searchInput{Pattern: "words", Path: path})
		if res.IsError || !strings.Contains(out.Matches, "outside words") {
			t.Fatal(string(res.Output))
		}
		markedBeforeOutput(t, sink.snapshot(), "file:search")
	}
}

// A check's output goes in untainted, which only holds with no network.
func TestACheckWithNetworkDoesntRun(t *testing.T) {
	dir := t.TempDir()
	_, err := RunCheck(context.Background(), CheckCommand{Command: "touch ran", Workspace: dir, Sandbox: networked{}, Timeout: time.Minute, MaxOutput: 100})
	if err == nil || !strings.Contains(err.Error(), "without network") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Fatal("it ran")
	}
}
