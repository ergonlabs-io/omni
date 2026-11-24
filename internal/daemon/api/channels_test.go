package api

import (
	"context"
	"errors"
	"fmt"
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

func joinEnvelope(id, channel, topic string) inbox.Envelope {
	return inbox.New(id, "", inbox.Metadata{Type: inbox.Subscribe, Channel: channel, Topic: topic})
}

func channelNotify(id, channel, topic, text string) inbox.Envelope {
	return inbox.New(id, text, inbox.Metadata{Type: inbox.Notify, Channel: channel, Topic: topic})
}

// One notify to #web is a copy per subscriber, each checked on its own: a
// subscriber whose own rules no longer allow the subscription is refused, and the
// sender is told so by name, while the others are queued and get it.
func TestChannelNotifyIsCheckedPerRecipient(t *testing.T) {
	h, producer, first, remote, rules := remoteFamilyRules(t)
	n := h.native.(*heldNative)
	ctx := context.Background()
	remote.version = 5
	h.srv.cfg.NotificationWindow = 10 * time.Millisecond
	second, _ := spawned(t, n, producer, "subscriber2")
	t.Cleanup(func() { n.release(second.Meta.ID) })
	rules.set("peer parent subscribe:orders allow", "peer child notify:orders allow", "peer broad subscribe:orders allow", "peer broad notify:orders allow")
	var denied atomic.Bool
	denyRules := &ruleList{}
	denyRules.set("peer parent subscribe:orders deny")
	h.srv.cfg.Policy = func(ctx context.Context, meta event.SessionMeta, entries []event.Entry) (policy.Engine, error) {
		if meta.ID == second.Meta.ID && denied.Load() {
			return denyRules.engine(ctx, meta, entries)
		}
		return rules.engine(ctx, meta, entries)
	}
	for i, sub := range []NativeSession{first, second} {
		if _, err := sub.Mail.Post(ctx, "parent", joinEnvelope(fmt.Sprintf("join-%d", i), "web", "orders")); err != nil {
			t.Fatal(err)
		}
	}
	remoteSubscribe(t, h.srv, producer.Meta.ID, joinEnvelope("remote-join", "web", "orders"), time.Time{})
	denied.Store(true)

	posted, err := producer.Mail.Post(ctx, "#web", channelNotify("n1", "web", "orders", "orders v2 is live"))
	if err != nil {
		t.Fatal(err)
	}
	c := posted.Channel
	if c == nil || c.Channel != "web" || c.Topic != "orders" {
		t.Fatalf("result: %+v", posted)
	}
	if !slices.Contains(c.Queued, string(first.Meta.ID)) || !slices.Contains(c.Queued, "session 1 on broad") || len(c.Queued) != 2 {
		t.Fatalf("queued: %+v", c)
	}
	// Refused by the subscriber's own grant: named, as the sender may notify it,
	// but nothing of the subscriber's rules is said.
	if len(c.Refused) != 1 || c.Refused[0].To != string(second.Meta.ID) || c.Refused[0].Reason != loop.ChannelRefusedReason {
		t.Fatalf("refused: %+v", c.Refused)
	}
	if !strings.Contains(h.logged(), "subscription grant no longer allows this topic") {
		t.Fatal("the daemon's log lost why")
	}
	if s := loop.SentSummary(posted); !strings.Contains(s, "Queued for 2 subscriber(s) of topic orders in channel web; 1 refused") {
		t.Fatalf("summary: %s", s)
	}
	got := waitTopicMessages(t, first, 1)
	if got[0].Text() != "orders v2 is live" || got[0].Metadata.Channel != "web" {
		t.Fatalf("local copy: %+v", got)
	}
	eventually(t, "remote copy", func() bool {
		return slices.ContainsFunc(remote.messages(), func(m inbox.Remote) bool { return m.Envelope.Metadata.Type == inbox.Notify })
	})
	for _, m := range remote.messages() {
		if m.Envelope.Metadata.Type == inbox.Notify && (m.V != 5 || m.Envelope.Metadata.Channel != "web" || m.To.Session != "questioner") {
			t.Fatalf("remote copy: %+v", m)
		}
	}
	// Who was queued is settled in Post's result above, and second isn't among them.
	if got := topicMessages(t, second); len(got) != 0 {
		t.Fatalf("refused subscriber got mail: %+v", got)
	}
}

// A subscriber on a device that reads only body version 4 can't tell a channel
// notify from one in no channel: it is skipped, the sender is told why, and the
// local subscriber still gets its copy. Joining a channel there is refused.
func TestChannelSkipsAPeerOnAnOlderBodyVersion(t *testing.T) {
	h, producer, local, remote, rules := remoteFamilyRules(t)
	ctx := context.Background()
	h.srv.cfg.NotificationWindow = 10 * time.Millisecond
	rules.set("peer parent subscribe:orders allow", "peer child notify:orders allow", "peer broad subscribe:orders allow", "peer broad notify:orders allow")
	if _, err := local.Mail.Post(ctx, "parent", joinEnvelope("join", "web", "orders")); err != nil {
		t.Fatal(err)
	}
	remoteSubscribe(t, h.srv, producer.Meta.ID, joinEnvelope("remote-join", "web", "orders"), time.Time{})
	remote.version = 4 // that device went back to an older omni
	posted, err := producer.Mail.Post(ctx, "#web", channelNotify("n1", "web", "orders", "orders v2 is live"))
	if err != nil {
		t.Fatal(err)
	}
	c := posted.Channel
	if c == nil || len(c.Queued) != 1 || c.Queued[0] != string(local.Meta.ID) {
		t.Fatalf("queued: %+v", c)
	}
	if len(c.Refused) != 1 || c.Refused[0].To != "session 1 on broad" || c.Refused[0].Reason != loop.ChannelRefusedReason {
		t.Fatalf("refused: %+v", c.Refused)
	}
	if !strings.Contains(h.logged(), "broad reads message version 4") {
		t.Fatal("the daemon's log lost the version")
	}
	waitTopicMessages(t, local, 1)
	if slices.ContainsFunc(remote.messages(), func(m inbox.Remote) bool { return m.Envelope.Metadata.Type == inbox.Notify }) {
		t.Fatal("a version 4 device was sent a channel notify")
	}
	// Refused for good, before it goes: no retry makes that device read it.
	if _, err := local.Mail.Post(ctx, "broad/questioner", joinEnvelope("join-there", "web", "orders")); !errors.Is(err, errDeliveryFinal) || !strings.Contains(err.Error(), "version 5 required") {
		t.Fatalf("join on a version 4 device: %v", err)
	}
}

// Topics are the channel's own: the same topic in two channels, and in none,
// are three subscriptions, and a notify reaches only its own.
func TestChannelTopicsDoNotCross(t *testing.T) {
	h, n, producer, web := artifactFamily(t)
	ctx := context.Background()
	h.srv.cfg.NotificationWindow = 10 * time.Millisecond
	mobile, _ := spawned(t, n, producer, "mobile")
	plain, _ := spawned(t, n, producer, "plain")
	t.Cleanup(func() { n.release(mobile.Meta.ID); n.release(plain.Meta.ID) })
	rules := &ruleList{}
	rules.set("peer parent subscribe:orders allow", "peer child notify:orders allow")
	h.srv.cfg.Policy = rules.engine
	for _, j := range []struct {
		s       NativeSession
		channel string
	}{{web, "web"}, {mobile, "mobile"}, {plain, ""}} {
		if _, err := j.s.Mail.Post(ctx, "parent", joinEnvelope("join-"+j.channel, j.channel, "orders")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := producer.Mail.Post(ctx, "#web", channelNotify("to-web", "web", "orders", "for web")); err != nil {
		t.Fatal(err)
	}
	if _, err := producer.Mail.Post(ctx, "#mobile", channelNotify("to-mobile", "mobile", "orders", "for mobile")); err != nil {
		t.Fatal(err)
	}
	if posted, err := producer.Mail.Post(ctx, string(plain.Meta.ID), inbox.New("to-plain", "for no channel", inbox.Metadata{Type: inbox.Notify, Topic: "orders"})); err != nil || !posted.Queued {
		t.Fatalf("plain notify: %+v %v", posted, err)
	}
	for _, want := range []struct {
		s    NativeSession
		text string
	}{{web, "for web"}, {mobile, "for mobile"}, {plain, "for no channel"}} {
		got := waitTopicMessages(t, want.s, 1)
		// Whatever else is due goes now, so a copy that crossed channels is here to see.
		h.srv.topics.drainDueForTest(t, time.Now().Add(time.Minute))
		got = topicMessages(t, want.s)
		if len(got) != 1 || got[0].Text() != want.text {
			t.Fatalf("%s got %+v", want.text, got)
		}
	}
	if _, err := producer.Mail.Post(ctx, "#nobody", channelNotify("to-nobody", "nobody", "orders", "x")); err == nil || !strings.Contains(err.Error(), "nobody this session may notify") {
		t.Fatalf("empty channel: %v", err)
	}
	listed := rpc[ListChannelsResult](t, h.client("person"), "channels.list", ListChannelsParams{ProjectID: producer.Meta.ProjectID})
	if len(listed.Channels) != 2 || listed.Channels[0].Name != "mobile" || listed.Channels[1].Name != "web" {
		t.Fatalf("channels: %+v", listed)
	}
}

// Joining past a channel's bounds is refused for good, and a member already in
// one can always take another topic there.
func TestChannelJoinPastItsBoundIsRefused(t *testing.T) {
	h, n, producer, member := artifactFamily(t)
	ctx := context.Background()
	outsider, _ := spawned(t, n, producer, "outsider")
	t.Cleanup(func() { n.release(outsider.Meta.ID) })
	rules := &ruleList{}
	rules.set("peer parent subscribe:* allow")
	h.srv.cfg.Policy = rules.engine
	store := h.srv.cfg.ProjectArtifacts
	project := string(producer.Meta.ProjectID)
	if _, err := member.Mail.Post(ctx, "parent", joinEnvelope("join", "web", "orders")); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < artifacts.ChannelMemberLimit; i++ {
		sub := artifacts.Subscription{Subscriber: fmt.Sprintf("other-%d", i), Producer: string(producer.Meta.ID), Channel: "web", Topic: "orders", Message: "m"}
		if _, _, err := store.Subscribe(ctx, project, sub, false, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := member.Mail.Post(ctx, "parent", joinEnvelope("join-more", "web", "billing")); err != nil {
		t.Fatalf("a member's second topic: %v", err)
	}
	_, err := outsider.Mail.Post(ctx, "parent", joinEnvelope("join-full", "web", "orders"))
	if !errors.Is(err, artifacts.ErrChannelFull) || !errors.Is(err, errDeliveryFinal) {
		t.Fatalf("join past the bound: %v", err)
	}
	// Another channel still has room for it.
	if _, err := outsider.Mail.Post(ctx, "parent", joinEnvelope("join-other", "mobile", "orders")); err != nil {
		t.Fatal(err)
	}
}

// Membership is held in the daemon's project store, so a daemon started again on
// the same home lists the same channels and fans out to the same members.
func TestChannelMembershipSurvivesRestart(t *testing.T) {
	h, _, producer, member := artifactFamily(t)
	ctx := context.Background()
	h.srv.cfg.NotificationWindow = 10 * time.Millisecond
	rules := &ruleList{}
	rules.set("peer parent subscribe:orders allow", "peer child notify:orders allow")
	h.srv.cfg.Policy = rules.engine
	if _, err := member.Mail.Post(ctx, "parent", joinEnvelope("join", "web", "orders")); err != nil {
		t.Fatal(err)
	}
	// What a restarted daemon has: a store opened afresh on the same home.
	h.srv.cfg.ProjectArtifacts = artifacts.NewProjectStore(h.home)
	listed := rpc[ListChannelsResult](t, h.client("person"), "channels.list", ListChannelsParams{ProjectID: producer.Meta.ProjectID})
	if len(listed.Channels) != 1 || listed.Channels[0].Name != "web" || len(listed.Channels[0].Members) != 1 ||
		listed.Channels[0].Members[0].Subscriber != string(member.Meta.ID) || !slices.Equal(listed.Channels[0].Members[0].Topics, []string{"orders"}) {
		t.Fatalf("channels: %+v", listed)
	}
	subs := rpc[ListSubscriptionsResult](t, h.client("person"), "subscriptions.list", ListSubscriptionsParams{ProjectID: producer.Meta.ProjectID})
	if len(subs.Subscriptions) != 1 || subs.Subscriptions[0].Channel != "web" {
		t.Fatalf("subscriptions: %+v", subs)
	}
	posted, err := producer.Mail.Post(ctx, "#web", channelNotify("after", "web", "orders", "still here"))
	if err != nil || posted.Channel == nil || len(posted.Channel.Queued) != 1 {
		t.Fatalf("notify after restart: %+v %v", posted, err)
	}
	waitTopicMessages(t, member, 1)
}

// Only a notify goes to a channel, never urgent, and the message tool sets the
// channel from to.
func TestOnlyANotifyGoesToAChannel(t *testing.T) {
	_, _, producer, _ := artifactFamily(t)
	ctx := context.Background()
	if _, err := producer.Mail.Post(ctx, "#web", inbox.New("chat", "hi", inbox.Metadata{Type: inbox.Chat})); err == nil {
		t.Fatal("a chat went to a channel")
	}
	if _, err := producer.Mail.Post(ctx, "#web", channelNotify("other", "mobile", "orders", "x")); err == nil {
		t.Fatal("to and channel disagree")
	}
	// An empty channel name is not the absence of one.
	if _, err := producer.Mail.Post(ctx, "#", inbox.New("none", "x", inbox.Metadata{Type: inbox.Notify, Topic: "orders"})); err == nil || !strings.Contains(err.Error(), "no channel") {
		t.Fatalf("to #: %v", err)
	}
}

// A remote join past a bound is refused for good, as too_many, so the peer link
// drops it rather than take it again later.
func TestRemoteChannelJoinPastItsBoundIsRefusedNotRetried(t *testing.T) {
	h, producer, _, _, rules := remoteFamilyRules(t)
	ctx := context.Background()
	rules.set("peer broad subscribe:orders allow")
	for i := range artifacts.PeerChannelMemberLimit {
		sub := artifacts.Subscription{Subscriber: fmt.Sprintf("broad/made-up-%d", i), Peer: "broad", PeerKey: "key-broad", Producer: string(producer.Meta.ID), Channel: "web", Topic: "orders", Message: "m"}
		if _, _, err := h.srv.cfg.ProjectArtifacts.Subscribe(ctx, string(producer.Meta.ProjectID), sub, false, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "questioner"}, To: inbox.RemoteSession{Session: string(producer.Meta.ID)}, Envelope: joinEnvelope("join", "web", "orders")}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.srv.TakeRemote(ctx, RemoteInbound{Peer: "broad", PeerKey: "key-broad", Body: body})
	var refusal *RemoteRefusal
	if !errors.As(err, &refusal) || refusal.Reason != RemoteTooMany {
		t.Fatalf("remote join past the bound: %v", err)
	}
}
