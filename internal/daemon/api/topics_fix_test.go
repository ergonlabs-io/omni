package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// remoteSubscribe is a subscribe from broad/questioner, at body version 3.
func remoteSubscribe(t *testing.T, s *Server, producer event.SessionID, env inbox.Envelope, sentAt time.Time) RemoteDelivered {
	t.Helper()
	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "questioner"}, To: inbox.RemoteSession{Session: string(producer)}, Envelope: env}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.TakeRemote(context.Background(), RemoteInbound{Peer: "broad", PeerKey: "key-broad", Body: body, SentAt: sentAt})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func turnChanged(t *testing.T, s NativeSession, turn event.TurnID, paths ...string) {
	t.Helper()
	var changes []event.FileChange
	for _, p := range paths {
		changes = append(changes, event.FileChange{Path: p, Patch: "FAKE", Change: event.ChangeModify})
	}
	for _, item := range []event.Item{
		{ID: event.ItemID("diff:" + string(turn)), TurnID: turn, Body: event.Diff{Changes: changes}},
		{ID: event.ItemID("end:" + string(turn)), TurnID: turn, Body: event.Notice{Code: loop.NoticeTurnCompleted}},
	} {
		if _, err := s.Log.Append(context.Background(), s.Lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
}

// Finding 3: a remote subscriber whose relay send hangs holds one delivery and
// nobody else's: a local subscriber's notice goes meanwhile.
func TestUnreachableRemoteSubscriberDoesNotStallOthers(t *testing.T) {
	h, producer, local, remote, rules := remoteFamilyRules(t)
	ctx := context.Background()
	h.srv.cfg.NotificationWindow = 10 * time.Millisecond
	rules.set("peer broad subscribe:contract allow", "peer broad notify:contract allow", "peer parent subscribe:contract allow", "peer child notify:contract allow")
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	remoteSubscribe(t, h.srv, producer.Meta.ID, subscribeEnvelope("remote-sub"), time.Time{})
	if _, err := local.Mail.Post(ctx, "parent", subscribeEnvelope("local-sub")); err != nil {
		t.Fatal(err)
	}
	// From here every relay send hangs (the subscribe receipt above went already).
	remote.onSend = func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}
	t.Cleanup(func() { close(release) })
	if _, err := producer.Mail.Post(ctx, string(local.Meta.ID), inbox.New("n1", "orders changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("remote delivery never started")
	}
	waitTopicMessages(t, local, 1)
}

// Finding 2: an entry from a sender that no longer exists is dropped, not
// retried forever ahead of the subscription's later mail; and a transport error
// that happens to say "refused" is retried, not dropped.
func TestNotifyFromDeletedSenderDoesNotWedgeQueue(t *testing.T) {
	h, _, producer, subscriber := artifactFamily(t)
	ctx := context.Background()
	h.srv.cfg.NotificationWindow = 10 * time.Millisecond
	if _, err := subscriber.Mail.Post(ctx, "parent", subscribeEnvelope("sub")); err != nil {
		t.Fatal(err)
	}
	project := string(producer.Meta.ProjectID)
	subs, err := h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, project, time.Now())
	if err != nil || len(subs) != 1 {
		t.Fatal(subs, err)
	}
	ghost := event.SessionID(string(producer.Meta.ID[:len(producer.Meta.ID)-4]) + "dead")
	if _, err := h.srv.cfg.Sessions.Get(ctx, ghost); !errors.Is(err, sessionlog.ErrNotFound) {
		t.Fatalf("ghost session: %v", err)
	}
	if err := h.srv.cfg.ProjectArtifacts.QueueNotification(ctx, project, subs[0], artifacts.Notification{ID: "ghost", Sender: string(ghost), Text: "from nobody"}, time.Now(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := producer.Mail.Post(ctx, string(subscriber.Meta.ID), inbox.New("real", "orders changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil {
		t.Fatal(err)
	}
	if got := waitTopicMessages(t, subscriber, 1); got[0].Text() != "orders changed" {
		t.Fatal(got)
	}
	// Item 9: with nothing pending, the outbox loop has no project left to read.
	eventually(t, "outbox loop still reading an idle project", func() bool {
		h.srv.topics.mu.Lock()
		defer h.srv.topics.mu.Unlock()
		return len(h.srv.topics.due) == 0
	})
	if notificationTerminal(errors.New("the message to x didn't go: relay refused the connection")) {
		t.Fatal("transport error taken as final by its words")
	}
	for _, err := range []error{fmt.Errorf("x: %w", sessionlog.ErrNotFound), final(errors.New("anything")), errNotificationRefused, &loop.LimitError{Text: "budget"}} {
		if !notificationTerminal(err) {
			t.Fatalf("not final: %v", err)
		}
	}
}

// Finding 8: Queued is about the address alone. A refused addressed subscriber is
// an error even when another subscriber's notice was queued.
func TestAddressedRefusedSubscriberIsNotReportedQueued(t *testing.T) {
	h, n, producer, first := artifactFamily(t)
	ctx := context.Background()
	second, _ := spawned(t, n, producer, "addressed-second")
	t.Cleanup(func() { n.release(second.Meta.ID) })
	rules := &ruleList{}
	rules.set("peer parent subscribe:contract allow", "peer child notify:contract allow")
	h.srv.cfg.Policy = rules.engine
	for i, sub := range []NativeSession{first, second} {
		if _, err := sub.Mail.Post(ctx, "parent", subscribeEnvelope(fmt.Sprint("s", i))); err != nil {
			t.Fatal(err)
		}
	}
	// The second's subscribe is no longer allowed by its own policy.
	deny := &ruleList{}
	deny.set("peer parent subscribe:contract deny")
	h.srv.cfg.Policy = func(ctx context.Context, meta event.SessionMeta, entries []event.Entry) (policy.Engine, error) {
		if meta.ID == second.Meta.ID {
			return deny.engine(ctx, meta, entries)
		}
		return rules.engine(ctx, meta, entries)
	}
	posted, err := producer.Mail.Post(ctx, string(second.Meta.ID), inbox.New("n", "changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"}))
	if err == nil || posted.Queued {
		t.Fatalf("refused address reported: %+v %v", posted, err)
	}
	h.srv.topics.flushAtForTest(t, time.Now().Add(time.Minute))
	waitTopicMessages(t, first, 1)
}

// Finding 5: a held peer subscribe retried after a newer one (another message ID,
// an older signed send time) changes nothing, before or after a cancel.
func TestLateRemoteSubscribeCannotUndoNewerOne(t *testing.T) {
	h, producer, _, _, rules := remoteFamilyRules(t)
	ctx := context.Background()
	rules.set("peer broad subscribe:contract allow", "peer broad notify:contract allow")
	base := time.Now().Add(-time.Hour)
	remoteSubscribe(t, h.srv, producer.Meta.ID, subscribeEnvelope("newer"), base.Add(time.Minute))
	out := remoteSubscribe(t, h.srv, producer.Meta.ID, subscribeEnvelope("older"), base)
	if out.Subscription == nil || !out.Subscription.Superseded {
		t.Fatalf("older subscribe: %+v", out.Subscription)
	}
	all, err := h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, string(producer.Meta.ProjectID), time.Now())
	if err != nil || len(all) != 1 || all[0].Message != "newer" {
		t.Fatalf("held: %+v %v", all, err)
	}
	cancel := subscribeEnvelope("cancel")
	cancel.Metadata.Cancel = true
	remoteSubscribe(t, h.srv, producer.Meta.ID, cancel, base.Add(2*time.Minute))
	remoteSubscribe(t, h.srv, producer.Meta.ID, subscribeEnvelope("older-again"), base.Add(90*time.Second))
	all, err = h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, string(producer.Meta.ProjectID), time.Now())
	if err != nil || len(all) != 0 {
		t.Fatalf("cancel undone: %+v %v", all, err)
	}
}

// Finding 6 and item 9: a device that reads only body version 2 never sees paths
// or cancel, and the sender is told the paths were dropped.
func TestSubscribeToV2PeerReportsPathsDropped(t *testing.T) {
	_, _, local, remote, _ := remoteFamilyRules(t)
	ctx := context.Background()
	remote.version = 2
	posted, err := local.Mail.Post(ctx, "broad/questioner", subscribeEnvelope("sub-v2", "orders.json"))
	if err != nil {
		t.Fatal(err)
	}
	if posted.Subscription == nil || !posted.Subscription.Pending || !slices.Equal(posted.Subscription.Dropped, []string{"orders.json"}) {
		t.Fatalf("result: %+v", posted.Subscription)
	}
	sent := remote.messages()
	if len(sent) != 1 || sent[0].V != 2 || len(sent[0].Envelope.Metadata.Paths) != 0 {
		t.Fatalf("sent: %+v", sent)
	}
	cancel := subscribeEnvelope("cancel-v2")
	cancel.Metadata.Cancel = true
	if _, err := local.Mail.Post(ctx, "broad/questioner", cancel); err == nil {
		t.Fatal("cancel sent to a v2 device")
	}
}

// Item 9: one subscription whose notice can't be queued doesn't hold the scan
// cursor, and the others still get theirs.
func TestContractScanAdvancesPastOneFailedSubscription(t *testing.T) {
	h, n, producer, first := artifactFamily(t)
	ctx := context.Background()
	second, _ := spawned(t, n, producer, "scan-second")
	t.Cleanup(func() { n.release(second.Meta.ID) })
	for i, sub := range []NativeSession{first, second} {
		if _, err := sub.Mail.Post(ctx, "parent", subscribeEnvelope(fmt.Sprint("scan", i), "orders.json")); err != nil {
			t.Fatal(err)
		}
	}
	project := string(producer.Meta.ProjectID)
	subs, err := h.srv.cfg.ProjectArtifacts.Subscriptions(ctx, project, time.Now())
	if err != nil || len(subs) != 2 || subs[0].Subscriber != string(first.Meta.ID) {
		t.Fatal(subs, err)
	}
	// Fill the first subscription's outbox.
	for i := 0; ; i++ {
		err := h.srv.cfg.ProjectArtifacts.QueueNotification(ctx, project, subs[0], artifacts.Notification{ID: fmt.Sprint("fill", i), Sender: fmt.Sprint("sender", i), Text: "x"}, time.Now(), time.Hour)
		if err != nil {
			break
		}
	}
	turnChanged(t, producer, "edit", "orders.json")
	eventually(t, "scan cursor never advanced", func() bool {
		c, _, err := h.srv.cfg.ProjectArtifacts.SubscriptionCursor(ctx, project, string(producer.Meta.ID), time.Now())
		return err == nil && c.Seq > 0
	})
	h.srv.topics.flushAtForTest(t, time.Now().Add(time.Minute))
	if got := waitTopicMessages(t, second, 1); got[0].Text() != "Contract paths changed: orders.json." {
		t.Fatal(got)
	}
}

// Item 9: a remote subscriber the producer may no longer notify doesn't make the
// producer's stored answers stale by watching a file.
func TestRefusedRemoteSubscriberDoesNotInvalidateAnswers(t *testing.T) {
	h, producer, local, _, rules := remoteFamilyRules(t)
	ctx := context.Background()
	rules.set("peer broad subscribe:contract allow", "peer broad read:orders.json allow", "peer parent ask:contract allow", "peer child answer:contract allow")
	seedContract(t, producer, local)
	out := remoteSubscribe(t, h.srv, producer.Meta.ID, subscribeEnvelope("watch", "orders.json"), time.Time{})
	if out.Subscription == nil || !slices.Equal(out.Subscription.Paths, []string{"orders.json"}) {
		t.Fatalf("subscribe: %+v", out.Subscription)
	}
	turnChanged(t, producer, "edit", "orders.json")
	project := string(producer.Meta.ProjectID)
	eventually(t, "scan cursor never advanced", func() bool {
		c, _, err := h.srv.cfg.ProjectArtifacts.SubscriptionCursor(ctx, project, string(producer.Meta.ID), time.Now())
		return err == nil && c.Seq > 0
	})
	a, err := h.srv.cfg.ProjectArtifacts.Read(project, answerKey(producer.Meta.ID, "contract", artifacts.ForLocal))
	if err != nil || a.Stale {
		t.Fatalf("answer made stale by a refused subscriber: %+v %v", a, err)
	}
}

// Item 9: where the filesystem folds case, a remote subscriber's path is checked
// against the rules as the name on disk too.
func TestRemoteSubscriptionPathCheckedAsSpelledOnDisk(t *testing.T) {
	h, producer, _, _, rules := remoteFamilyRules(t)
	root, err := loop.Workspace(producer.Meta)
	if err != nil {
		root = producer.Meta.Folders[0].Path
	}
	if !caseFolds(root) {
		t.Skip("filesystem is case-sensitive")
	}
	if err := os.MkdirAll(filepath.Join(root, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secrets", "key.json"), []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	rules.set("peer broad subscribe:contract allow", "peer broad read:Secrets/Key.json allow", "peer broad read:orders.json allow")
	out := remoteSubscribe(t, h.srv, producer.Meta.ID, subscribeEnvelope("cased", "Secrets/Key.json", "orders.json"), time.Time{})
	if out.Subscription == nil || !slices.Equal(out.Subscription.Paths, []string{"orders.json"}) || !slices.Equal(out.Subscription.Dropped, []string{"Secrets/Key.json"}) {
		t.Fatalf("result: %+v", out.Subscription)
	}
}
