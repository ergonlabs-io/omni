package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/policy"
)

func escalation(id, text string) inbox.Envelope {
	return inbox.New(id, text, inbox.Metadata{Type: inbox.Escalate, Topic: "decision", Refs: []string{"https://example.test/context"}, Urgent: true})
}
func nextEscalations(t *testing.T, c *Client) WatchEscalationsParams {
	t.Helper()
	for {
		note := nextNote(t, c)
		if note.Method != NotifyRosterEscalations {
			continue
		}
		var p WatchEscalationsParams
		if err := json.Unmarshal(note.Params, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
}
func TestLocalEscalationIsPersonNotification(t *testing.T) {
	_, h, parent, child := family(t, func(s *Server) {
		s.grantsFor = func(info ClientInfo) []string {
			if info.Name == "observer" {
				return []string{grantObserve}
			}
			return []string{grantAll}
		}
	})
	a, b := h.client("desktop"), h.client("cli")
	watch(t, a)
	watch(t, b)
	env := escalation("local-escalation", "Need your decision\x1b[2J\u200b")
	posted, err := child.Mail.Post(context.Background(), "person", env)
	if err != nil {
		t.Fatal(err)
	}
	if !posted.Escalation || posted.To != "person" || posted.Remote || posted.Queued {
		t.Fatalf("posted: %+v", posted)
	}
	first := nextEscalations(t, a).Escalations
	if len(first) != 1 || first[0].Text != "Need your decision" || !first[0].Urgent || first[0].From != string(child.Meta.ID) {
		t.Fatalf("items: %+v", first)
	}
	if got := nextEscalations(t, b).Escalations; !reflect.DeepEqual(first, got) {
		t.Fatalf("second watcher: %+v", got)
	}
	if got := rpc[ListEscalationsResult](t, a, "escalations.list", Empty{}).Escalations; !reflect.DeepEqual(first, got) {
		t.Fatalf("list: %+v", got)
	}
	snapshot := watch(t, h.client("later"))
	if !reflect.DeepEqual(first, snapshot.Escalations) {
		t.Fatalf("snapshot: %+v", snapshot.Escalations)
	}
	if len(peerMessages(t, parent)) != 0 || len(peerMessages(t, child)) != 0 {
		t.Fatal("escalation reached a session")
	}
	observer := h.client("observer")
	refused(t, observer, "escalations.dismiss", DismissEscalationParams{ID: first[0].ID}, CodeNotPermitted)
	if got := rpc[ListEscalationsResult](t, observer, "escalations.list", Empty{}); len(got.Escalations) != 1 {
		t.Fatal("ungranted dismissal changed notifications")
	}
	// Retries, including a retry after dismissal, cannot recreate an item.
	if _, err := child.Mail.Post(context.Background(), "person", env); err != nil {
		t.Fatal(err)
	}
	rpc[Empty](t, a, "escalations.dismiss", DismissEscalationParams{ID: first[0].ID})
	if len(nextEscalations(t, a).Escalations) != 0 {
		t.Fatal("dismiss did not reach watcher")
	}
	if len(nextEscalations(t, b).Escalations) != 0 {
		t.Fatal("dismiss did not reach second watcher")
	}
	if _, err := child.Mail.Post(context.Background(), "person", env); err != nil {
		t.Fatal(err)
	}
	if got := rpc[ListEscalationsResult](t, a, "escalations.list", Empty{}).Escalations; len(got) != 0 {
		t.Fatalf("retry resurrected: %+v", got)
	}
}
func TestEscalationBoundsAndExpiry(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var store escalationStore
	for i := 0; i < escalationLimit+2; i++ {
		if _, err := store.put(now, "sender", "sender", "", escalation(fmt.Sprint(i), "decision")); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.list(); len(got) != escalationLimit || got[0].MessageID != "2" {
		t.Fatalf("count/eviction: %+v", got)
	}
	if changed, err := store.put(now, "sender", "sender", "", escalation("0", "decision")); changed || err != nil {
		t.Fatalf("evicted retry: %v %v", changed, err)
	}
	if _, err := store.put(now, "sender", "sender", "", escalation("2", "different")); err == nil {
		t.Fatal("conflicting retry admitted")
	}
	if err := escalation("too-long", strings.Repeat("x", inbox.MaxEscalationText+1)).Validate(); err == nil {
		t.Fatal("unbounded text")
	}
	if err := escalation("at-limit", strings.Repeat("x", inbox.MaxEscalationText)).Validate(); err != nil {
		t.Fatal(err)
	}
	if store.expire(now.Add(escalationTTL - time.Nanosecond)) {
		t.Fatal("expired early")
	}
	if !store.expire(now.Add(escalationTTL)) || len(store.list()) != 0 || len(store.seen) != 0 {
		t.Fatal("expiry retained data")
	}
	for i := 0; i < escalationSeenLimit; i++ {
		if _, err := store.put(now, "sender", "sender", "", escalation(fmt.Sprint(i), "decision")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.put(now, "sender", "sender", "", escalation("overflow", "decision")); err == nil {
		t.Fatal("retry bookkeeping unbounded")
	}
}
func TestEscalationExpiryReachesWatchAndList(t *testing.T) {
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	_, h, _, child := family(t, func(s *Server) {
		s.now = func() time.Time { return time.Unix(0, clock.Load()) }
		s.roster.every = time.Millisecond
	})
	c := h.client("owner")
	watch(t, c)
	if _, err := child.Mail.Post(context.Background(), "person", escalation("expiry", "choose")); err != nil {
		t.Fatal(err)
	}
	item := nextEscalations(t, c).Escalations[0]
	expires, err := time.Parse(time.RFC3339Nano, item.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, item.CreatedAt); err != nil {
		t.Fatal(err)
	}
	// The roster's timer must expire the item even when no API request runs.
	clock.Store(expires.UnixNano())
	if len(nextEscalations(t, c).Escalations) != 0 {
		t.Fatal("watch retained expired item")
	}
	if len(rpc[ListEscalationsResult](t, c, "escalations.list", Empty{}).Escalations) != 0 {
		t.Fatal("list retained expired item")
	}
}

type olderEscalationPeer struct{ artifactRemote }

func (*olderEscalationPeer) MessageVersion(string) (int, error) { return 3, nil }
func TestOlderPeerCannotReceiveEscalation(t *testing.T) {
	remote := &olderEscalationPeer{}
	_, _, _, child := family(t, func(s *Server) { s.cfg.Remote = remote })
	_, err := child.Mail.Post(context.Background(), "old-device/person", escalation("old", "decision"))
	if err == nil || !strings.Contains(err.Error(), "cannot receive an escalation") || !strings.Contains(err.Error(), "version 3") {
		t.Fatalf("sender heard: %v", err)
	}
	if len(remote.messages()) != 0 {
		t.Fatal("sent to an older peer")
	}
}
func TestInboundEscalationChecksPolicyAndSanitizes(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Policy = func(_ context.Context, meta event.SessionMeta, _ []event.Entry) (policy.Engine, error) {
			if meta.ID != "" || len(meta.Folders) != 0 {
				t.Error("inbound escalation used a session's policy")
			}
			rules, err := policy.ParseList("owner", []string{"peer allowed escalate:decision allow"})
			return policy.New(policy.Layers{User: rules}), err
		}
	}
	h.start()
	env := escalation("remote", "Please\u200b choose\x1b[2J")
	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "sender"}, To: inbox.RemoteSession{Session: "person"}, Envelope: env}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.TakeRemote(context.Background(), RemoteInbound{Peer: "denied", PeerKey: "key-denied", Body: body}); err == nil {
		t.Fatal("ungranted peer admitted")
	}
	if _, err := h.srv.TakeRemote(context.Background(), RemoteInbound{Peer: "allowed", PeerKey: "key-allowed", Body: body}); err != nil {
		t.Fatal(err)
	}
	items := rpc[ListEscalationsResult](t, h.client("owner"), "escalations.list", Empty{}).Escalations
	if len(items) != 1 || items[0].Text != "Please choose" || items[0].From != "allowed/sender" {
		t.Fatalf("items: %+v", items)
	}
}

// Frames exercise ServeRemote's real grant filtering and RPC handling without
// pretending a local socket client is remote or accessing any actual device.
type escalationFrames struct {
	in, out chan []byte
	done    chan struct{}
	once    sync.Once
}

func (f *escalationFrames) Receive() ([]byte, error) {
	select {
	case b := <-f.in:
		return b, nil
	case <-f.done:
		return nil, io.EOF
	}
}
func (f *escalationFrames) Send(b []byte, _ time.Time) error {
	select {
	case f.out <- b:
		return nil
	case <-f.done:
		return io.EOF
	}
}
func (f *escalationFrames) Close() error { f.once.Do(func() { close(f.done) }); return nil }
func (f *escalationFrames) request(t *testing.T, method string, p any) map[string]json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": p})
	if err != nil {
		t.Fatal(err)
	}
	f.in <- b
	for {
		select {
		case raw := <-f.out:
			var out map[string]json.RawMessage
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			if _, ok := out["id"]; ok {
				return out
			}
		case <-time.After(testTimeout):
			t.Fatal("remote reply timed out")
			return nil
		}
	}
}
func TestObserveOnlyRemoteClientCanSeeButCannotDismissEscalation(t *testing.T) {
	_, h, _, child := family(t)
	if _, err := child.Mail.Post(context.Background(), "person", escalation("observe", "choose")); err != nil {
		t.Fatal(err)
	}
	f := &escalationFrames{in: make(chan []byte, 4), out: make(chan []byte, 16), done: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		h.srv.ServeRemote(f, RemoteClient{Peer: "phone", Key: "phone-key", Grants: []string{grantObserve, grantEscalationDismiss}})
		close(done)
	}()
	t.Cleanup(func() { f.Close(); <-done })
	if got := f.request(t, "daemon.hello", HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: "phone"}}); got["error"] != nil {
		t.Fatalf("hello: %s", got["error"])
	}
	listed := f.request(t, "escalations.list", Empty{})
	var list ListEscalationsResult
	if err := json.Unmarshal(listed["result"], &list); err != nil || len(list.Escalations) != 1 {
		t.Fatalf("list: %s %v", listed, err)
	}
	watched := f.request(t, "daemon.watch", Empty{})
	var snapshot WatchResult
	if err := json.Unmarshal(watched["result"], &snapshot); err != nil || len(snapshot.Escalations) != 1 {
		t.Fatalf("watch: %s %v", watched, err)
	}
	denied := f.request(t, "escalations.dismiss", DismissEscalationParams{ID: list.Escalations[0].ID})
	var rpcErr Error
	if err := json.Unmarshal(denied["error"], &rpcErr); err != nil || rpcErr.Data.Code != CodeNotPermitted {
		t.Fatalf("dismiss: %s %v", denied, err)
	}
	if slices.Contains(RemoteGrantable, grantEscalationDismiss) {
		t.Fatal("remote device can grant itself dismissal")
	}
	owner := h.client("owner")
	rpc[Empty](t, owner, "escalations.dismiss", DismissEscalationParams{ID: list.Escalations[0].ID})
	if got := rpc[ListEscalationsResult](t, owner, "escalations.list", Empty{}); len(got.Escalations) != 0 {
		t.Fatalf("dismiss: %+v", got)
	}
}
