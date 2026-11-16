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
	first, err := s.Subscribe(ctx, "prj_orders", sub, false, now)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := s.Subscribe(ctx, "prj_orders", sub, false, now.Add(time.Hour))
	if err != nil || retry.ExpiresAt != first.ExpiresAt {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	sub.Message = "s2"
	renewed, err := s.Subscribe(ctx, "prj_orders", sub, false, now.Add(time.Hour))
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
	_, err = s.Subscribe(ctx, "prj_orders", sub, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Subscribe(ctx, "prj_orders", sub, true, now); err != nil {
		t.Fatal(err)
	}
	all, err = s.Subscriptions(ctx, "prj_orders", now)
	if err != nil || len(all) != 0 {
		t.Fatalf("cancel: %+v %v", all, err)
	}
	if _, err = s.Subscribe(ctx, "../elsewhere", sub, false, now); err == nil {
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
			_, err := NewProjectStore(home).Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: fmt.Sprint(i), Message: "m"}, false, now)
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
	if _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: "over", Message: "m"}, false, now); err == nil {
		t.Fatal("subscriber bound ignored")
	}
	// Fill the rest using distinct authenticated subscribers.
	for i := SubscriberLimit; i < SubscriptionLimit; i++ {
		if _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: fmt.Sprint(i), Producer: "p", Topic: "orders", Message: "m"}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "extra", Producer: "p", Topic: "orders", Message: "m"}, false, now); err == nil {
		t.Fatal("project bound ignored")
	}
	// Renewal and cancellation still work at capacity.
	if _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: "0", Message: "renew"}, false, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "extra", Producer: "p", Topic: "orders", Message: "m"}, false, now.Add(SubscriptionTTL)); err != nil {
		t.Fatal(err)
	}
}

func TestSubscriptionOutboxCoalescesCapsAndSurvivesCrash(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	s := NewProjectStore(home)
	now := time.Now()
	sub, err := s.Subscribe(ctx, "p", Subscription{Subscriber: "s", Producer: "p", Topic: "orders", Message: "m"}, false, now)
	if err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"summary one", strings.Repeat("界", 4000)} {
		if err := s.QueueNotification(ctx, "p", sub, Notification{ID: fmt.Sprint(i), Sender: "p", Text: text, Tainted: i == 1}, now, 30*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if due, err := s.DueNotifications(ctx, "p", now.Add(29*time.Second)); err != nil || len(due) != 0 {
		t.Fatalf("early: %+v %v", due, err)
	}
	s = NewProjectStore(home)
	due, err := s.DueNotifications(ctx, "p", now.Add(30*time.Second))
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
	retry, err := s.DueNotifications(ctx, "p", now.Add(32*time.Second))
	if err != nil || len(retry) != 1 || retry[0].Text != due[0].Text {
		t.Fatalf("changed claimed batch: %+v %v", retry, err)
	}
	if err := s.CompleteNotification(ctx, "p", due[0].ID, now.Add(32*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Subscribe(ctx, "p", sub, true, now.Add(33*time.Second)); err != nil {
		t.Fatal(err)
	}
	if due, err = s.DueNotifications(ctx, "p", now.Add(time.Hour)); err != nil || len(due) != 0 {
		t.Fatalf("cancel retained mail: %+v %v", due, err)
	}
}

func TestSubscriptionAtomicFailureKeepsPreviousState(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	s := NewProjectStore(home)
	now := time.Now()
	sub := Subscription{Subscriber: "s", Producer: "p", Topic: "orders", Message: "m"}
	if _, err := s.Subscribe(ctx, "p", sub, false, now); err != nil {
		t.Fatal(err)
	}
	s.beforeRename = func() error { return errors.New("simulated crash") }
	sub.Message = "replacement"
	if _, err := s.Subscribe(ctx, "p", sub, false, now.Add(time.Hour)); err == nil {
		t.Fatal("write succeeded")
	}
	all, err := NewProjectStore(home).Subscriptions(ctx, "p", now)
	if err != nil || len(all) != 1 || all[0].Message != "m" {
		t.Fatalf("lost old state: %+v %v", all, err)
	}
}
