package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// Remote discovery of shared sessions, end to end: a phone paired with a laptop,
// through a relay, sees and drives exactly what the laptop's person shares with
// their own devices, at the level shared, and nothing else.

func listedOn(t *testing.T, c *api.Client) []event.SessionID {
	t.Helper()
	var ids []event.SessionID
	for _, s := range nativeCall[api.ListSessionsResult](t, c, "session.list", api.ListSessionsParams{}).Sessions {
		ids = append(ids, s.ID)
	}
	return ids
}

func TestMyDevicesSeeExactlyTheSharedSessionsAcrossTheRelay(t *testing.T) {
	p := newControlPair(t, "", makeAFile)
	allow(t, p.laptop.dev, "sam-phone", "session.observe", "session.prompt", "session.manage")
	shared := p.privateSession(t, "a", "shared-work")
	private := p.privateSession(t, "b", "private-work")
	p.laptop.share(t, shared, event.SharingEntry{Audience: "my-devices", Level: "view"})

	rc, h := p.phone.mustRemote(t, "sam-laptop")
	// Shared at view: the pin allows more, sharing gives no more than view.
	if !slices.Equal(h.Grants, []string{"session.observe"}) {
		t.Fatalf("hello %+v", h)
	}
	if got := listedOn(t, rc); !slices.Equal(got, []event.SessionID{shared}) {
		t.Fatalf("listed %v", got)
	}
	watch := nativeCall[api.WatchResult](t, rc, "daemon.watch", api.Empty{})
	if len(watch.Sessions) != 1 || watch.Sessions[0].ID != shared || len(watch.Escalations) != 0 {
		t.Fatalf("watch %+v", watch)
	}
	// The private one is answered as one that doesn't exist, whichever way it is asked.
	meta := nativeCall[api.SessionResult](t, p.laptop.c, "session.get", api.SessionRef{SessionID: private}).Session
	_, addr := p.laptop.names.Of(private, meta.ProjectID)
	for _, ask := range []struct {
		method string
		params any
	}{
		{"session.get", api.SessionRef{SessionID: private}},
		{"session.get", api.SessionRef{SessionID: "guessed"}},
		{"session.read", api.ReadParams{SessionID: private}},
		{"session.resolve", api.ResolveAddressParams{Address: addr}},
		{"session.resolve", api.ResolveAddressParams{Address: "sam-laptop/nothing-here"}},
		{"project.list", api.Empty{}},
		{"project.get", api.ProjectRef{ProjectID: meta.ProjectID}},
	} {
		if e := callErr(t, rc, ask.method, ask.params); e.Data.Code != api.CodeNotPermitted {
			t.Fatalf("%s %+v: %+v", ask.method, ask.params, e)
		}
	}
	from := uint64(0)
	if e := callErr(t, rc, "session.subscribe", api.SubscribeParams{SessionID: private, From: &from}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("%+v", e)
	}
	// The shared one resolves by its address, and reads the same there as here.
	sharedMeta := nativeCall[api.SessionResult](t, p.laptop.c, "session.get", api.SessionRef{SessionID: shared}).Session
	_, sharedAddr := p.laptop.names.Of(shared, sharedMeta.ProjectID)
	if got := nativeCall[api.SessionResult](t, rc, "session.resolve", api.ResolveAddressParams{Address: sharedAddr}).Session.ID; got != shared {
		t.Fatalf("resolved %s", got)
	}
	remote, _ := follow(t, rc, shared)
	local, _ := follow(t, p.laptop.dial(t, "attach-here"), shared)
	submit(t, p.laptop.c, shared, "m1", "the remote says hi")
	waitUntil(t, "the turn", nativeTimeout, func() bool {
		return countTurnNotices(p.laptop.entries(t, shared), loop.NoticeTurnCompleted) == 1
	})
	entries := p.laptop.entries(t, shared)
	remote.sameAs(t, local, entries[len(entries)-1].Seq)
	// View can't chat or run it, whatever the pin allows.
	if e := callErr(t, rc, "session.submit", api.SubmitParams{SessionID: shared, ClientMsgID: "x", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "hi"}}}}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("chat at view: %+v", e)
	}
	if e := callErr(t, rc, "session.rename", api.RenameSessionParams{SessionID: shared, Name: "mine"}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("rename at view: %+v", e)
	}

	// Raised to control: the phone is cut off, connects again, and may run it now. A
	// message from the person's own device doesn't taint the session.
	p.laptop.share(t, shared, event.SharingEntry{Audience: "my-devices", Level: "control"})
	if why := remote.waitEnded(t, 5*time.Second); why == nil || why.Reason != api.RemoteWhySharingChanged {
		t.Fatalf("closed with %+v", why)
	}
	rc2, h2 := p.phone.mustRemote(t, "sam-laptop")
	if !slices.Equal(h2.Grants, []string{"session.observe", "session.prompt", "session.manage"}) {
		t.Fatalf("hello %+v", h2)
	}
	submit(t, rc2, shared, "m2", "the remote says hi again")
	nativeCall[api.SessionResult](t, rc2, "session.rename", api.RenameSessionParams{SessionID: shared, Name: "renamed-from-phone"})
	if s := nativeCall[api.SessionResult](t, p.laptop.c, "session.get", api.SessionRef{SessionID: shared}).Session; s.Tainted {
		t.Fatal("a message from the person's own device tainted the session")
	}
	if got := listedOn(t, rc2); !slices.Equal(got, []event.SessionID{shared}) {
		t.Fatalf("listed %v", got)
	}
}

// Revoking a sharing entry ends an attached device's stream at once, telling it why,
// and nothing written after reaches it; connecting again, it sees nothing.
func TestRevokingSharingEndsARemoteAttachAtOnce(t *testing.T) {
	for _, how := range []string{"session", "project"} {
		t.Run(how, func(t *testing.T) {
			p := newControlPair(t, "", makeAFile)
			allow(t, p.laptop.dev, "sam-phone", "session.observe", "session.prompt")
			id := p.privateSession(t, "a", "work")
			meta := nativeCall[api.SessionResult](t, p.laptop.c, "session.get", api.SessionRef{SessionID: id}).Session
			if how == "session" {
				p.laptop.share(t, id, event.SharingEntry{Audience: "my-devices", Level: "chat"})
			} else {
				setProjectSharing(t, p.laptop, meta.ProjectID, `[{audience="my-devices",level="chat"}]`)
			}
			rc, _ := p.phone.mustRemote(t, "sam-laptop")
			f, _ := follow(t, rc, id)
			waitUntil(t, "the snapshot", nativeTimeout, func() bool { return f.count() > 0 })

			start := time.Now()
			if how == "session" {
				p.laptop.share(t, id) // hidden
			} else {
				setProjectSharing(t, p.laptop, meta.ProjectID, `[]`)
			}
			why := f.waitEnded(t, 5*time.Second)
			if why == nil || why.Reason != api.RemoteWhySharingChanged || !strings.Contains(why.Message, "connect again") {
				t.Fatalf("closed with %+v", why)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("cut off after %v", d)
			}
			seen := f.count()
			submit(t, p.laptop.c, id, "after", "the remote says hi")
			waitUntil(t, "the turn", nativeTimeout, func() bool {
				return countTurnNotices(p.laptop.entries(t, id), loop.NoticeTurnCompleted) == 1
			})
			if f.count() != seen {
				t.Fatal("entries reached the device after the revoke")
			}
			rc2, h := p.phone.mustRemote(t, "sam-laptop")
			if got := listedOn(t, rc2); len(got) != 0 {
				t.Fatalf("listed %v", got)
			}
			if !slices.Equal(h.Grants, []string{"session.observe"}) {
				t.Fatalf("hello %+v", h)
			}
		})
	}
}

func setProjectSharing(t *testing.T, n *ctlNode, id event.ProjectID, value string) {
	t.Helper()
	nativeCall[api.ProjectConfigWriteResult](t, n.c, "project.config.set", api.ProjectConfigSetParams{
		ProjectConfigRef: api.ProjectConfigRef{ProjectID: id}, Key: "sharing", Value: value, Confirm: true,
	})
}

// The laptop's person sees the phone watching a shared session, and sees it go.
func TestTheOwnerSeesADeviceWatching(t *testing.T) {
	p := newControlPair(t, "", makeAFile)
	allow(t, p.laptop.dev, "sam-phone", "session.observe")
	id := p.session(t)
	watchers := func() []api.Watcher {
		return nativeCall[api.SessionResult](t, p.laptop.c, "session.get", api.SessionRef{SessionID: id}).Session.Watchers
	}
	if got := watchers(); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	rc, _ := p.phone.mustRemote(t, "sam-laptop")
	follow(t, rc, id)
	if got := watchers(); !slices.Equal(got, []api.Watcher{{Kind: api.WatcherDevice, Name: "sam-phone"}}) {
		t.Fatalf("%+v", got)
	}
	rc.Close()
	waitUntil(t, "the watcher to go", nativeTimeout, func() bool { return len(watchers()) == 0 })
}

// A peer: entry for one of the person's own devices binds to its pinned key, and
// that device, by that key, sees what it names.
func TestAPeerEntryReachesTheDeviceItNames(t *testing.T) {
	p := newControlPair(t, "", makeAFile)
	allow(t, p.laptop.dev, "sam-phone", "session.observe")
	id := p.privateSession(t, "a", "work")
	p.laptop.share(t, id, event.SharingEntry{Audience: "peer:sam-phone", Level: "view"})
	rc, _ := p.phone.mustRemote(t, "sam-laptop")
	if got := listedOn(t, rc); !slices.Equal(got, []event.SessionID{id}) {
		t.Fatalf("listed %v", got)
	}
}

// A device the laptop's person allowed remote control but never marked as theirs
// sees nothing shared with my-devices; unmarking a device cuts it off at once.
func TestOnlyADeviceMarkedYoursIsInMyDevices(t *testing.T) {
	p := newControlPair(t, "", makeAFile)
	allow(t, p.laptop.dev, "sam-phone", "session.observe")
	id := p.session(t)
	rc, _ := p.phone.mustRemote(t, "sam-laptop")
	f, _ := follow(t, rc, id)
	if _, err := cliStore(t, p.laptop.dev).SetOwn("sam-phone", false); err != nil {
		t.Fatal(err)
	}
	if why := f.waitEnded(t, 5*time.Second); why == nil || why.Reason != remoteWhyGrantsChanged {
		t.Fatalf("closed with %+v", why)
	}
	rc2, _ := p.phone.mustRemote(t, "sam-laptop")
	if got := listedOn(t, rc2); len(got) != 0 {
		t.Fatalf("a device not marked yours sees %v", got)
	}
	// Nor can it be named.
	err := p.laptop.c.Call(context.Background(), "session.sharing", api.SessionSharingParams{
		SessionID: id, Entries: []event.SharingEntry{{Audience: "peer:sam-phone", Level: "view"}}, Confirm: true, ClientMsgID: "name-it",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "omni peers mine") {
		t.Fatalf("naming it: %v", err)
	}
}
