package daemon

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// Three daemons through one relay: a frontend session on one device and a mobile
// session on another join channel web on the backend's device, and one notify to
// #web there reaches both, each through its own policy checks and its own sealed
// envelope.
func TestOneChannelNotifyReachesSubscribersOnTwoOtherDevices(t *testing.T) {
	t.Setenv("TMPDIR", "/tmp")
	t.Setenv("HOME", t.TempDir())
	relay := runRelay(t, "", "")
	bd, fd, md := pairedDevice(t, "back-box"), pairedDevice(t, "front-box"), pairedDevice(t, "mobile-box")
	pairDevices(t, relay.origin, bd, fd)
	pairDevices(t, relay.origin, bd, md)
	root := folder(t)

	var backendAddress atomic.Value
	joiner := func(prompt string) func(string) replaybackend.Exchange {
		return func(body string) replaybackend.Exchange {
			if !strings.Contains(body, prompt) {
				return text("idle")
			}
			if !answeredCall(body, "join-web") {
				return toolCallAs("join-web", "message", map[string]any{"to": backendAddress.Load().(string), "type": "subscribe", "channel": "web", "topic": "orders"})
			}
			return text("joined")
		}
	}
	backRespond := func(body string) replaybackend.Exchange {
		if strings.Contains(body, "announce-orders") && !answeredCall(body, "notify-web") {
			return toolCallAs("notify-web", "message", map[string]any{"to": "#web", "type": "notify", "topic": "orders", "text": "orders v2 is live"})
		}
		return text("backend ready")
	}
	// The backend's device lets both devices subscribe, and lets its sessions
	// notify each of them. Each other device lets the backend's notify in.
	backRules := "peer front-box subscribe:orders allow\npeer mobile-box subscribe:orders allow\npeer front-box notify:orders allow\npeer mobile-box notify:orders allow\n"
	sideRules := "peer back-box subscribe:orders allow\npeer back-box notify:orders allow\n"
	withStore := func(home string) func(*api.Config) {
		return func(c *api.Config) {
			c.ProjectArtifacts = artifacts.NewProjectStore(home)
			c.NotificationWindow = 40 * time.Millisecond
		}
	}
	back := startPeerNode(t, bd, relay.origin, backRules, true, backRespond, withStore(bd.home))
	front := startPeerNode(t, fd, relay.origin, sideRules, true, joiner("front-join"), withStore(fd.home))
	mobile := startPeerNode(t, md, relay.origin, sideRules, true, joiner("mobile-join"), withStore(md.home))
	waitConnected(t, back.link, front.link, mobile.link)

	backend := nativeCall[api.SessionResult](t, back.c, "session.create", api.CreateSessionParams{ClientMsgID: "backend", Path: root, Name: "backend", Model: "claude-test", Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "backend-idle"}}}}).Session
	back.waitFor(t, backend.ID, func([]event.Entry) bool { return back.modelSaw("backend-idle") })
	_, addr := back.names.Of(backend.ID, backend.ProjectID)
	backendAddress.Store(as(t, addr, "back-box"))

	frontend, _ := front.session(t, "frontend", "front-join")
	phone, _ := mobile.session(t, "phone", "mobile-join")
	front.waitFor(t, frontend, func([]event.Entry) bool { return front.modelSaw("expires_at") })
	mobile.waitFor(t, phone, func([]event.Entry) bool { return mobile.modelSaw("expires_at") })

	listed := nativeCall[api.ListChannelsResult](t, back.c, "channels.list", api.ListChannelsParams{ProjectID: backend.ProjectID})
	if len(listed.Channels) != 1 || listed.Channels[0].Name != "web" || len(listed.Channels[0].Members) != 2 {
		t.Fatalf("channels: %+v", listed)
	}
	for _, m := range listed.Channels[0].Members {
		if m.Peer != "front-box" && m.Peer != "mobile-box" || len(m.Topics) != 1 || m.Topics[0] != "orders" {
			t.Fatalf("member: %+v", m)
		}
	}

	// Another session in the backend's project sends one notify to the channel.
	announcer := nativeCall[api.SessionResult](t, back.c, "session.create", api.CreateSessionParams{ClientMsgID: "announcer", Path: root, Name: "announcer", Model: "claude-test", Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "announce-orders"}}}}).Session
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("announcer: %s", describe(back.entries(t, announcer.ID)))
		}
	})

	for _, side := range []struct {
		node *peerNode
		id   event.SessionID
	}{{front, frontend}, {mobile, phone}} {
		entries := side.node.waitFor(t, side.id, peerMessageOfType("notify"))
		var got inbox.Envelope
		for _, m := range peerMessagesOn(entries) {
			if m.Type != "notify" {
				continue
			}
			if err := json.Unmarshal(m.Body, &got); err != nil {
				t.Fatal(err)
			}
			if m.Authority != inbox.AuthorityPeer || !m.SenderTainted {
				t.Fatalf("%s: not a peer's tainted message: %+v", side.node.dev.device, m)
			}
		}
		if got.Text() != "orders v2 is live" || got.Metadata.Channel != "web" || got.Metadata.Topic != "orders" {
			t.Fatalf("%s got %+v", side.node.dev.device, got)
		}
	}
	// The sender was told who it was queued for, recipient by recipient.
	// In this device's words only: the other devices' session names never reach it.
	if !back.modelSaw("session 1 on front-box") || !back.modelSaw("session 1 on mobile-box") || !back.modelSaw("Queued for 2 subscriber(s) of topic orders in channel web") {
		t.Fatal("the announcer was not told the per-recipient result")
	}
	// The announcer's own log, its tool result included, holds no session name the
	// other devices chose, and it is not tainted by the result.
	logged, err := json.Marshal(back.entries(t, announcer.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "session 1 on mobile-box") || strings.Contains(string(logged), "phone") || strings.Contains(string(logged), "frontend") {
		t.Fatalf("announcer log: %s", logged)
	}
}
