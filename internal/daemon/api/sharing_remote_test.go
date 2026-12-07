package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Paired devices over the relay are scoped clients: they see what sharing gives the
// person's own devices, and nothing else. These drive the API's side of that with a
// stream standing in for the link; remotesharing_test.go in the daemon drives it
// end to end through a relay.

// pins is a fake of the paired devices a peer: entry can name.
type pins struct {
	mu sync.Mutex
	by map[string]SharingPeer
}

func (p *pins) set(name string, peer SharingPeer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.by == nil {
		p.by = map[string]SharingPeer{}
	}
	p.by[name] = peer
}

func (p *pins) lookup(name string) (SharingPeer, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.by[name], nil
}

// ownDevice is a pin this device's person lets drive sessions here.
func ownDevice(key string) SharingPeer {
	return SharingPeer{Found: true, Live: true, Own: true, Key: key, Remote: []string{grantObserve, grantPrompt}}
}

func newRemoteSharingHarness(t *testing.T) (*sharingHarness, *pins) {
	t.Helper()
	p := &pins{}
	h := newSharingHarness(t)
	h.srv.cfg.SharingPeer = p.lookup
	return h, p
}

// device is a paired device's client, connected as the link would serve it.
type device struct {
	*escalationFrames
	t *testing.T
}

// device is one of the person's own devices; stranger is one not marked so.
func (h *sharingHarness) device(peer, key string, grants ...string) *device {
	h.t.Helper()
	return h.remoteClient(RemoteClient{Peer: peer, Key: key, Own: true, Grants: grants})
}

func (h *sharingHarness) stranger(peer, key string, grants ...string) *device {
	h.t.Helper()
	return h.remoteClient(RemoteClient{Peer: peer, Key: key, Grants: grants})
}

func (h *sharingHarness) remoteClient(rc RemoteClient) *device {
	h.t.Helper()
	f := &escalationFrames{in: make(chan []byte, 4), out: make(chan []byte, 256), done: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		h.srv.ServeRemote(f, rc)
		close(done)
	}()
	h.t.Cleanup(func() { f.Close(); <-done })
	d := &device{f, h.t}
	if got := d.request(h.t, "daemon.hello", HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: "omni-cli"}}); got["error"] != nil {
		h.t.Fatalf("hello: %s", got["error"])
	}
	return d
}

// call makes a call and returns its result, or fails the test.
func (d *device) call(method string, params, out any) {
	d.t.Helper()
	got := d.request(d.t, method, params)
	if got["error"] != nil {
		d.t.Fatalf("%s: %s", method, got["error"])
	}
	if out != nil {
		if err := json.Unmarshal(got["result"], out); err != nil {
			d.t.Fatal(err)
		}
	}
}

// listed is the sessions the device's session.list gives it.
func (d *device) listed() []event.SessionID {
	d.t.Helper()
	var out ListSessionsResult
	d.call("session.list", ListSessionsParams{}, &out)
	var ids []event.SessionID
	for _, s := range out.Sessions {
		ids = append(ids, s.ID)
	}
	return ids
}

// storedSharing is a project's sharing list as its settings hold it.
func (h *sharingHarness) storedSharing(id event.ProjectID) []event.SharingEntry {
	h.t.Helper()
	p, err := h.srv.cfg.Projects.GetProject(id)
	if err != nil {
		h.t.Fatal(err)
	}
	ps, err := config.ParseProjectSettings(p.Settings)
	if err != nil {
		h.t.Fatal(err)
	}
	return ps.Sharing()
}

func (h *sharingHarness) setSharing(id event.ProjectID, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	return h.admin.Call(ctx, "project.config.set", ProjectConfigSetParams{
		ProjectConfigRef: ProjectConfigRef{ProjectID: id}, Key: "sharing", Value: value, Confirm: true,
	}, nil)
}

// A peer: entry names a device by this device's name for it, and is bound to the
// key that device was pinned with when the entry was written. A device paired again
// under that name has another key, and gets nothing from the entry until the owner
// takes it out and adds it again.
func TestPeerSharingIsBoundToThePinnedKey(t *testing.T) {
	h, p := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	p.set("phone", ownDevice("SHA256:first"))

	if err := h.setSharing(s.ProjectID, `[{audience="peer:phone",level="view"}]`); err != nil {
		t.Fatal(err)
	}
	if got := h.storedSharing(s.ProjectID); len(got) != 1 || got[0].Key != "SHA256:first" {
		t.Fatalf("stored %+v", got)
	}
	if got := h.device("phone", "SHA256:first", grantObserve).listed(); !slices.Equal(got, []event.SessionID{s.ID}) {
		t.Fatalf("the device the entry names: %v", got)
	}

	// The phone is paired again: same name, new key.
	p.set("phone", ownDevice("SHA256:second"))
	again := h.device("phone", "SHA256:second", grantObserve)
	if got := again.listed(); len(got) != 0 {
		t.Fatalf("a device paired again under the name inherited the entry: %v", got)
	}
	var refusal Error
	if json.Unmarshal(again.request(t, "session.get", SessionRef{SessionID: s.ID})["error"], &refusal) != nil || refusal.Data.Code != CodeNotPermitted {
		t.Fatalf("get: %+v", refusal)
	}
	// Writing the list again, as a client that read it without keys would, keeps the
	// entry on the old key: it is not bound anew.
	if err := h.setSharing(s.ProjectID, `[{audience="peer:phone",level="view"}]`); err != nil {
		t.Fatal(err)
	}
	if got := h.storedSharing(s.ProjectID); got[0].Key != "SHA256:first" {
		t.Fatalf("rebound by writing the same list: %+v", got)
	}
	// Raising it is refused, and says what to do.
	err := h.setSharing(s.ProjectID, `[{audience="peer:phone",level="chat"}]`)
	if err == nil || !strings.Contains(err.Error(), "no longer paired under that name") {
		t.Fatalf("raise on a stale entry: %v", err)
	}
	// A key a client sends is never taken.
	if err := h.setSharing(s.ProjectID, `[]`); err != nil {
		t.Fatal(err)
	}
	if err := h.setSharing(s.ProjectID, `[{audience="peer:phone",level="view",key="SHA256:chosen"}]`); err != nil {
		t.Fatal(err)
	}
	if got := h.storedSharing(s.ProjectID); len(got) != 1 || got[0].Key != "SHA256:second" {
		t.Fatalf("stored %+v", got)
	}
	if got := h.device("phone", "SHA256:second", grantObserve).listed(); !slices.Equal(got, []event.SessionID{s.ID}) {
		t.Fatalf("after adding it again: %v", got)
	}
	if got := h.device("phone", "SHA256:first", grantObserve).listed(); len(got) != 0 {
		t.Fatalf("the old key still sees: %v", got)
	}
	if got := h.device("phone", "SHA256:chosen", grantObserve).listed(); len(got) != 0 {
		t.Fatalf("the key the client chose sees: %v", got)
	}

	// A session's own list is bound the same way.
	other := h.session(owner, "other")
	override(t, owner, other.ID, "o1", event.SharingEntry{Audience: "peer:phone", Level: "view"})
	if got := h.device("phone", "SHA256:second", grantObserve).listed(); !slices.Contains(got, other.ID) {
		t.Fatalf("override: %v", got)
	}
	p.set("phone", ownDevice("SHA256:third"))
	if got := h.device("phone", "SHA256:third", grantObserve).listed(); slices.Contains(got, other.ID) {
		t.Fatalf("override followed the name: %v", got)
	}
}

// Sharing with another person's peer stays off: a paired device this device's
// person doesn't drive sessions from may be someone else's, and naming it is refused
// with words that say so. Unknown and revoked names are refused too.
func TestSharingWithAnotherPersonsPeerIsRefused(t *testing.T) {
	h, p := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	// Allowed remote control, even, but not marked as the person's own.
	p.set("alice-laptop", SharingPeer{Found: true, Live: true, Key: "SHA256:alice", Remote: []string{grantObserve}})
	p.set("old-phone", SharingPeer{Found: true, Live: false, Key: "SHA256:old", Remote: []string{grantObserve}})

	for name, want := range map[string]string{
		"alice-laptop": "another person's",
		"old-phone":    "revoked or has run out",
		"nobody":       "no paired device has that name",
	} {
		err := h.setSharing(s.ProjectID, `[{audience="peer:`+name+`",level="view"}]`)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("peer:%s: %v", name, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		err = owner.Call(ctx, "session.sharing", SessionSharingParams{SessionID: s.ID, Entries: []event.SharingEntry{{Audience: "peer:" + name, Level: "view"}}, Confirm: true, ClientMsgID: "o-" + name}, nil)
		cancel()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("session peer:%s: %v", name, err)
		}
	}
	if got := h.storedSharing(s.ProjectID); len(got) != 0 {
		t.Fatalf("stored %+v", got)
	}
}

// A device whose pin allows everything a device can be allowed, with nothing shared
// with it, sees nothing: not a session, not a project, not that either exists. Every
// method in the table is called with real ids, and no reply names them.
func TestADeviceWithNothingSharedSeesNothing(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "secret-work")
	project := rpc[ProjectResult](t, owner, "project.get", ProjectRef{ProjectID: s.ProjectID}).Project
	// Something is shared, with someone else.
	r := h.enroll(owner, "reviewer")
	h.shareProject(s.ProjectID, entry(r.Name, "control"))

	d := h.device("phone", "SHA256:phone", RemoteGrantable...)
	leaks := []string{string(s.ID), string(s.ProjectID), project.Name, "secret-work"}
	// daemon.methods names methods, which every daemon of this build has: nothing of
	// the person's.
	allowedEmpty := map[string]bool{"session.list": true, "daemon.watch": true, "daemon.methods": true}
	for name, m := range methodTable {
		if m.beforeHello {
			continue
		}
		got := d.request(t, name, map[string]any{"sessionId": s.ID, "projectId": s.ProjectID, "parent": s.ID, "address": s.Address, "id": s.ID})
		raw, _ := json.Marshal(got)
		for _, leak := range leaks {
			if leak != "" && strings.Contains(string(raw), leak) {
				t.Errorf("%s told the device %q: %s", name, leak, raw)
			}
		}
		if got["error"] == nil && !allowedEmpty[name] {
			t.Errorf("%s answered a device nothing is shared with: %s", name, raw)
		}
	}
	if got := d.listed(); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

// The owner sees who follows each session through sharing, on session.get, the
// list and the roster: named clients and paired devices, each once. Shared clients
// aren't told who else is watching. A watcher goes when it stops following.
func TestTheOwnerSeesWhoIsWatching(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	r := h.enroll(owner, "reviewer")
	h.shareProject(s.ProjectID, entry(r.Name, "view"), event.SharingEntry{Audience: "my-devices", Level: "view"})
	watch := rpc[WatchResult](t, owner, "daemon.watch", Empty{})
	if len(watch.Sessions) != 1 || len(watch.Sessions[0].Watchers) != 0 {
		t.Fatalf("%+v", watch.Sessions)
	}
	watchers := func() []Watcher {
		return rpc[SessionResult](t, owner, "session.get", SessionRef{SessionID: s.ID}).Session.Watchers
	}

	named := h.shared(r)
	rpc[SubscribeResult](t, named, "session.subscribe", SubscribeParams{SessionID: s.ID})
	d := h.device("phone", "SHA256:phone", grantObserve)
	var sub SubscribeResult
	d.call("session.subscribe", SubscribeParams{SessionID: s.ID}, &sub)
	// The same device following twice is one watcher.
	d.call("session.subscribe", SubscribeParams{SessionID: s.ID}, nil)

	want := []Watcher{{Kind: WatcherClient, Name: "reviewer"}, {Kind: WatcherDevice, Name: "phone"}}
	if got := watchers(); !slices.Equal(got, want) {
		t.Fatalf("watchers %+v", got)
	}
	listed := rpc[ListSessionsResult](t, owner, "session.list", ListSessionsParams{})
	if len(listed.Sessions) != 1 || !slices.Equal(listed.Sessions[0].Watchers, want) {
		t.Fatalf("list %+v", listed.Sessions)
	}
	// The roster tells the owner as it changes.
	waitFor(t, func() bool {
		for {
			select {
			case n := <-owner.Notifications():
				if n.Method != NotifyRosterSession {
					continue
				}
				var p WatchSessionParams
				if json.Unmarshal(n.Params, &p) == nil && slices.Equal(p.Session.Watchers, want) {
					return true
				}
			default:
				return false
			}
		}
	})
	// Neither shared client is told.
	if got := rpc[SessionResult](t, named, "session.get", SessionRef{SessionID: s.ID}).Session.Watchers; got != nil {
		t.Fatalf("a named client saw %+v", got)
	}
	var shown SessionResult
	d.call("session.get", SessionRef{SessionID: s.ID}, &shown)
	if shown.Session.Watchers != nil || sub.SessionState.Session.Watchers != nil {
		t.Fatalf("a device saw %+v %+v", shown.Session.Watchers, sub.SessionState.Session.Watchers)
	}

	// One subscription going leaves the device watching through the other; the device
	// going takes it off.
	d.call("session.unsubscribe", UnsubscribeParams{SubscriptionID: sub.SubscriptionID}, nil)
	if got := watchers(); !slices.Equal(got, want) {
		t.Fatalf("after one unsubscribe %+v", got)
	}
	d.Close()
	waitFor(t, func() bool { return slices.Equal(watchers(), want[:1]) })
	named.Close()
	waitFor(t, func() bool { return len(watchers()) == 0 })
}
