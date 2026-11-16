package artifacts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSubscriptionsRenewExpireCancelAndPersist(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	s := NewProjectStore(home)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sub := Subscription{Subscriber: "frontend", Producer: "backend", Topic: "orders", Paths: []string{"api/orders.json"}, Message: "s1"}
	first, _, err := s.Subscribe(ctx, "prj_orders", sub, false, now)
	if err != nil {
		t.Fatal(err)
	}
	retry, _, err := s.Subscribe(ctx, "prj_orders", sub, false, now.Add(time.Hour))
	if err != nil || retry.ExpiresAt != first.ExpiresAt {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	sub.Message = "s2"
	renewed, _, err := s.Subscribe(ctx, "prj_orders", sub, false, now.Add(time.Hour))
	if err != nil || !renewed.ExpiresAt.Equal(now.Add(time.Hour+SubscriptionTTL)) {
		t.Fatalf("renew: %+v %v", renewed, err)
	}
	s = NewProjectStore(home)
	all, err := s.Subscriptions(ctx, "prj_orders", now)
	if err != nil || len(all) != 1 || all[0].Paths[0] != "api/orders.json" {
		t.Fatalf("restart: %+v %v", all, err)
	}
	info, err := os.Stat(filepath.Join(home, "projects", "prj_orders", "subscriptions", "state.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("store permissions: %v %v", info, err)
	}
	all, err = s.Subscriptions(ctx, "prj_orders", renewed.ExpiresAt)
	if err != nil || len(all) != 0 {
		t.Fatalf("expired: %+v %v", all, err)
	}
	sub.Message = "s3"
	_, _, err = s.Subscribe(ctx, "prj_orders", sub, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Subscribe(ctx, "prj_orders", sub, true, now); err != nil {
		t.Fatal(err)
	}
	all, err = s.Subscriptions(ctx, "prj_orders", now)
	if err != nil || len(all) != 0 {
		t.Fatalf("cancel: %+v %v", all, err)
	}
	if _, _, err = s.Subscribe(ctx, "../elsewhere", sub, false, now); err == nil {
		t.Fatal("accepted project path")
	}
}

func TestSubscriptionLimitsAndIndependentWriters(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	s := NewProjectStore(home)
	now := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, SubscriberLimit)
	for i := range SubscriberLimit {
		wg.Go(func() {
			_, _, err := NewProjectStore(home).Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: fmt.Sprint(i), Message: "m"}, false, now)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: "over", Message: "m"}, false, now); err == nil {
		t.Fatal("subscriber bound ignored")
	}
	// Fill the rest using distinct authenticated subscribers.
	for i := SubscriberLimit; i < SubscriptionLimit; i++ {
		if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: fmt.Sprint(i), Producer: "p", Topic: "orders", Message: "m"}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "extra", Producer: "p", Topic: "orders", Message: "m"}, false, now); err == nil {
		t.Fatal("project bound ignored")
	}
	// Renewal and cancellation still work at capacity.
	if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: "0", Message: "renew"}, false, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "extra", Producer: "p", Topic: "orders", Message: "m"}, false, now.Add(SubscriptionTTL)); err != nil {
		t.Fatal(err)
	}
}

func TestSubscriptionOutboxCoalescesCapsAndSurvivesCrash(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	s := NewProjectStore(home)
	now := time.Now()
	sub, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: "orders", Message: "m"}, false, now)
	if err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"summary one", strings.Repeat("界", 4000)} {
		if err := s.QueueNotification(ctx, "p", sub, Notification{ID: fmt.Sprint(i), Sender: "p", Text: text, Tainted: i == 1}, now, 30*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if due, _, err := s.DueNotifications(ctx, "p", now.Add(29*time.Second), nil); err != nil || len(due) != 0 {
		t.Fatalf("early: %+v %v", due, err)
	}
	s = NewProjectStore(home)
	due, _, err := s.DueNotifications(ctx, "p", now.Add(30*time.Second), nil)
	if err != nil || len(due) != 1 {
		t.Fatalf("due: %+v %v", due, err)
	}
	if !strings.HasPrefix(due[0].Text, "summary one\n") || len(due[0].Text) > NotificationBytes || !utf8.ValidString(due[0].Text) || !due[0].Tainted {
		t.Fatalf("bad batch: %+v", due[0])
	}
	// An in-flight retry stays immutable while a new window collects.
	if err := s.QueueNotification(ctx, "p", sub, Notification{ID: "next", Sender: "p", Text: "later"}, now.Add(31*time.Second), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	retry, _, err := s.DueNotifications(ctx, "p", now.Add(32*time.Second), nil)
	if err != nil || len(retry) != 1 || retry[0].Text != due[0].Text {
		t.Fatalf("changed claimed batch: %+v %v", retry, err)
	}
	if err := s.CompleteNotification(ctx, "p", due[0].ID, now.Add(32*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Subscribe(ctx, "p", sub, true, now.Add(33*time.Second)); err != nil {
		t.Fatal(err)
	}
	if due, _, err = s.DueNotifications(ctx, "p", now.Add(time.Hour), nil); err != nil || len(due) != 0 {
		t.Fatalf("cancel retained mail: %+v %v", due, err)
	}
}

func TestSubscriptionAtomicFailureKeepsPreviousState(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	s := NewProjectStore(home)
	now := time.Now()
	sub := Subscription{Subscriber: "s", Producer: "p", Topic: "orders", Message: "m"}
	if _, _, err := s.Subscribe(ctx, "p", sub, false, now); err != nil {
		t.Fatal(err)
	}
	s.beforeRename = func() error { return errors.New("simulated crash") }
	sub.Message = "replacement"
	if _, _, err := s.Subscribe(ctx, "p", sub, false, now.Add(time.Hour)); err == nil {
		t.Fatal("write succeeded")
	}
	all, err := NewProjectStore(home).Subscriptions(ctx, "p", now)
	if err != nil || len(all) != 1 || all[0].Message != "m" {
		t.Fatalf("lost old state: %+v %v", all, err)
	}
}

// One paired device names its own session in From, so it could make up as many
// subscribers as it liked. Its subscriptions are bounded as a device.
func TestOnePeerCannotFillProjectWithMadeUpSessions(t *testing.T) {
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Now()
	for i := range PeerSubscriptionLimit {
		if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: fmt.Sprint("dev/made-up-", i), PeerKey: "key-a", Producer: "p", Topic: "orders", Message: "m"}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "dev/one-more", PeerKey: "key-a", Producer: "p", Topic: "orders", Message: "m"}, false, now); err == nil {
		t.Fatal("peer bound ignored")
	}
	// Another device and local sessions are unaffected.
	if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "dev/one-more", PeerKey: "key-b", Producer: "p", Topic: "orders", Message: "m"}, false, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "local", Producer: "p", Topic: "orders", Message: "m"}, false, now); err != nil {
		t.Fatal(err)
	}
	// Renewing one already held still works at the bound.
	if _, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "dev/made-up-0", PeerKey: "key-a", Producer: "p", Topic: "orders", Message: "renew"}, false, now); err != nil {
		t.Fatal(err)
	}
}

// Notifies from two senders never share an entry: each is delivered under its own
// name, so only its own grants are what let it through.
func TestCoalescingKeepsSendersApart(t *testing.T) {
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Now()
	sub, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: "orders", Message: "m"}, false, now)
	if err != nil {
		t.Fatal(err)
	}
	for i, sender := range []string{"backend", "intruder", "backend"} {
		if err := s.QueueNotification(ctx, "p", sub, Notification{ID: fmt.Sprint(i), Sender: sender, Text: fmt.Sprint(sender, i)}, now, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	busy := map[string]bool{}
	var got []Notification
	for range 2 {
		due, _, err := s.DueNotifications(ctx, "p", now.Add(time.Minute), func(k string) bool { return busy[k] })
		if err != nil || len(due) != 1 {
			t.Fatalf("due: %+v %v", due, err)
		}
		got = append(got, due[0])
		if err := s.CompleteNotification(ctx, "p", due[0].ID, now); err != nil {
			t.Fatal(err)
		}
	}
	if got[0].Sender != "backend" || got[0].Text != "backend0\nbackend2" || got[1].Sender != "intruder" || got[1].Text != "intruder1" {
		t.Fatalf("senders merged: %+v", got)
	}
}

// A delivery that keeps failing waits longer each time and is dropped after
// NotificationAttempts, so it can't hold the subscription's later mail forever;
// a final failure drops it at once; a renewal clears an entry that was failing.
func TestFailedNotificationBacksOffAndEnds(t *testing.T) {
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Now()
	sub, _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: "orders", Message: "m"}, false, now)
	if err != nil {
		t.Fatal(err)
	}
	queue := func(id, sender string) {
		t.Helper()
		if err := s.QueueNotification(ctx, "p", sub, Notification{ID: id, Sender: sender, Text: id}, now, 0); err != nil {
			t.Fatal(err)
		}
	}
	queue("stuck", "gone-sender")
	queue("later", "backend")
	at := now
	for attempt := 1; attempt < NotificationAttempts; attempt++ {
		due, _, err := s.DueNotifications(ctx, "p", at, nil)
		if err != nil || len(due) != 1 || due[0].ID != "stuck" {
			t.Fatalf("attempt %d: %+v %v", attempt, due, err)
		}
		next, dropped, err := s.FailNotification(ctx, "p", "stuck", false, at)
		if err != nil || dropped || !next.Equal(at.Add(NotificationBackoff(attempt)).UTC()) {
			t.Fatalf("fail %d: %v %v %v", attempt, next, dropped, err)
		}
		// In backoff nothing for this subscription goes, not even the later entry.
		if early, nextDue, _ := s.DueNotifications(ctx, "p", next.Add(-time.Millisecond), nil); len(early) != 0 || !nextDue.Equal(next) {
			t.Fatalf("delivered during backoff: %+v %v", early, nextDue)
		}
		at = next
	}
	if _, _, err := s.DueNotifications(ctx, "p", at, nil); err != nil {
		t.Fatal(err)
	}
	if _, dropped, err := s.FailNotification(ctx, "p", "stuck", false, at); err != nil || !dropped {
		t.Fatalf("attempt cap: %v %v", dropped, err)
	}
	due, _, err := s.DueNotifications(ctx, "p", at, nil)
	if err != nil || len(due) != 1 || due[0].ID != "later" {
		t.Fatalf("later mail after cap: %+v %v", due, err)
	}
	if _, dropped, err := s.FailNotification(ctx, "p", "later", true, at); err != nil || !dropped {
		t.Fatalf("final: %v %v", dropped, err)
	}
	// Renewal clears a failing entry and keeps one that never failed.
	queue("failing", "a")
	queue("fresh", "b")
	if due, _, _ := s.DueNotifications(ctx, "p", at, nil); len(due) != 1 {
		t.Fatal(due)
	}
	if _, _, err := s.FailNotification(ctx, "p", "failing", false, at); err != nil {
		t.Fatal(err)
	}
	sub.Message = "renew"
	if _, _, err := s.Subscribe(ctx, "p", sub, false, at); err != nil {
		t.Fatal(err)
	}
	due, _, err = s.DueNotifications(ctx, "p", at, nil)
	if err != nil || len(due) != 1 || due[0].ID != "fresh" {
		t.Fatalf("after renewal: %+v %v", due, err)
	}
}

// A subscribe that arrives late (a held peer message retried after a newer one)
// never replaces the newer renewal and never undoes a newer cancel.
func TestOlderSubscribeCannotUndoNewerRenewalOrCancel(t *testing.T) {
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Now()
	sent := now.Add(-time.Hour)
	old := Subscription{Subscriber: "dev/front", PeerKey: "k", Producer: "p", Topic: "orders", Paths: []string{"old.json"}, Message: "old", SentAt: sent}
	newer := old
	newer.Message, newer.Paths, newer.SentAt = "new", []string{"new.json"}, sent.Add(time.Minute)
	if _, _, err := s.Subscribe(ctx, "p", newer, false, now); err != nil {
		t.Fatal(err)
	}
	got, superseded, err := s.Subscribe(ctx, "p", old, false, now.Add(time.Second))
	if err != nil || !superseded || got.Message != "new" {
		t.Fatalf("older replaced newer: %+v %v %v", got, superseded, err)
	}
	cancel := newer
	cancel.Message, cancel.SentAt = "cancel", sent.Add(2*time.Minute)
	if _, _, err := s.Subscribe(ctx, "p", cancel, true, now); err != nil {
		t.Fatal(err)
	}
	for _, late := range []Subscription{old, newer} {
		late.Message += "-retry"
		if _, superseded, err := s.Subscribe(ctx, "p", late, false, now.Add(time.Second)); err != nil || !superseded {
			t.Fatalf("late subscribe after cancel: %v %v", superseded, err)
		}
	}
	if all, err := s.Subscriptions(ctx, "p", now); err != nil || len(all) != 0 {
		t.Fatalf("cancel undone: %+v %v", all, err)
	}
	// A subscribe sent after the cancel is a new subscription.
	again := newer
	again.Message, again.SentAt = "again", sent.Add(3*time.Minute)
	if _, superseded, err := s.Subscribe(ctx, "p", again, false, now); err != nil || superseded {
		t.Fatalf("new subscribe after cancel: %v %v", superseded, err)
	}
}
