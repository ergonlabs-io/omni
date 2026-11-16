package ledger_test

import (
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

func TestFromLogAttributesOnlyTheTurnAnAuthenticatedAskStarts(t *testing.T) {
	var entries []event.Entry
	add := func(turn string, id event.ItemID, body event.Body) {
		entries = append(entries, event.Entry{Seq: uint64(len(entries) + 1), SessionID: "s", TurnID: event.TurnID(turn), Item: event.Item{ID: id, Body: body}})
	}
	ask := func(id, peer string, quiet bool) {
		add("", event.ItemID(id), event.PeerMessage{PeerKey: peer, From: "device/project/session", Authority: inbox.AuthorityPeer, Type: "ask", Quiet: quiet})
		add("", inbox.DeliveryID(event.ItemID(id)), event.UserMessage{Source: event.SourcePeer})
	}
	start := func(turn string) { add(turn, event.ItemID(turn), event.Notice{Code: "turn_started"}) }
	call := func(turn, id string) { add(turn, event.ItemID(id), event.ModelCall{ProjectionVersion: 1}) }
	ask("first", "key-a", false)
	start("remote")
	call("remote", "one")
	// Mail arriving during a turn is not its cause, nor delivered yet.
	add("", "waiting", event.PeerMessage{PeerKey: "key-b", Authority: inbox.AuthorityPeer, Type: "ask"})
	call("remote", "retry")
	add("", "human", event.UserMessage{Source: event.SourceHuman})
	start("local")
	call("local", "two")
	ask("quiet", "key-a", true)
	start("quiet-turn")
	call("quiet-turn", "three")
	ask("a", "key-a", false)
	ask("b", "key-b", false)
	start("mixed")
	call("mixed", "four")
	ask("old", "", false)
	start("legacy")
	call("legacy", "five")
	rows := ledger.FromLog(entries)
	want := []string{"key-a", "key-a", "", "", "", ""}
	if len(rows) != len(want) {
		t.Fatalf("rows: %+v", rows)
	}
	for i, row := range rows {
		if row.Peer != want[i] || row.Turn == "" || row.Source != "session_turn" {
			t.Errorf("row %d: peer=%q turn=%q source=%q; want peer %q", i, row.Peer, row.Turn, row.Source, want[i])
		}
	}
}
