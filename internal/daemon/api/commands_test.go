package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// nullSink keeps what a command says about itself nowhere.
type nullSink struct{}

func (nullSink) Emit(event.Item) error { return nil }
func (nullSink) EmitDelta(event.Delta) {}

// startCommand asks to put a command in s's background, the way a session's bash does,
// and gives back the task or what the model was told instead.
func startCommand(t *testing.T, s NativeSession, call string) (event.TaskID, string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.Tasks.Shutdown(ctx)
	})
	b := &tools.Bash{Processes: s.Tasks, Admit: s.Nest.AdmitCommand}
	input, err := json.Marshal(map[string]any{"command": "exec sleep 60", "background": true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Run(context.Background(), tools.Call{ID: event.ToolCallID(call), Name: "bash", Input: input}, tools.Env{
		Workspace: t.TempDir(), Sandbox: tools.Unconfined{}, Sink: nullSink{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		TaskID event.TaskID `json:"taskId"`
		Error  string       `json:"error"`
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	return out.TaskID, out.Error
}

func treeWithTasks(t *testing.T, n int, change func(*TreeLimits)) (*harness, *heldNative, NativeSession) {
	t.Helper()
	native := newHeldNative()
	h := newNativeHarness(t, native)
	h.srv.cfg.TreeLimits = func(event.ProjectID) TreeLimits {
		l := DefaultTreeLimits()
		l.MaxTasks = n
		if change != nil {
			change(&l)
		}
		return l
	}
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	return h, native, started(t, &native.fakeNative)
}

// Both kinds count, from every session in the tree, the top's too, and each sees the other.
func TestCommandsAndChildrenShareATreesLimit(t *testing.T) {
	_, n, root := treeWithTasks(t, 3, nil)
	child := background(t, n, root, "c1", event.WakeOnEvent)
	for s, call := range map[*NativeSession]string{&root: "top", &child: "below"} {
		if task, refused := startCommand(t, *s, call); task == "" {
			t.Fatalf("%s: %s", call, refused)
		}
	}
	task, refused := startCommand(t, root, "over")
	if task != "" || !strings.Contains(refused, "1 child sessions and 2 background commands running") {
		t.Fatalf("task %q: %s", task, refused)
	}
	if !strings.Contains(refused, "foreground") {
		t.Fatalf("nothing about what to do instead: %s", refused)
	}
	if task, _ := startCommand(t, child, "over-below"); task != "" {
		t.Fatal("a child got round it")
	}
	var over *loop.LimitError
	_, err := root.Nest.Spawn(context.Background(), loop.Spawn{Call: "c2", Task: "a task", Model: "m", Wake: event.WakeOnEvent})
	if !errors.As(err, &over) || over.Limit != "tasks" {
		t.Fatalf("spawn = %v", err)
	}
}

// A command that ended leaves room, however it ended.
func TestAKilledCommandFreesItsSlot(t *testing.T) {
	_, _, root := treeWithTasks(t, 1, nil)
	task, refused := startCommand(t, root, "first")
	if task == "" {
		t.Fatal(refused)
	}
	if next, _ := startCommand(t, root, "second"); next != "" {
		t.Fatal("no limit")
	}
	if _, err := root.Tasks.Kill(task, true); err != nil {
		t.Fatal(err)
	}
	if next, refused := startCommand(t, root, "third"); next == "" {
		t.Fatal(refused)
	}
}

// A run's commands go with it, and so does what they counted for.
func TestARunThatEndedHoldsNoSlot(t *testing.T) {
	_, n, root := treeWithTasks(t, 2, nil)
	child := background(t, n, root, "c1", event.WakeOnEvent)
	if task, refused := startCommand(t, child, "below"); task == "" {
		t.Fatal(refused)
	}
	if task, _ := startCommand(t, root, "full"); task != "" {
		t.Fatal("no limit")
	}
	release, _ := n.channels(child.Meta.ID)
	close(release)
	if !pollUntil(testTimeout, func() bool {
		task, _ := startCommand(t, root, fmt.Sprintf("after-%d", time.Now().UnixNano()))
		return task != ""
	}) {
		t.Fatal("the slot was never freed")
	}
	// The child's slot and its command's: the tree is empty.
	if task, refused := startCommand(t, root, "last"); task == "" {
		t.Fatal(refused)
	}
}

// However many ask at once, a tree gets exactly what it has room for.
func TestATreeCountsCommandsExactlyAtOnce(t *testing.T) {
	_, n, root := treeWithTasks(t, 5, nil)
	child := background(t, n, root, "c1", event.WakeOnEvent)
	other := background(t, n, root, "c2", event.WakeOnEvent)
	sessions := []NativeSession{root, child, other}
	var got atomic.Int32
	var all sync.WaitGroup
	for i := range 18 {
		all.Go(func() {
			if task, _ := startCommand(t, sessions[i%len(sessions)], fmt.Sprintf("call-%d", i)); task != "" {
				got.Add(1)
			}
		})
	}
	all.Wait()
	if got.Load() != 3 {
		t.Fatalf("%d commands started with room for 3", got.Load())
	}
	if running := root.Tasks.Running() + child.Tasks.Running() + other.Tasks.Running(); running != 3 {
		t.Fatalf("%d running", running)
	}
}

// From admit until the task counts, nothing else in the tree is told there is room, and
// a refusal gives the turn back.
func TestAdmittingACommandHoldsTheTree(t *testing.T) {
	_, n, root := treeWithTasks(t, 2, nil)
	child := background(t, n, root, "c1", event.WakeOnEvent)
	done, err := child.Nest.AdmitCommand(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := root.Nest.AdmitCommand(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a second command = %v", err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := root.Nest.Spawn(ctx, loop.Spawn{Call: "c2", Task: "a task", Model: "m", Wake: event.WakeOnEvent}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a spawn = %v", err)
	}
	done()

	full := background(t, n, root, "c3", event.WakeOnEvent)
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		var over *loop.LimitError
		if _, err := full.Nest.AdmitCommand(ctx); !errors.As(err, &over) {
			t.Fatalf("admit = %v", err)
		}
	}
}

// Commands fill a tree's tasks, but a turn is a session's: if they counted, a tree full
// of commands could never hear from them.
func TestCommandsDontHoldBackEvents(t *testing.T) {
	_, _, root := treeWithTasks(t, 1, nil)
	if task, refused := startCommand(t, root, "first"); task == "" {
		t.Fatal(refused)
	}
	if err := root.Nest.AdmitEvent(context.Background()); err != nil {
		t.Fatalf("admit = %v", err)
	}
}

// A command spends nothing, so a tree's spending and age are no reason to refuse one:
// the person at the top goes on having the use of their shell.
func TestACommandOnlyNeedsRoom(t *testing.T) {
	_, n, root := treeWithTasks(t, 8, func(l *TreeLimits) { l.MaxWall = time.Nanosecond })
	background(t, n, root, "c1", event.WakeOnEvent)
	// A nanosecond of wall time is up as soon as the clock moves on.
	var over *loop.LimitError
	var err error
	if !pollUntil(testTimeout, func() bool {
		err = root.Nest.AdmitEvent(context.Background())
		return errors.As(err, &over)
	}) || over.Limit != "time" {
		t.Fatalf("admit = %v", err)
	}
	if task, refused := startCommand(t, root, "first"); task == "" {
		t.Fatal(refused)
	}
}
