package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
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

// Both variants exercise a real native turn editing a real fake contract file.
// The remote variant uses the existing signed/sealed paired-device relay harness.
func TestOrdersContractEditNotifiesSubscriberAndInvalidatesAnswer(t *testing.T) {
	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "paired-relay"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", "/tmp")
			t.Setenv("HOME", t.TempDir())
			relay := runRelay(t, "", "")
			fd, bd := pairedDevice(t, "front-box"), pairedDevice(t, "back-box")
			pairDevices(t, relay.origin, fd, bd)
			root := folder(t)
			contract := filepath.Join(root, "orders.json")
			if err := os.WriteFile(contract, []byte("{\"status\":201}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var backendAddress atomic.Value
			askHeader := regexp.MustCompile(`Message (msg_[0-9a-f]+) has arrived from (?:the session on another device at |session )(\S+?)\. Its type is ask\.`)
			frontRespond := func(body string) replaybackend.Exchange {
				switch {
				case !answeredCall(body, "ask-orders"):
					return toolCallAs("ask-orders", "message", map[string]any{"to": backendAddress.Load().(string), "type": "ask", "topic": "orders", "text": "What is the orders contract?"})
				case !strings.Contains(body, "The orders contract is 201."):
					return text("waiting for orders answer")
				case !answeredCall(body, "subscribe-orders"):
					return toolCallAs("subscribe-orders", "message", map[string]any{"to": backendAddress.Load().(string), "type": "subscribe", "topic": "orders", "paths": []string{"orders.json", "private.json"}})
				default:
					return text("frontend ready")
				}
			}
			respond := func(body string) replaybackend.Exchange {
				if strings.Contains(body, "frontend-topic") {
					return frontRespond(body)
				}
				if strings.Contains(body, "change-orders-contract") {
					if !answeredCall(body, "read-orders") {
						return toolCallAs("read-orders", "read", map[string]any{"path": contract})
					}
					if !answeredCall(body, "edit-orders") {
						return toolCallAs("edit-orders", "edit", map[string]any{"path": contract, "old_str": "201", "new_str": "202"})
					}
					return text("orders contract updated")
				}
				found := askHeader.FindAllStringSubmatch(body, -1)
				if len(found) > 0 && !answeredCall(body, "answer-orders") {
					last := found[len(found)-1]
					return toolCallAs("answer-orders", "message", map[string]any{"to": last[2], "type": "answer", "reply_to": last[1], "text": "The orders contract is 201."})
				}
				return text("backend ready")
			}
			backRules := "peer * ask:orders allow\npeer * answer:orders allow\npeer * subscribe:orders allow\npeer * notify:orders allow\npeer front-box ask:orders allow\npeer front-box answer:orders allow\npeer front-box subscribe:orders allow\npeer front-box notify:orders allow\npeer front-box read:orders.json allow\n"
			back := startPeerNode(t, bd, relay.origin, backRules, true, respond, func(c *api.Config) {
				c.ProjectArtifacts = artifacts.NewProjectStore(bd.home)
				c.NotificationWindow = 40 * time.Millisecond
			})
			front := back
			if remote {
				front = startPeerNode(t, fd, relay.origin, "peer back-box ask:orders allow\npeer back-box answer:orders allow\npeer back-box subscribe:orders allow\npeer back-box notify:orders allow\n", true, frontRespond, func(c *api.Config) {
					c.ProjectArtifacts = artifacts.NewProjectStore(fd.home)
					c.NotificationWindow = 40 * time.Millisecond
				})
				waitConnected(t, front.link, back.link)
			}
			backend := nativeCall[api.SessionResult](t, back.c, "session.create", api.CreateSessionParams{ClientMsgID: "backend", Path: root, Name: "backend", Model: "claude-test", Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "backend-topic"}}}}).Session
			back.waitFor(t, backend.ID, func(entries []event.Entry) bool { return back.modelSaw("backend-topic") })
			_, addr := back.names.Of(backend.ID, backend.ProjectID)
			if remote {
				addr = as(t, addr, "back-box")
			}
			backendAddress.Store(addr)
			frontPath := root
			if remote {
				frontPath = folder(t)
			}
			frontend := nativeCall[api.SessionResult](t, front.c, "session.create", api.CreateSessionParams{ClientMsgID: "frontend", Path: frontPath, Name: "frontend", Model: "claude-test", Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "frontend-topic"}}}}).Session
			front.waitFor(t, frontend.ID, func(entries []event.Entry) bool { return front.modelSaw(`expires_at`) })
			listed := nativeCall[api.ListSubscriptionsResult](t, back.c, "subscriptions.list", api.ListSubscriptionsParams{ProjectID: backend.ProjectID})
			if len(listed.Subscriptions) != 1 {
				t.Fatalf("subscriptions: %+v", listed)
			}
			sub := listed.Subscriptions[0]
			if remote && (len(sub.Paths) != 1 || sub.Paths[0] != "orders.json") {
				t.Fatalf("remote read grant widened: %+v", sub)
			}
			if sub.Subscriber == "" || sub.ExpiresAt.IsZero() {
				t.Fatalf("missing daemon result: %+v", sub)
			}
			var producer string
			for _, m := range peerMessagesOn(front.entries(t, frontend.ID)) {
				if m.Type == "answer" {
					producer = m.From
				}
			}
			if producer == "" {
				t.Fatal("no stored live answer")
			}
			store := artifacts.NewProjectStore(front.dev.home)
			before, err := store.Read(string(frontend.ProjectID), "received/"+producer+"/orders")
			if err != nil || before.Stale {
				t.Fatalf("initial answer: %+v %v", before, err)
			}
			// A fresh backend session in the same project performs the human-requested
			// edit. The subscribed producer retains its peer taint and all its safeguards.
			editor := nativeCall[api.SessionResult](t, back.c, "session.create", api.CreateSessionParams{ClientMsgID: "editor", Path: root, Name: "editor", Model: "claude-test", Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "change-orders-contract"}}}}).Session
			t.Cleanup(func() {
				if t.Failed() {
					for _, e := range back.entries(t, editor.ID) {
						switch b := e.Item.Body.(type) {
						case event.Diff, event.ToolCall, event.Notice:
							t.Logf("backend %d %s: %+v", e.Seq, e.TurnID, b)
						}
					}
				}
			})
			front.waitFor(t, frontend.ID, peerMessageOfType("notify"))
			content, err := os.ReadFile(contract)
			if err != nil || !strings.Contains(string(content), "202") {
				t.Fatalf("contract edit: %s %v", content, err)
			}
			var got inbox.Envelope
			for _, m := range peerMessagesOn(front.entries(t, frontend.ID)) {
				if m.Type == "notify" {
					if err := json.Unmarshal(m.Body, &got); err != nil {
						t.Fatal(err)
					}
					if remote && !m.SenderTainted {
						t.Fatal("remote notification lost taint")
					}
				}
			}
			if got.Text() != "Contract paths changed: orders.json." {
				t.Fatalf("notice contains more than allowed paths: %+v", got)
			}
			after, err := store.Read(string(frontend.ProjectID), "received/"+producer+"/orders")
			if err != nil || !after.Stale {
				t.Fatalf("answer not invalidated: %+v %v", after, err)
			}
		})
	}
}
