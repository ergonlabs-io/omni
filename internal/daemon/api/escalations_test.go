package api

import (
	"context"
	"encoding/json"
	"errors"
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
	first := nextEscalations(t, a).Added
	if len(first) != 1 || first[0].Text != "Need your decision" || !first[0].Urgent || first[0].From != string(child.Meta.ID) || first[0].Tainted {
		t.Fatalf("items: %+v", first)
	}
	if got := nextEscalations(t, b).Added; !reflect.DeepEqual(first, got) {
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
	if got := nextEscalations(t, a); len(got.Added) != 0 || !slices.Equal(got.Removed, []string{first[0].ID}) {
		t.Fatalf("dismiss did not reach watcher: %+v", got)
	}
	if got := nextEscalations(t, b); !slices.Equal(got.Removed, []string{first[0].ID}) {
		t.Fatalf("dismiss did not reach second watcher: %+v", got)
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
	put := func(sender, id, text string) (escalationChange, error) {
		return store.put(now, sender, sender, sender, "", false, escalation(id, text))
	}
	// Enough senders, each at its own cap, to fill the store; then one more.
	senders := escalationLimit/escalationPerSender + 1
	for s := 0; s < senders; s++ {
		for i := 0; i < escalationPerSender; i++ {
			if _, err := put(fmt.Sprint("sender", s), fmt.Sprint(i), "decision"); err != nil {
				t.Fatal(s, i, err)
			}
		}
	}
	if got := store.list(); len(got) != escalationLimit {
		t.Fatalf("count: %d", len(got))
	}
	// Each newcomer took the oldest item of whoever held the most, so the full
	// senders gave way in turn and the newcomer kept all it sent.
	for s := 0; s < senders-1; s++ {
		if got := store.held(fmt.Sprint("sender", s)); got != escalationPerSender-2 {
			t.Fatalf("sender%d holds %d", s, got)
		}
	}
	if got := store.held(fmt.Sprint("sender", senders-1)); got != escalationPerSender {
		t.Fatalf("newcomer holds %d", got)
	}
	if c, err := put("sender0", "0", "decision"); len(c.added) != 0 || err != nil {
		t.Fatalf("evicted retry: %+v %v", c, err)
	}
	if _, err := put("sender1", "2", "different"); !errors.Is(err, errEscalationConflict) {
		t.Fatalf("conflicting retry admitted: %v", err)
	}
	if err := escalation("too-long", strings.Repeat("x", inbox.MaxEscalationText+1)).Validate(); err == nil {
		t.Fatal("unbounded text")
	}
	if err := escalation("at-limit", strings.Repeat("x", inbox.MaxEscalationText)).Validate(); err != nil {
		t.Fatal(err)
	}
	if c := store.expire(now.Add(escalationTTL - time.Nanosecond)); !c.empty() {
		t.Fatal("expired early")
	}
	if c := store.expire(now.Add(escalationTTL)); len(c.removed) != escalationLimit || len(store.list()) != 0 || len(store.seen) != 0 || len(store.seenBy) != 0 {
		t.Fatal("expiry retained data")
	}
}

// One sender, local or a paired device, can neither push out another's items nor
// fill the retry store for everyone.
func TestOneSenderCannotEvictOthersOrBlockEscalations(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var store escalationStore
	if _, err := store.put(now, "quiet", "quiet", "quiet", "", false, escalation("keep", "decision")); err != nil {
		t.Fatal(err)
	}
	var refused error
	for i := 0; i < escalationLimit && refused == nil; i++ {
		_, refused = store.put(now, "loud", "loud", "loud", "", false, escalation(fmt.Sprint(i), "decision"))
	}
	if !errors.Is(refused, errEscalationTooMany) || store.held("loud") != escalationPerSender {
		t.Fatalf("loud sender: %v, holds %d", refused, store.held("loud"))
	}
	if !slices.ContainsFunc(store.list(), func(e Escalation) bool { return e.MessageID == "keep" }) {
		t.Fatal("one sender evicted another's escalation")
	}
	// Dismissing everything it sent doesn't let it fill the retry store.
	refused = nil
	for i := escalationPerSender; refused == nil; i++ {
		for _, e := range store.list() {
			if e.From == "loud" {
				store.dismiss(e.ID)
			}
		}
		_, refused = store.put(now, "loud", "loud", "loud", "", false, escalation(fmt.Sprint(i), "decision"))
	}
	if !errors.Is(refused, errEscalationTooMany) || store.seenBy["loud"] != escalationSeenPerSender {
		t.Fatalf("loud sender's retry records: %v, %d", refused, store.seenBy["loud"])
	}
	if _, err := store.put(now, "other", "other", "other", "", false, escalation("x", "decision")); err != nil {
		t.Fatalf("one sender blocked another: %v", err)
	}
	// With the whole retry store full of many senders' records, a new sender still
	// gets in, at the cost of the heaviest sender's oldest record.
	var full escalationStore
	for i := 0; len(full.seen) < escalationSeenLimit; i++ {
		sender := fmt.Sprint("s", i/escalationSeenPerSender)
		if _, err := full.put(now.Add(time.Duration(i)), sender, sender, sender, "", false, escalation(fmt.Sprint(i), "decision")); err != nil {
			t.Fatal(i, err)
		}
		full.items = nil // as if dismissed
	}
	if _, err := full.put(now, "newcomer", "newcomer", "newcomer", "", false, escalation("n", "decision")); err != nil {
		t.Fatalf("full retry store blocked a new sender: %v", err)
	}
	if len(full.seen) != escalationSeenLimit || full.seenBy["s0"] != escalationSeenPerSender-1 {
		t.Fatalf("made room wrongly: %d records, s0 has %d", len(full.seen), full.seenBy["s0"])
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
	item := nextEscalations(t, c).Added[0]
	expires, err := time.Parse(time.RFC3339Nano, item.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, item.CreatedAt); err != nil {
		t.Fatal(err)
	}
	// The roster's timer must expire the item even when no API request runs.
	clock.Store(expires.UnixNano())
	if got := nextEscalations(t, c); !slices.Equal(got.Removed, []string{item.ID}) {
		t.Fatalf("watch retained expired item: %+v", got)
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
	// notes are the notifications that came while waiting for a reply.
	notes [][]byte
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

// drain is every notification sent so far, those met while waiting for replies
// first, and takes them.
func (f *escalationFrames) drain() [][]byte {
	for {
		select {
		case raw := <-f.out:
			f.notes = append(f.notes, raw)
		default:
			out := f.notes
			f.notes = nil
			return out
		}
	}
}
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
			f.notes = append(f.notes, raw)
		case <-time.After(testTimeout):
			t.Fatal("remote reply timed out")
			return nil
		}
	}
}

// A paired device is a scoped client: escalations aren't a session it is shared, and
// their sender and text come from sessions it may not see, so it gets none, by list
// or by watch, and can't dismiss one. They stay the local owner's.
func TestRemoteClientsGetNoEscalations(t *testing.T) {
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
	var rpcErr Error
	if listed := f.request(t, "escalations.list", Empty{}); json.Unmarshal(listed["error"], &rpcErr) != nil || rpcErr.Data.Code != CodeNotPermitted {
		t.Fatalf("list: %s", listed)
	}
	watched := f.request(t, "daemon.watch", Empty{})
	var snapshot WatchResult
	if err := json.Unmarshal(watched["result"], &snapshot); err != nil || len(snapshot.Escalations) != 0 || len(snapshot.Sessions) != 0 {
		t.Fatalf("watch: %s %v", watched, err)
	}
	owner := h.client("owner")
	list := rpc[ListEscalationsResult](t, owner, "escalations.list", Empty{})
	if len(list.Escalations) != 1 {
		t.Fatalf("%+v", list)
	}
	denied := f.request(t, "escalations.dismiss", DismissEscalationParams{ID: list.Escalations[0].ID})
	if err := json.Unmarshal(denied["error"], &rpcErr); err != nil || rpcErr.Data.Code != CodeNotPermitted {
		t.Fatalf("dismiss: %s %v", denied, err)
	}
	if slices.Contains(RemoteGrantable, grantEscalationDismiss) {
		t.Fatal("remote device can grant itself dismissal")
	}
	rpc[Empty](t, owner, "escalations.dismiss", DismissEscalationParams{ID: list.Escalations[0].ID})
	if got := rpc[ListEscalationsResult](t, owner, "escalations.list", Empty{}); len(got.Escalations) != 0 {
		t.Fatalf("dismiss: %+v", got)
	}
}

// The person can tell a sender that had taken in untrusted content from one that
// hadn't. A paired device's words always count as untrusted, as its other mail does.
func TestEscalationCarriesItsSendersTaint(t *testing.T) {
	_, h, parent, child := family(t)
	c := h.client("owner")
	if _, err := child.Mail.Post(context.Background(), "person", escalation("clean", "choose")); err != nil {
		t.Fatal(err)
	}
	taint(t, h, parent.Meta.ID)
	if _, err := parent.Mail.Post(context.Background(), "person", escalation("dirty", "choose")); err != nil {
		t.Fatal(err)
	}
	tainted := map[string]bool{}
	for _, e := range rpc[ListEscalationsResult](t, c, "escalations.list", Empty{}).Escalations {
		tainted[e.MessageID] = e.Tainted
	}
	if !reflect.DeepEqual(tainted, map[string]bool{"clean": false, "dirty": true}) {
		t.Fatalf("taint: %v", tainted)
	}
}

func remoteEscalation(t *testing.T, id string, tainted bool) []byte {
	t.Helper()
	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "sender"}, To: inbox.RemoteSession{Session: "person"}, SenderTainted: tainted, Envelope: escalation(id, "choose")}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func allowingEscalations(t *testing.T, rule string) *harness {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Policy = func(context.Context, event.SessionMeta, []event.Entry) (policy.Engine, error) {
			rules, err := policy.ParseList("owner", []string{rule})
			return policy.New(policy.Layers{User: rules}), err
		}
	}
	h.start()
	return h
}

// A paired device past its share is refused for good, so its relay doesn't retry
// forever, and another device still gets through.
func TestRemoteSenderPastItsShareIsRefusedNotRetried(t *testing.T) {
	h := allowingEscalations(t, "peer device:* escalate allow")
	ctx := context.Background()
	for i := 0; i < escalationPerSender; i++ {
		if _, err := h.srv.TakeRemote(ctx, RemoteInbound{Peer: "loud", PeerKey: "key-loud", Body: remoteEscalation(t, fmt.Sprint(i), false)}); err != nil {
			t.Fatal(i, err)
		}
	}
	_, err := h.srv.TakeRemote(ctx, RemoteInbound{Peer: "loud", PeerKey: "key-loud", Body: remoteEscalation(t, "over", false)})
	var refusal *RemoteRefusal
	if !errors.As(err, &refusal) || refusal.Reason != RemoteTooMany {
		t.Fatalf("over its share: %v", err)
	}
	if _, err := h.srv.TakeRemote(ctx, RemoteInbound{Peer: "quiet", PeerKey: "key-quiet", Body: remoteEscalation(t, "0", false)}); err != nil {
		t.Fatalf("another device: %v", err)
	}
	for _, e := range rpc[ListEscalationsResult](t, h.client("owner"), "escalations.list", Empty{}).Escalations {
		if !e.Tainted {
			t.Fatalf("a paired device's escalation is clean: %+v", e)
		}
	}
}

// A local sender past its share hears why, and that sending again won't help.
func TestLocalSenderPastItsShareIsRefused(t *testing.T) {
	_, _, _, child := family(t)
	var err error
	for i := 0; i <= escalationPerSender && err == nil; i++ {
		_, err = child.Mail.Post(context.Background(), "person", escalation(fmt.Sprint(i), "choose"))
	}
	if !errors.Is(err, errEscalationTooMany) || !strings.Contains(err.Error(), "dismiss") {
		t.Fatalf("over its share: %v", err)
	}
}

// A pin named "person" from before the name was reserved can't be told apart from
// this device's person by a rule, so it gets nothing in and nothing out.
func TestAPairingNamedPersonGetsNoEscalation(t *testing.T) {
	h := allowingEscalations(t, "peer person escalate allow")
	_, err := h.srv.TakeRemote(context.Background(), RemoteInbound{Peer: "person", PeerKey: "key-person", Body: remoteEscalation(t, "x", false)})
	var refusal *RemoteRefusal
	if !errors.As(err, &refusal) || refusal.Reason != RemotePolicy || !strings.Contains(refusal.Detail, "reserved") {
		t.Fatalf("from a pin named person: %v", err)
	}
	if _, err := h.srv.routePerson("person/person"); err == nil {
		t.Fatal("routed to a pin named person")
	}
}
