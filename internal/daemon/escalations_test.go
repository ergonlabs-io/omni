package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/pairing"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

func TestSessionEscalatesToPersonAcrossRelay(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "sender-device"), pairedDevice(t, "recipient-device")
	pairDevices(t, r.origin, a, b)
	back := startPeerNode(t, b, r.origin, "peer sender-device escalate:release allow\n", true, func(string) replaybackend.Exchange { t.Error("escalation woke a model"); return text("unexpected") })
	front := startPeerNode(t, a, r.origin, "peer recipient-device escalate allow\n", true, func(body string) replaybackend.Exchange {
		if answered(body) {
			return text("person notified")
		}
		return toolCall("message", map[string]any{"to": "recipient-device", "type": "escalate", "text": "Please approve the release\u200b\x1b[2J", "topic": "release", "refs": []string{"https://example.test/release"}, "urgent": true})
	})
	waitConnected(t, front.link, back.link)
	watched := nativeCall[api.WatchResult](t, back.c, "daemon.watch", api.Empty{})
	if len(watched.Escalations) != 0 {
		t.Fatal("nonempty initial watch")
	}
	id, _ := front.session(t, "requester", "ask the person")
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	var notification api.WatchEscalationsParams
	for notification.Added == nil {
		select {
		case n := <-back.c.Notifications():
			if n.Method == api.NotifyRosterEscalations {
				if err := json.Unmarshal(n.Params, &notification); err != nil {
					t.Fatal(err)
				}
			}
		case <-ctx.Done():
			t.Fatalf("no person notification: %s / %s", front.logs, back.logs)
		}
	}
	got := notification.Added
	// A paired device's words are remote content, whatever its daemon says of its session.
	if len(got) != 1 || got[0].Text != "Please approve the release" || got[0].Peer != "sender-device" || !strings.HasPrefix(got[0].From, "sender-device/") || !got[0].Urgent || !got[0].Tainted {
		t.Fatalf("notification: %+v", got)
	}
	listed := nativeCall[api.ListEscalationsResult](t, back.c, "escalations.list", api.Empty{})
	if len(listed.Escalations) != 1 || listed.Escalations[0].ID != got[0].ID {
		t.Fatalf("list: %+v", listed)
	}
	entries := front.waitFor(t, id, logHasNotice("turn_completed"))
	result := toolOutput(entries, "message")
	if result == nil || result.Status != event.ToolCompleted || !strings.Contains(string(result.RawOutput), `"queued":true`) || !strings.Contains(string(result.RawOutput), "Admission is unconfirmed") {
		t.Fatalf("untruthful sender result: %+v", result)
	}
	sessions, err := back.store.List(context.Background(), event.SessionFilter{})
	if err != nil || len(sessions) != 0 || len(back.backend.Requests()) != 0 {
		t.Fatalf("escalation created or ran a session: %+v %v", sessions, err)
	}
}

func TestRemoteEscalationWithoutGrantIsRefusedAndLogged(t *testing.T) {
	p := newRefusalPair(t, "", true)
	p.send(t, "backend-box/person", "escalate", "please notify the person")
	waitUntil(t, "escalation refusal", nativeTimeout, func() bool { _, status := p.back.link.Status(); return status.Refused[api.RemotePolicy] == 1 })
	p.waitLogged(t, `msg="peer message refused" why=policy peer=frontend-box`)
	if got := nativeCall[api.ListEscalationsResult](t, p.back.c, "escalations.list", api.Empty{}); len(got.Escalations) != 0 {
		t.Fatalf("ungranted escalation: %+v", got)
	}
	if got := peerMessagesOn(p.back.entries(t, p.backend)); len(got) != 0 {
		t.Fatalf("refused escalation reached a session: %+v", got)
	}
	// Nothing about a denied person's notification starts a model.
	if len(p.back.backend.Requests()) != 0 {
		t.Fatal("refused escalation woke a model")
	}
}

func TestOlderRelayPeerGetsNoEscalationAndSenderHearsWhy(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "sender-device"), pairedDevice(t, "older-device")
	pairDevices(t, r.origin, a, b, func(o *pairing.Options) { o.MessageVersions = []uint8{1, 2, 3} })
	back := startPeerNode(t, b, r.origin, "peer sender-device escalate allow\n", true, func(string) replaybackend.Exchange { return text("unexpected") })
	front := startPeerNode(t, a, r.origin, "peer older-device escalate allow\n", true, func(body string) replaybackend.Exchange {
		if answered(body) {
			return text("cannot reach that person yet")
		}
		return toolCall("message", map[string]any{"to": "older-device/person", "type": "escalate", "text": "Need your decision"})
	})
	waitConnected(t, front.link, back.link)
	id, _ := front.session(t, "requester", "ask the person")
	entries := front.waitFor(t, id, logHasNotice("turn_completed"))
	result := toolOutput(entries, "message")
	if result == nil || result.Status != event.ToolFailed || !strings.Contains(string(result.RawOutput), "cannot receive an escalation") || !strings.Contains(string(result.RawOutput), "version 3") {
		t.Fatalf("sender result: %+v", result)
	}
	if got := nativeCall[api.ListEscalationsResult](t, back.c, "escalations.list", api.Empty{}); len(got.Escalations) != 0 {
		t.Fatalf("older peer received escalation: %+v", got)
	}
	if _, status := back.link.Status(); status.Delivered != 0 || len(status.Refused) != 0 {
		t.Fatalf("older peer got transport traffic: %+v", status)
	}
	if strings.Contains(front.logs.String(), "peer message sent") {
		t.Fatal("escalation sent to older peer")
	}
}
