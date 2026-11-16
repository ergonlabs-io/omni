package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A subscription in no channel keeps the key it had before channels, so a store
// written then reads the same; one in a channel is a subscription of its own.
func TestChannelScopesTheSubscriptionKey(t *testing.T) {
	plain := Subscription{PeerKey: "k", Subscriber: "frontend", Topic: "orders"}
	if plain.Key() != id("k\x00frontend\x00orders") {
		t.Fatal("a subscription in no channel changed its key")
	}
	web, mobile := plain, plain
	web.Channel, mobile.Channel = "web", "mobile"
	if web.Key() == plain.Key() || web.Key() == mobile.Key() {
		t.Fatal("channels share a key")
	}
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, sub := range []Subscription{plain, web, mobile} {
		sub.Producer, sub.Message = "backend", "m-"+sub.Channel
		if _, _, err := s.Subscribe(ctx, "prj_orders", sub, false, now); err != nil {
			t.Fatal(err)
		}
	}
	// A cancel in one channel leaves the others.
	web.Producer, web.Message = "backend", "cancel"
	if _, _, err := s.Subscribe(ctx, "prj_orders", web, true, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	all, err := NewProjectStore(s.home).Subscriptions(ctx, "prj_orders", now.Add(time.Second))
	if err != nil || len(all) != 2 || all[0].Channel != "" || all[1].Channel != "mobile" {
		t.Fatalf("after cancel and reopen: %+v %v", all, err)
	}
}

func TestChannelNamesAndBounds(t *testing.T) {
	for _, ok := range []string{"web", "a", "web-2.x_y", strings.Repeat("a", ChannelNameBytes)} {
		if !ChannelName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "Web", "-web", ".web", "#web", "we b", "web/x", "wéb", strings.Repeat("a", ChannelNameBytes+1)} {
		if ChannelName(bad) {
			t.Errorf("%q taken", bad)
		}
	}
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	join := func(subscriber, channel, topic string) error {
		_, _, err := s.Subscribe(ctx, "prj_orders", Subscription{Subscriber: subscriber, Producer: "backend", Channel: channel, Topic: topic, Message: subscriber + channel + topic}, false, now)
		return err
	}
	if err := join("x", "Bad", "orders"); err == nil {
		t.Fatal("a bad channel name was stored")
	}
	for i := range ChannelMemberLimit {
		if err := join(fmt.Sprintf("m%d", i), "web", "orders"); err != nil {
			t.Fatal(err)
		}
	}
	if err := join("late", "web", "orders"); !errors.Is(err, ErrChannelFull) {
		t.Fatalf("member past the bound: %v", err)
	}
	if err := join("m0", "web", "billing"); err != nil {
		t.Fatalf("a member's second topic: %v", err)
	}
	// The same peer key and name on another device is another member.
	if _, _, err := s.Subscribe(ctx, "prj_orders", Subscription{Subscriber: "m1", PeerKey: "k", Producer: "backend", Channel: "web", Topic: "orders", Message: "x"}, false, now); !errors.Is(err, ErrChannelFull) {
		t.Fatalf("another device's m1: %v", err)
	}
	for i := 1; i < ChannelLimit; i++ {
		if err := join(fmt.Sprintf("c%d", i), fmt.Sprintf("ch%d", i), "orders"); err != nil {
			t.Fatal(err)
		}
	}
	if err := join("c", "one-more", "orders"); !errors.Is(err, ErrChannelFull) {
		t.Fatalf("channel past the bound: %v", err)
	}
	// Topics in no channel aren't bound by channels.
	if err := join("c", "", "orders"); err != nil {
		t.Fatal(err)
	}
}

// One paired device can't fill a project's channels or a channel's members with
// session names it makes up.
func TestOnePeerCannotFillChannels(t *testing.T) {
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	join := func(peerKey, subscriber, channel string) error {
		_, _, err := s.Subscribe(ctx, "prj_orders", Subscription{Subscriber: subscriber, PeerKey: peerKey, Producer: "backend", Channel: channel, Topic: "orders", Message: subscriber + channel}, false, now)
		return err
	}
	for i := range PeerChannelMemberLimit {
		if err := join("k", fmt.Sprintf("made-up-%d", i), "web"); err != nil {
			t.Fatal(err)
		}
	}
	if err := join("k", "one-more", "web"); !errors.Is(err, ErrChannelFull) {
		t.Fatalf("a device's member past its share: %v", err)
	}
	if err := join("other-key", "one-more", "web"); err != nil {
		t.Fatalf("another device: %v", err)
	}
	if err := join("", "local", "web"); err != nil {
		t.Fatalf("a local session: %v", err)
	}
	for i := 1; i < PeerChannelLimit; i++ {
		if err := join("k", "made-up-0", fmt.Sprintf("ch%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := join("k", "made-up-0", "one-too-many"); !errors.Is(err, ErrChannelFull) {
		t.Fatalf("a device's channel past its share: %v", err)
	}
	if err := join("k", "made-up-1", "ch1"); err != nil {
		t.Fatalf("joining a channel it is in already: %v", err)
	}
	if err := join("other-key", "x", "one-too-many"); err != nil {
		t.Fatalf("another device's new channel: %v", err)
	}
}

// A store holding a channel subscription is schema 2, which a build from before
// channels refuses (it reads only schema 1), so it fails closed rather than read
// channel members as plain subscribers. With no channel left it is schema 1 again.
func TestAStoreWithChannelsIsSchemaTwo(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	s := NewProjectStore(home)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	schema := func() int {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(home, "projects", "prj_orders", "subscriptions", "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		var x struct{ Schema int }
		if err := json.Unmarshal(data, &x); err != nil {
			t.Fatal(err)
		}
		return x.Schema
	}
	plain := Subscription{Subscriber: "a", Producer: "backend", Topic: "orders", Message: "1"}
	if _, _, err := s.Subscribe(ctx, "prj_orders", plain, false, now); err != nil {
		t.Fatal(err)
	}
	if schema() != 1 {
		t.Fatal("a store with no channel is not schema 1")
	}
	web := Subscription{Subscriber: "a", Producer: "backend", Channel: "web", Topic: "orders", Message: "2"}
	if _, _, err := s.Subscribe(ctx, "prj_orders", web, false, now); err != nil {
		t.Fatal(err)
	}
	if schema() != 2 {
		t.Fatal("a store with a channel is not schema 2")
	}
	// This build reads it back.
	if all, err := NewProjectStore(home).Subscriptions(ctx, "prj_orders", now); err != nil || len(all) != 2 {
		t.Fatalf("reread: %+v %v", all, err)
	}
	web.Message = "3"
	if _, _, err := s.Subscribe(ctx, "prj_orders", web, true, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if schema() != 1 {
		t.Fatal("no channel left, yet not schema 1")
	}
}

// All paired devices together, however many keys, leave half the channels and
// half of each channel's members to this device's sessions.
func TestPairedDevicesTogetherLeaveRoomForLocalSessions(t *testing.T) {
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	join := func(peerKey, subscriber, channel string) error {
		_, _, err := s.Subscribe(ctx, "prj_orders", Subscription{Subscriber: subscriber, PeerKey: peerKey, Producer: "backend", Channel: channel, Topic: "orders", Message: "m"}, false, now)
		return err
	}
	// Channels with no local member: 16 per key, 32 in all.
	for i := range RemoteChannelLimit {
		if err := join(fmt.Sprintf("key-%d", i/PeerChannelLimit), "s", fmt.Sprintf("far-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := join("key-new", "s", "far-new"); !errors.Is(err, ErrChannelFull) {
		t.Fatalf("a fresh key past the devices' share: %v", err)
	}
	if err := join("", "local", "near"); err != nil {
		t.Fatalf("a local session's channel: %v", err)
	}
	if err := join("key-new", "s", "near"); err != nil {
		t.Fatalf("joining a channel with a local member: %v", err)
	}
	// Members of one channel: 8 per key, 32 from devices in all.
	for i := range RemoteChannelMemberLimit - 1 { // key-new is in "near" already
		if err := join(fmt.Sprintf("member-key-%d", i/PeerChannelMemberLimit), fmt.Sprintf("m%d", i), "near"); err != nil {
			t.Fatal(err)
		}
	}
	if err := join("member-key-new", "m", "near"); !errors.Is(err, ErrChannelFull) {
		t.Fatalf("a device member past the devices' share: %v", err)
	}
	if err := join("", "local-2", "near"); err != nil {
		t.Fatalf("a local member: %v", err)
	}
}

// Every bound is an ErrSubscriptionLimit, so the daemon refuses each for good.
func TestEveryBoundIsASubscriptionLimit(t *testing.T) {
	ctx := context.Background()
	s := NewProjectStore(t.TempDir())
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range SubscriberLimit {
		if _, _, err := s.Subscribe(ctx, "prj_orders", Subscription{Subscriber: "a", Producer: "backend", Topic: fmt.Sprintf("t%d", i), Message: "m"}, false, now); err != nil {
			t.Fatal(err)
		}
	}
	over := Subscription{Subscriber: "a", Producer: "backend", Topic: "over", Message: "m"}
	if _, _, err := s.Subscribe(ctx, "prj_orders", over, false, now); !errors.Is(err, ErrSubscriptionLimit) {
		t.Fatalf("subscriber bound: %v", err)
	}
	if err := s.SubscriptionRoom(ctx, "prj_orders", over, now); !errors.Is(err, ErrSubscriptionLimit) {
		t.Fatalf("room: %v", err)
	}
	if err := s.SubscriptionRoom(ctx, "prj_orders", Subscription{Subscriber: "a", Topic: "t0"}, now); err != nil {
		t.Fatalf("room for one held: %v", err)
	}
	if !errors.Is(ErrChannelFull, ErrSubscriptionLimit) {
		t.Fatal("a channel bound is not a subscription limit")
	}
}
