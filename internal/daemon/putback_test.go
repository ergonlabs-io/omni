package daemon

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// Putting back one turn, and one file of it, over the protocol, as the desktop app
// does, with the daemon's Trash a fake one in the test's own folder.
func TestPuttingBackATurnOverTheProtocol(t *testing.T) {
	home, err := os.MkdirTemp("", "omni-native")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	bin := trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	upstream := httptest.NewServer(replaybackend.Script(
		anthropicReply("", "echo agent > a.txt && echo new > b.txt"), anthropicReply("done", ""),
		anthropicReply("", "echo more > c.txt"), anthropicReply("done", "")))
	t.Cleanup(upstream.Close)
	c, store := serveNative(t, home, io.Discard, &Native{
		Provider: func(event.SessionMeta) (provider.Provider, Reach, error) {
			p, err := provider.NewAnthropic(provider.Options{BaseURL: upstream.URL})
			return p, Reach{}, err
		},
		Capacity: capacity.New(capacity.Options{}),
		Confine:  scratchConfinement(t),
		Limits:   loop.Limits{Backoff: time.Millisecond, IdleTimeout: time.Hour},
		Settings: anyProject(nil),
		Trash:    bin,
	})
	workspace := folder(t)
	if err := os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("person\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	s := startTurn(t, c, workspace)
	askIn(t, c, s.ID, "c2", "again")
	waitForState(t, c, s.ID, func(got api.Session) bool { return got.State == api.StateIdle && got.LastSeq > s.LastSeq+5 })
	list := nativeCall[api.CheckpointsResult](t, c, "session.checkpoints", api.SessionRef{SessionID: s.ID})
	var first event.TurnID
	for _, cp := range list.Checkpoints {
		if cp.Turn == 1 {
			first = cp.TurnID
		}
	}
	if first == "" {
		t.Fatalf("no first turn: %+v", list)
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(workspace, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	plan, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, UndoTurn: first, DryRun: true})
	if err != nil || !slices.Equal(plan.Restored, []string{"a.txt"}) || !slices.Equal(plan.Trashed, []string{"b.txt"}) || slices.Contains(plan.Removed, "c.txt") {
		t.Fatalf("plan: %+v, %v", plan, err)
	}
	one, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, UndoTurn: first, Paths: []string{"b.txt"}, ClientMsgID: "r1"})
	if err != nil || !one.Reverted || !slices.Equal(one.Trashed, []string{"b.txt"}) {
		t.Fatalf("one file: %+v, %v", one, err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "b.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("b.txt: %v", err)
	}
	files := bin.Dir()
	if runtime.GOOS == "linux" {
		files = filepath.Join(files, "files")
	}
	if got, err := os.ReadFile(filepath.Join(files, "b.txt")); err != nil || string(got) != "new\n" {
		t.Errorf("b.txt in the Trash: %q %v", got, err)
	}
	if read("a.txt") != "agent\n" || read("c.txt") != "more\n" {
		t.Error("a put back of one file changed others")
	}
	whole, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, UndoTurn: first, ClientMsgID: "r2"})
	if err != nil || !whole.Reverted || read("a.txt") != "person\n" || read("c.txt") != "more\n" {
		t.Fatalf("the turn: %+v, %v", whole, err)
	}
	if _, err := revertCall(t, c, api.RevertParams{SessionID: s.ID, UndoTurn: first, Paths: []string{"../x"}, ClientMsgID: "r3"}); err == nil {
		t.Error("a path outside the folder was taken")
	}

	entries, err := store.Peek(context.Background(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	said := 0
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == loop.NoticeReverted && strings.Contains(n.Text, "put back what turn") {
			said++
			if !strings.Contains(n.Text, "Trash") && said == 1 {
				t.Errorf("the notice doesn't say the Trash: %s", n.Text)
			}
		}
	}
	if said != 2 {
		t.Errorf("%d notices", said)
	}
}
