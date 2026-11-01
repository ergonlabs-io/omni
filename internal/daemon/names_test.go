package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// refusal calls a method that has to fail, and returns the code it failed with.
func refusal(t *testing.T, c *api.Client, method string, params any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	var out any
	err := c.Call(ctx, method, params, &out)
	var e *api.Error
	if !errors.As(err, &e) {
		t.Fatalf("%s: %v", method, err)
	}
	return e.Data.Code
}

func resolves(t *testing.T, c *api.Client, addr string) event.SessionID {
	t.Helper()
	return nativeCall[api.SessionResult](t, c, "session.resolve", api.ResolveAddressParams{Address: addr}).Session.ID
}

func namedSession(t *testing.T, c *api.Client, key, path, name string) api.Session {
	t.Helper()
	return nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: key, Path: path, Model: "claude-test", Name: name}).Session
}

func TestAddressesFollowTheNamesOfTheMoment(t *testing.T) {
	c, _, _ := nativeDaemon(t)
	s := namedSession(t, c, "a", folder(t), "backend-orders")
	nativeCall[api.ProjectResult](t, c, "project.update", api.UpdateProjectParams{ProjectID: s.ProjectID, Name: new("shop-api")})

	got := nativeCall[api.SessionResult](t, c, "session.get", api.SessionRef{SessionID: s.ID}).Session
	parts := strings.Split(got.Address, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != "shop-api" || parts[2] != "backend-orders" {
		t.Fatalf("address %q", got.Address)
	}
	// Under the name the project had, too.
	if resolves(t, c, s.Address) != s.ID {
		t.Errorf("%s no longer reaches the session", s.Address)
	}
	if resolves(t, c, got.Address) != s.ID || resolves(t, c, "backend-orders") != s.ID {
		t.Errorf("the new address doesn't reach it")
	}

	for _, wrong := range []string{
		parts[0] + "/other/backend-orders",
		parts[0] + "/backend-orders",
		parts[0] + "/shop-api/nothing",
		"nothing",
	} {
		if code := refusal(t, c, "session.resolve", api.ResolveAddressParams{Address: wrong}); code != api.CodeNotFound {
			t.Errorf("%s: %s", wrong, code)
		}
	}
	if code := refusal(t, c, "session.resolve", api.ResolveAddressParams{Address: "someone-else/shop-api/backend-orders"}); code != api.CodeNotFound {
		t.Errorf("another device: %s", code)
	}
	if code := refusal(t, c, "session.resolve", api.ResolveAddressParams{Address: "a/b/c/d"}); code != api.CodeInvalidParams {
		t.Errorf("four parts: %s", code)
	}
}

func TestRenameKeepsAnAlias(t *testing.T) {
	c, _, _ := nativeDaemon(t)
	path := folder(t)
	s := namedSession(t, c, "a", path, "first")
	before := s.Address

	got := nativeCall[api.SessionResult](t, c, "session.rename", api.RenameSessionParams{SessionID: s.ID, Name: "second"}).Session
	if got.Name != "second" || got.Title.Text != "second" || !strings.HasSuffix(got.Address, "/second") {
		t.Fatalf("%+v", got)
	}
	if resolves(t, c, before) != s.ID || resolves(t, c, "first") != s.ID || resolves(t, c, "second") != s.ID {
		t.Error("a name it had stopped reaching it")
	}

	// An alias is as taken as a name, for making a session and for renaming one.
	if code := refusal(t, c, "session.create", api.CreateSessionParams{ClientMsgID: "b", Path: path, Name: "first"}); code != api.CodeNameTaken {
		t.Errorf("create: %s", code)
	}
	other := namedSession(t, c, "c", path, "")
	if code := refusal(t, c, "session.rename", api.RenameSessionParams{SessionID: other.ID, Name: "first"}); code != api.CodeNameTaken {
		t.Errorf("rename: %s", code)
	}

	// A first name is a rename of its ID, so that address still works as well.
	unnamed := other.Address
	if !strings.HasSuffix(unnamed, "/"+string(other.ID)) {
		t.Fatalf("address %q", unnamed)
	}
	nativeCall[api.SessionResult](t, c, "session.rename", api.RenameSessionParams{SessionID: other.ID, Name: "third"})
	if resolves(t, c, unnamed) != other.ID {
		t.Error("the address it had stopped reaching it")
	}

	got = nativeCall[api.SessionResult](t, c, "session.rename", api.RenameSessionParams{SessionID: s.ID, Name: "first"}).Session
	if got.Name != "first" || resolves(t, c, "second") != s.ID {
		t.Errorf("going back: %+v", got)
	}
}

func TestSomeNamesCanNeverBeASessions(t *testing.T) {
	c, _, _ := nativeDaemon(t)
	s := namedSession(t, c, "a", folder(t), "")
	for _, name := range []string{"parent", "child", "ses_abc", "a/b", "-rf", " x", "a\nb", "a‮b", strings.Repeat("x", 65)} {
		if code := refusal(t, c, "session.rename", api.RenameSessionParams{SessionID: s.ID, Name: name}); code != api.CodeInvalidParams {
			t.Errorf("%q: %s", name, code)
		}
	}
	if code := refusal(t, c, "session.rename", api.RenameSessionParams{SessionID: "ses_none", Name: "x"}); code != api.CodeNotFound {
		t.Errorf("no such session: %s", code)
	}
}

func TestADeletedAddressAnswersGone(t *testing.T) {
	c, store, _ := nativeDaemon(t)
	path := folder(t)
	s := namedSession(t, c, "a", path, "old")
	s = nativeCall[api.SessionResult](t, c, "session.rename", api.RenameSessionParams{SessionID: s.ID, Name: "new"}).Session
	device := strings.Split(s.Address, "/")[0]

	nativeCall[api.Empty](t, c, "session.delete", api.SessionRef{SessionID: s.ID})

	for _, addr := range []string{s.Address, "old", "new", string(s.ID), strings.ReplaceAll(s.Address, "/new", "/old"), strings.ReplaceAll(s.Address, "/new", "/"+string(s.ID))} {
		if code := refusal(t, c, "session.resolve", api.ResolveAddressParams{Address: addr}); code != api.CodeGone {
			t.Errorf("%s: %s", addr, code)
		}
	}
	if code := refusal(t, c, "session.resolve", api.ResolveAddressParams{Address: device + "/elsewhere/new"}); code != api.CodeNotFound {
		t.Errorf("under the wrong project: %s", code)
	}

	if _, err := store.Get(context.Background(), s.ID); !errors.Is(err, sessionlog.ErrNotFound) {
		t.Errorf("the session is still there: %v", err)
	}
	if code := refusal(t, c, "session.get", api.SessionRef{SessionID: s.ID}); code != api.CodeNotFound {
		t.Errorf("get: %s", code)
	}
	if got := nativeCall[api.ListSessionsResult](t, c, "session.list", api.ListSessionsParams{}); len(got.Sessions) != 0 {
		t.Errorf("listed: %+v", got)
	}

	// The name can't come to mean someone else, and the key that made the session
	// can't bring it back behind an address that says gone.
	if code := refusal(t, c, "session.create", api.CreateSessionParams{ClientMsgID: "b", Path: path, Name: "old"}); code != api.CodeNameTaken {
		t.Errorf("name: %s", code)
	}
	if code := refusal(t, c, "session.create", api.CreateSessionParams{ClientMsgID: "a", Path: path, Model: "claude-test", Name: "new2"}); code != api.CodeGone {
		t.Errorf("key: %s", code)
	}
}

func TestAnAddressOutlivesARestartAndAProjectRename(t *testing.T) {
	home := t.TempDir()
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	ctx := context.Background()
	projects := project.NewStore(home)
	p, err := projects.ResolveOrCreate(folder(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []event.SessionID{"ses_1", "ses_2"} {
		log, lease, err := store.Create(ctx, event.SessionMeta{ID: id, Kind: "native", ProjectID: p.ID})
		if err != nil {
			t.Fatal(err)
		}
		log.Close()
		lease.Release()
	}
	n := NewNames(home, store)
	if err := n.Name("ses_1", "kept"); err != nil {
		t.Fatal(err)
	}
	if err := n.Bury(map[event.SessionID]event.ProjectID{"ses_2": p.ID}); err != nil {
		t.Fatal(err)
	}

	name := "renamed"
	if _, err := projects.Update(p.ID, project.Update{Name: &name}); err != nil {
		t.Fatal(err)
	}
	n = NewNames(home, store)
	_, addr := n.Of("ses_1", p.ID)
	if want := n.Device() + "/renamed/kept"; addr != want {
		t.Errorf("address %q, want %q", addr, want)
	}
	for _, s := range []string{addr, n.Device() + "/" + p.Name + "/kept"} {
		if id, err := n.Resolve(ctx, s); id != "ses_1" || err != nil {
			t.Errorf("%s: %q %v", s, id, err)
		}
	}
	for _, s := range []string{n.Device() + "/renamed/ses_2", n.Device() + "/" + p.Name + "/ses_2"} {
		if _, err := n.Resolve(ctx, s); !errors.Is(err, address.ErrGone) {
			t.Errorf("%s: %v", s, err)
		}
	}
}

func TestDeviceNameStartsEveryAddressOnceSet(t *testing.T) {
	home := t.TempDir()
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	n := NewNames(home, store)
	if n.Device() != identity.DefaultDeviceName() {
		t.Errorf("device %q", n.Device())
	}
	// Set as `omni device` does it, with the daemon already up.
	if err := identity.SetDeviceName(home, "priya-mac"); err != nil {
		t.Fatal(err)
	}
	if n.Device() != "priya-mac" {
		t.Errorf("device %q", n.Device())
	}
	if _, addr := n.Of("ses_1", ""); addr != "priya-mac/ses_1" {
		t.Errorf("address %q", addr)
	}
	if _, err := n.Resolve(context.Background(), "other-mac/ses_1"); !errors.Is(err, address.ErrElsewhere) {
		t.Errorf("another device: %v", err)
	}
}

func TestDeleteRefusesWhatIsInUse(t *testing.T) {
	c, _, _ := nativeDaemon(t)
	s := namedSession(t, c, "a", folder(t), "busy")
	sub := nativeCall[api.SubscribeResult](t, c, "session.subscribe", api.SubscribeParams{SessionID: s.ID})
	if code := refusal(t, c, "session.delete", api.SessionRef{SessionID: s.ID}); code != api.CodeSessionBusy {
		t.Fatalf("delete: %s", code)
	}
	// Refused means nothing happened, down to the name.
	if resolves(t, c, "busy") != s.ID {
		t.Fatal("the name went with the refusal")
	}
	nativeCall[api.Empty](t, c, "session.unsubscribe", api.UnsubscribeParams{SubscriptionID: sub.SubscriptionID})
	nativeCall[api.Empty](t, c, "session.delete", api.SessionRef{SessionID: s.ID})
}

func TestDeleteTakesTheWholeTreeFromTheTop(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "the child's task"):
			return text("child done")
		case answered(body):
			return text("parent done")
		}
		return spawnCall(map[string]any{"task": "the child's task"})
	})
	id := tr.start(t, folder(t), "start a child")
	entries := tr.waitFor(t, id, hasResult)
	children := childrenOf(entries)
	if len(children) != 1 {
		t.Fatalf("children %v", children)
	}
	waitForState(t, tr.c, id, func(s api.Session) bool { return s.State == api.StateIdle })
	waitForState(t, tr.c, children[0], func(s api.Session) bool { return s.State == api.StateIdle })

	child := nativeCall[api.SessionResult](t, tr.c, "session.get", api.SessionRef{SessionID: children[0]}).Session
	if !strings.HasSuffix(child.Address, "/"+string(child.ID)) || child.Title.Text == "" {
		t.Errorf("a child goes by its ID and keeps its title: %+v", child)
	}
	if code := refusal(t, tr.c, "session.delete", api.SessionRef{SessionID: child.ID}); code != api.CodeInvalidParams {
		t.Errorf("the child alone: %s", code)
	}

	// A run stays open a while after its last turn, and that counts as in use.
	if code := refusal(t, tr.c, "session.delete", api.SessionRef{SessionID: id}); code != api.CodeSessionBusy {
		t.Errorf("while open: %s", code)
	}
	nativeCall[api.CancelResult](t, tr.c, "session.cancel", api.CancelParams{SessionID: id, ClientMsgID: "stop"})
	deadline := time.Now().Add(nativeTimeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
		err := tr.c.Call(ctx, "session.delete", api.SessionRef{SessionID: id}, nil)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, gone := range []event.SessionID{id, child.ID} {
		if code := refusal(t, tr.c, "session.resolve", api.ResolveAddressParams{Address: string(gone)}); code != api.CodeGone {
			t.Errorf("%s: %s", gone, code)
		}
	}
}
