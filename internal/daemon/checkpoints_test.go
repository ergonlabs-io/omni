package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

func scratchConfinement(t *testing.T) func(api.NativeSession) (Confinement, error) {
	return func(api.NativeSession) (Confinement, error) { return unconfined{scratch: t.TempDir()}, nil }
}

func askIn(t *testing.T, c *api.Client, id event.SessionID, key, input string) {
	t.Helper()
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: key,
		Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: input}}}})
}

// startTurn starts a session and sees its first turn through.
func startTurn(t *testing.T, c *api.Client, workspace string) api.Session {
	t.Helper()
	s := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	return waitForState(t, c, s.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })
}

func revertCall(t *testing.T, c *api.Client, p api.RevertParams) (checkpoint.Outcome, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	var out checkpoint.Outcome
	return out, c.Call(ctx, "session.revert", p, &out)
}

func TestARevertOverTheClientProtocol(t *testing.T) {
	c, store, backend := nativeDaemonWith(t, scratchConfinement(t),
		anthropicReply("", "echo agent > a.txt && echo new > b.txt"), anthropicReply("done", ""),
		anthropicReply("", "echo more > a.txt"), anthropicReply("done", ""),
		anthropicReply("ok", ""))
	workspace := folder(t)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(workspace, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write("a.txt", "person\n")
	s := startTurn(t, c, workspace)
	askIn(t, c, s.ID, "c2", "again")
	waitForState(t, c, s.ID, func(got api.Session) bool { return got.State == api.StateIdle && got.LastSeq > s.LastSeq+5 })

	list := nativeCall[api.CheckpointsResult](t, c, "session.checkpoints", api.SessionRef{SessionID: s.ID})
	if list.Turns != 2 || len(list.Checkpoints) != 3 || list.Checkpoints[2].Turn != 2 || list.Checkpoints[2].Kind != checkpoint.KindCall {
		t.Fatalf("checkpoints: %+v", list)
	}

	// Nothing is in the way of looking.
	dry, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, DryRun: true})
	if err != nil || dry.Reverted || !slices.Equal(dry.Restored, []string{"a.txt"}) {
		t.Fatalf("dry run: %+v, %v", dry, err)
	}
	if read("a.txt") != "more\n" {
		t.Fatal("a dry run changed a file")
	}
	if _, err := revertCall(t, c, api.RevertParams{SessionID: s.ID}); err == nil {
		t.Fatal("a revert with no clientMsgId went ahead")
	}

	// A person's edit stops it, and it says so.
	write("a.txt", "person again\n")
	stopped, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, ClientMsgID: "r1"})
	if err != nil || stopped.Reverted || len(stopped.Conflicts) != 1 {
		t.Fatalf("revert: %+v, %v", stopped, err)
	}

	zero := 0
	out, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, ClientMsgID: "r2", AfterTurn: &zero, Force: true})
	if err != nil || !out.Reverted || !out.Exact {
		t.Fatalf("revert: %+v, %v", out, err)
	}
	if read("a.txt") != "person\n" {
		t.Errorf("a.txt is %q", read("a.txt"))
	}
	if _, err := os.Stat(filepath.Join(workspace, "b.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("b.txt: %v", err)
	}
	// A retry does nothing, and says nothing twice.
	again, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, ClientMsgID: "r2", AfterTurn: &zero, Force: true})
	if err != nil || !again.Repeat {
		t.Fatalf("retry: %+v, %v", again, err)
	}

	// The log says what was done, and the model hears of it next.
	entries, err := store.Peek(context.Background(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	notes, turnDiffs := 0, 0
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.Notice:
			if b.Code == "checkpoint_reverted" {
				notes++
			}
		case event.Diff:
			if b.ToolCallID == "" {
				turnDiffs++
			}
		}
	}
	if notes != 1 || turnDiffs != 2 {
		t.Errorf("%d notices, %d diffs", notes, turnDiffs)
	}
	before := len(backend.Requests())
	askIn(t, c, s.ID, "c3", "carry on")
	deadline := time.Now().Add(nativeTimeout)
	for len(backend.Requests()) == before {
		if time.Now().After(deadline) {
			t.Fatal("the next turn never asked the model")
		}
		time.Sleep(5 * time.Millisecond)
	}
	requests := backend.Requests()
	if last := string(requests[len(requests)-1]); !strings.Contains(last, "reverted the working tree") {
		t.Errorf("the model wasn't told: %s", last)
	}
}

func TestARevertWaitsForNoTurn(t *testing.T) {
	c, _, _ := nativeDaemonWith(t, scratchConfinement(t), anthropicReply("", "sleep 30"), anthropicReply("done", ""))
	s := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: folder(t), Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	waitForState(t, c, s.ID, func(s api.Session) bool { return s.State == api.StateRunning })
	_, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, ClientMsgID: "r1"})
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeSessionBusy {
		t.Fatalf("got %v", err)
	}
	nativeCall[api.CancelResult](t, c, "session.cancel", api.CancelParams{SessionID: s.ID, ClientMsgID: "c2"})
}

// refusesName is a sandbox that keeps one name from being written.
type refusesName struct {
	unconfined
	name string
}

func (r refusesName) CheckWrite(path string) error {
	if filepath.Base(path) == r.name {
		return errors.New("protected")
	}
	return nil
}

// A revert runs where nothing confines it, so the session's sandbox has to be asked.
func TestARevertWritesNothingTheSessionCouldnt(t *testing.T) {
	c, _, _ := nativeDaemonWith(t, func(api.NativeSession) (Confinement, error) {
		return refusesName{unconfined{scratch: t.TempDir()}, "locked.txt"}, nil
	}, anthropicReply("", "echo after > locked.txt"), anthropicReply("done", ""))
	workspace := folder(t)
	path := filepath.Join(workspace, "locked.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := startTurn(t, c, workspace)
	out, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, ClientMsgID: "r1", Force: true})
	if err != nil || out.Reverted || len(out.Conflicts) != 1 || !out.Conflicts[0].Fixed {
		t.Fatalf("revert: %+v, %v", out, err)
	}
	if data, _ := os.ReadFile(path); string(data) != "after\n" {
		t.Fatalf("it wrote: %q", data)
	}
}

func TestNothingToRevertIsAnAnswer(t *testing.T) {
	c, _, _ := nativeDaemonWith(t, scratchConfinement(t), anthropicReply("hello", ""))
	s := startTurn(t, c, folder(t))
	_, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, ClientMsgID: "r1"})
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(err.Error(), "hasn't changed anything") {
		t.Errorf("got %v", err)
	}
}

func TestDeletingASessionDeletesItsCheckpoints(t *testing.T) {
	c, _, _ := nativeDaemonWith(t, scratchConfinement(t), anthropicReply("", "echo x > a.txt"), anthropicReply("done", ""))
	s := startTurn(t, c, folder(t))
	dir := storeOf(t, s.ID)
	if _, err := os.Stat(filepath.Join(dir, "config")); err != nil {
		t.Fatalf("no store where it should be: %v", err)
	}
	nativeCall[api.CancelResult](t, c, "session.cancel", api.CancelParams{SessionID: s.ID, ClientMsgID: "c2"})
	waitForState(t, c, s.ID, func(s api.Session) bool { return s.State == api.StateEnded })
	// A session that has been stopped takes a moment to let go.
	deadline := time.Now().Add(nativeTimeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
		err := c.Call(ctx, "session.delete", api.SessionRef{SessionID: s.ID}, nil)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session.delete: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the store outlived its session: %v", err)
	}
}

// A real sandbox gives a revert its rules: a repo's read_only rule keeps a path out
// of the store, and a revert writes nothing the session couldn't.
func TestCheckpointsUnderTheRealSandbox(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	const bait = "OMNI-BAIT-readonly"
	workspace := folder(t)
	for name, text := range map[string]string{
		".omni.conf": "read_only = [\"vendor\"]\n", "vendor/lib.go": bait, "a.txt": "before\n", ".env": "SECRET=" + bait + "\n",
	} {
		path := filepath.Join(workspace, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c, _, _ := nativeDaemonWith(t, nil, anthropicReply("", "echo after > a.txt"), anthropicReply("done", ""))
	s := startTurn(t, c, workspace)
	out, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, ClientMsgID: "r1"})
	if err != nil || !out.Reverted || !out.Exact {
		t.Fatalf("revert: %+v, %v", out, err)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "a.txt"))
	if err != nil || string(data) != "before\n" {
		t.Fatalf("a.txt: %q, %v", data, err)
	}
	dir := storeOf(t, s.ID)
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("%s is %v", path, info.Mode().Perm())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if text := storeBytes(t, dir); strings.Contains(text, bait) {
		t.Fatal("a read-only path or a secret reached the store")
	}
}

// nativeRoots is each test's sessions directory, which nothing else gives it.
var nativeRoots sync.Map

func storeOf(t *testing.T, id event.SessionID) string {
	t.Helper()
	root, ok := nativeRoots.Load(t)
	if !ok {
		t.Fatal("this test has no daemon")
	}
	return filepath.Join(root.(string), string(id), checkpointsDir)
}

// storeBytes is every object a store holds, as git reads it.
func storeBytes(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "--git-dir", dir, "cat-file", "--batch-all-objects", "--batch")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}
	return string(out)
}
