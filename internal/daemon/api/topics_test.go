package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
)

func subscribeEnvelope(id string, paths ...string) inbox.Envelope {
	return inbox.New(id, "", inbox.Metadata{Type: inbox.Subscribe, Topic: "contract", Paths: paths})
}
func topicMessages(t *testing.T, s NativeSession) []inbox.Envelope {
	t.Helper()
	var out []inbox.Envelope
	for _, m := range peerMessages(t, s) {
		if m.Type == string(inbox.Notify) {
			var env inbox.Envelope
			if err := json.Unmarshal(m.Body, &env); err != nil {
				t.Fatal(err)
			}
			out = append(out, env)
		}
	}
	return out
}
func waitTopicMessages(t *testing.T, s NativeSession, n int) []inbox.Envelope {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := topicMessages(t, s); len(got) >= n {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("notifications = %+v, wanted %d", topicMessages(t, s), n)
	return nil
}

func TestLocalContractSubscriptionChangeNoticeAndStaleAnswer(t *testing.T) {
	h, _, producer, subscriber := artifactFamily(t)
	ctx := context.Background()
	seedContract(t, producer, subscriber)
	posted, err := subscriber.Mail.Post(ctx, "parent", subscribeEnvelope("subscribe", "orders.json", "../other", ".aws/credentials"))
	if err != nil || posted.Subscription == nil {
		t.Fatalf("subscribe: %+v %v", posted, err)
	}
	result := posted.Subscription
	if !slices.Equal(result.Paths, []string{"orders.json"}) || len(result.Dropped) != 2 || result.ExpiresAt.IsZero() {
		t.Fatalf("record: %+v", result)
	}
	// Drive the same log records that the scripted backend emits at turn completion.
	// Patch text is deliberately sensitive fake data; only path names may escape.
	turn := event.TurnID("orders-edit")
	for _, item := range []event.Item{
		{ID: "diff:orders-edit", TurnID: turn, Body: event.Diff{Changes: []event.FileChange{{Path: "orders.json", Patch: "FAKE PRIVATE FILE CONTENT", Change: event.ChangeModify}}}},
		{ID: "end:orders-edit", TurnID: turn, Body: event.Notice{Code: loop.NoticeTurnCompleted}},
	} {
		if _, err := producer.Log.Append(ctx, producer.Lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
	// Force due time through the store instead of a 30-second wall clock wait.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a, err := h.srv.cfg.ProjectArtifacts.Read(string(producer.Meta.ProjectID), answerKey(producer.Meta.ID, "contract", artifacts.ForLocal))
		if err == nil && a.Stale {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.srv.topics.flushAtForTest(t, time.Now().Add(time.Minute))
	got := waitTopicMessages(t, subscriber, 1)
	if got[0].Text() != "Contract paths changed: orders.json." || strings.Contains(got[0].Text(), "PRIVATE") {
		t.Fatal(got)
	}
	a, err := h.srv.cfg.ProjectArtifacts.Read(string(subscriber.Meta.ProjectID), "received/"+string(producer.Meta.ID)+"/contract")
	if err != nil || !a.Stale {
		t.Fatalf("subscriber answer: %+v %v", a, err)
	}
	listed := rpc[ListSubscriptionsResult](t, h.client("person"), "subscriptions.list", ListSubscriptionsParams{ProjectID: producer.Meta.ProjectID})
	if len(listed.Subscriptions) != 1 || listed.Subscriptions[0].Subscriber != string(subscriber.Meta.ID) {
		t.Fatalf("list: %+v", listed)
	}
}

// Make the collecting entry due without changing the server's clock while its
// worker is running. The real delivery still runs all daemon checks. Each claimed
// subscription is marked busy, so the service's own loop doesn't deliver it too.
func (svc *topicService) flushAtForTest(t *testing.T, now time.Time) {
	t.Helper()
	projects, err := svc.store.SubscriptionProjects()
	if err != nil {
		t.Fatal(err)
	}
	busy := func(key string) bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return svc.busy[key]
	}
	for _, p := range projects {
		var pending []artifacts.Notification
		deadline := time.Now().Add(5 * time.Second)
		for len(pending) == 0 && time.Now().Before(deadline) {
			for {
				got, _, err := svc.store.DueNotifications(context.Background(), p, now, busy)
				if err != nil {
					t.Fatal(err)
				}
				if len(got) == 0 {
					break
				}
				pending = append(pending, got...)
				// Deliver now, so the subscription's next entry (another sender's)
				// is claimed in order on the next round.
				for _, n := range got {
					svc.mu.Lock()
					svc.busy[n.Subscription] = true
					svc.mu.Unlock()
					svc.deliverOne(context.Background(), p, n)
					svc.mu.Lock()
					delete(svc.busy, n.Subscription)
					svc.mu.Unlock()
				}
			}
			if len(pending) == 0 {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
}

func TestTopicFanoutIsolatedGrantRefusalAndCoalescing(t *testing.T) {
	h, n, producer, first := artifactFamily(t)
	ctx := context.Background()
	second, _ := spawned(t, n, producer, "subscriber2")
	third, _ := spawned(t, n, producer, "subscriber3")
	t.Cleanup(func() { n.release(second.Meta.ID); n.release(third.Meta.ID) })
	// All recipients have the same relation name, so selectively revoke the third
	// subscriber's original subscribe grant through its own policy layer.
	rules := &ruleList{}
	rules.set("peer parent subscribe:contract allow", "peer child notify:contract allow")
	var denied atomic.Bool
	denyRules := &ruleList{}
	denyRules.set("peer parent subscribe:contract deny")
	h.srv.cfg.Policy = func(ctx context.Context, meta event.SessionMeta, entries []event.Entry) (policy.Engine, error) {
		if meta.ID == third.Meta.ID && denied.Load() {
			return denyRules.engine(ctx, meta, entries)
		}
		return rules.engine(ctx, meta, entries)
	}
	for i, sub := range []NativeSession{first, second, third} {
		if _, err := sub.Mail.Post(ctx, "parent", subscribeEnvelope(string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	// Switch the third's policy after it was admitted, proving delivery rechecks it.
	denied.Store(true)
	for i, text := range []string{"first summary", "second summary"} {
		if posted, err := producer.Mail.Post(ctx, string(first.Meta.ID), inbox.New(string(rune('x'+i)), text, inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil || !posted.Queued {
			t.Fatalf("notify: %+v %v", posted, err)
		}
	}
	h.srv.topics.flushAtForTest(t, time.Now().Add(time.Minute))
	for _, sub := range []NativeSession{first, second} {
		got := waitTopicMessages(t, sub, 1)
		if len(got) != 1 || got[0].Text() != "first summary\nsecond summary" {
			t.Fatalf("batch: %+v", got)
		}
	}
	if got := topicMessages(t, third); len(got) != 0 {
		t.Fatalf("refused recipient got mail: %+v", got)
	}
}

func TestRemoteTopicSubscriptionVersionOneAndIdentity(t *testing.T) {
	h, producer, _, _, rules := remoteFamilyRules(t)
	ctx := context.Background()
	remote := &artifactRemote{}
	h.srv.cfg.Remote = remote
	rules.set("peer broad subscribe:contract allow", "peer broad notify:contract allow")
	send := func(v int, env inbox.Envelope) (RemoteDelivered, error) {
		body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "questioner"}, To: inbox.RemoteSession{Session: string(producer.Meta.ID)}, Envelope: env}).MarshalAt(v)
		if err != nil {
			t.Fatal(err)
		}
		return h.srv.TakeRemote(ctx, RemoteInbound{Peer: "broad", PeerKey: "key-broad", Body: body})
	}
	result, err := send(1, subscribeEnvelope("old-subscribe"))
	if err != nil || result.Subscription == nil || len(result.Subscription.Paths) != 0 {
		t.Fatalf("v1 subscribe: %+v %v", result, err)
	}
	if _, err := producer.Mail.Post(ctx, "broad/questioner", inbox.New("changed", "orders changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil {
		t.Fatal(err)
	}
	h.srv.topics.flushAtForTest(t, time.Now().Add(time.Minute))
	messages := remote.messages()
	if len(messages) != 1 || messages[0].Envelope.Metadata.Type != inbox.Notify {
		t.Fatalf("remote fanout: %+v", messages)
	}
	// Unknown caller-selected subscriber fields fail strict wire decoding. From is
	// always attached to the authenticated peer, so it can never name a local S.
	raw, _ := (inbox.Remote{From: inbox.RemoteSession{Session: "victim"}, To: inbox.RemoteSession{Session: string(producer.Meta.ID)}, Envelope: subscribeEnvelope("forged")}).Marshal()
	raw = []byte(strings.Replace(string(raw), `"metadata":{`, `"metadata":{"subscriber":"local-victim",`, 1))
	if _, err := h.srv.TakeRemote(ctx, RemoteInbound{Peer: "broad", PeerKey: "key-broad", Body: raw}); err == nil {
		t.Fatal("peer selected another subscriber")
	}
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve} }
	refused(t, h.client("paired-person"), "subscriptions.list", ListSubscriptionsParams{ProjectID: producer.Meta.ProjectID}, CodeNotPermitted)
}

func TestSubscriptionRejectsUnreadablePathAndCancels(t *testing.T) {
	h, _, producer, subscriber := artifactFamily(t)
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "private.json")
	if err := os.WriteFile(outside, []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := subscriber.Mail.Post(ctx, "parent", subscribeEnvelope("paths", "orders.json", outside, "../../private.json"))
	if err != nil || len(result.Subscription.Dropped) != 2 {
		t.Fatalf("path filter: %+v %v", result, err)
	}
	cancel := subscribeEnvelope("cancel")
	cancel.Metadata.Cancel = true
	if posted, err := subscriber.Mail.Post(ctx, "parent", cancel); err != nil || !posted.Subscription.Cancelled {
		t.Fatalf("cancel: %+v %v", posted, err)
	}
	all, err := h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, string(producer.Meta.ProjectID), time.Now())
	if err != nil || len(all) != 0 {
		t.Fatalf("remaining: %+v %v", all, err)
	}
}

func TestTopicFanoutUsesIndependentDeliveryBudgets(t *testing.T) {
	h, n, producer, first := artifactFamily(t)
	ctx := context.Background()
	second, _ := spawned(t, n, producer, "budget-second")
	third, _ := spawned(t, n, producer, "budget-third")
	t.Cleanup(func() { n.release(second.Meta.ID); n.release(third.Meta.ID) })
	h.srv.cfg.NotificationWindow = 20 * time.Millisecond
	h.srv.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{ChannelDayMessages: 2}, nil }
	if _, err := third.Mail.Post(ctx, "parent", chat("extra", "prior progress")); err != nil {
		t.Fatal(err)
	}
	for i, sub := range []NativeSession{first, second, third} {
		if _, err := sub.Mail.Post(ctx, "parent", subscribeEnvelope(string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := producer.Mail.Post(ctx, string(first.Meta.ID), inbox.New("budget-notify", "changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil {
		t.Fatal(err)
	}
	waitTopicMessages(t, first, 1)
	waitTopicMessages(t, second, 1)
	deadline := time.Now().Add(5 * time.Second)
	for len(notices(t, third, event.NoticeBreakerTripped)) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(topicMessages(t, third)) != 0 || len(notices(t, third, event.NoticeBreakerTripped)) == 0 {
		t.Fatal("recipient budget did not refuse delivery")
	}
	for _, sub := range []NativeSession{first, second} {
		if len(notices(t, sub, event.NoticeBreakerTripped)) != 0 {
			t.Fatal("another recipient learned the refusal")
		}
	}
}

func TestCoalescedTopicNotificationSanitizesRedactsAndCarriesTaint(t *testing.T) {
	h, _, producer, subscriber := artifactFamily(t)
	ctx := context.Background()
	if _, err := subscriber.Mail.Post(ctx, "parent", subscribeEnvelope("sub")); err != nil {
		t.Fatal(err)
	}
	token := fakeGitHubToken()
	first, err := producer.Mail.Post(ctx, string(subscriber.Meta.ID), inbox.New("clean", "visible\u200b "+token, inbox.Metadata{Type: inbox.Notify, Topic: "contract"}))
	if err != nil || len(first.Redacted) == 0 {
		t.Fatalf("redaction result: %+v %v", first, err)
	}
	taint(t, h, producer.Meta.ID)
	if _, err := producer.Mail.Post(ctx, string(subscriber.Meta.ID), inbox.New("tainted", "second", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil {
		t.Fatal(err)
	}
	h.srv.topics.flushAtForTest(t, time.Now().Add(time.Minute))
	got := waitTopicMessages(t, subscriber, 1)
	if strings.Contains(got[0].Text(), token) || strings.Contains(got[0].Text(), "\u200b") || !strings.Contains(got[0].Text(), "second") {
		t.Fatalf("unsafe summary: %q", got[0].Text())
	}
	messages := peerMessages(t, subscriber)
	if !messages[len(messages)-1].SenderTainted || !isTainted(t, h, subscriber.Meta.ID) {
		t.Fatal("coalescing laundered sender taint")
	}
}

func TestRemoteSubscriptionCanOnlyCancelItsOwnIdentity(t *testing.T) {
	h, producer, local, _, rules := remoteFamilyRules(t)
	ctx := context.Background()
	rules.set("peer broad subscribe:contract allow", "peer broad notify:contract allow", "peer parent subscribe:contract allow")
	if _, err := local.Mail.Post(ctx, "parent", subscribeEnvelope("local-sub")); err != nil {
		t.Fatal(err)
	}
	send := func(session string, env inbox.Envelope) RemoteDelivered {
		body, err := (inbox.Remote{From: inbox.RemoteSession{Session: session}, To: inbox.RemoteSession{Session: string(producer.Meta.ID)}, Envelope: env}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		out, err := h.srv.TakeRemote(ctx, RemoteInbound{Peer: "broad", PeerKey: "key-broad", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	send("questioner", subscribeEnvelope("remote-sub"))
	cancel := subscribeEnvelope("remote-cancel")
	cancel.Metadata.Cancel = true
	if out := send(string(local.Meta.ID), cancel); out.Subscription == nil || !out.Subscription.Cancelled {
		t.Fatal(out)
	}
	all, err := h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, string(producer.Meta.ProjectID), time.Now())
	if err != nil || len(all) != 2 {
		t.Fatalf("cancelled someone else: %+v %v", all, err)
	}
	send("questioner", cancel)
	all, err = h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, string(producer.Meta.ProjectID), time.Now())
	if err != nil || len(all) != 1 || all[0].Subscriber != string(local.Meta.ID) {
		t.Fatalf("own cancellation: %+v %v", all, err)
	}
}

func TestOldSubscribeRetryCannotUndoRenewalOrCancellation(t *testing.T) {
	h, _, producer, subscriber := artifactFamily(t)
	ctx := context.Background()
	first := subscribeEnvelope("first", "orders.json")
	for _, env := range []inbox.Envelope{first, subscribeEnvelope("renew", "new-orders.json"), first} {
		if _, err := subscriber.Mail.Post(ctx, "parent", env); err != nil {
			t.Fatal(err)
		}
	}
	all, err := h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, string(producer.Meta.ProjectID), time.Now())
	if err != nil || len(all) != 1 || !slices.Equal(all[0].Paths, []string{"new-orders.json"}) {
		t.Fatalf("old replay replaced renewal: %+v %v", all, err)
	}
	cancel := subscribeEnvelope("cancel")
	cancel.Metadata.Cancel = true
	for _, env := range []inbox.Envelope{cancel, first} {
		if _, err := subscriber.Mail.Post(ctx, "parent", env); err != nil {
			t.Fatal(err)
		}
	}
	all, err = h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, string(producer.Meta.ProjectID), time.Now())
	if err != nil || len(all) != 0 {
		t.Fatalf("old replay undid cancellation: %+v %v", all, err)
	}
}
