package ledger

import (
	"github.com/ergonlabs-io/omni/internal/event"
)

// PeersByTurn identifies turns started solely by non-quiet asks from one
// authenticated device. Receipt alone isn't delivery. A human input, another
// trigger, or asks from multiple devices leaves the turn unattributed; costs
// cannot honestly be split without further evidence. Deliveries inside a turn
// (for a waiting tool) are context, not the cause of a subsequent turn. A present
// empty value explicitly marks local/mixed input; an absent turn may inherit its
// spawning task. Parent/system instructions do not override that inheritance.
func PeersByTurn(entries []event.Entry) map[event.TurnID]string {
	peers := map[event.TurnID]string{}
	mail := map[event.ItemID]event.PeerMessage{}
	pending := map[string]bool{}
	other := false
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.PeerMessage:
			// inbox.DeliveryID's durable item name. Ledger stays below inbox
			// in the dependency graph, so it reads that wire form directly.
			mail["delivered:"+e.Item.ID] = b
		case event.UserMessage:
			if e.TurnID != "" || b.Source == event.SourceSystem || b.Source == event.SourceParent {
				continue
			}
			if b.Source != event.SourcePeer {
				other = true
				continue
			}
			m, ok := mail[e.Item.ID]
			if ok && m.Quiet {
				continue
			}
			if ok && m.Authority == "peer" && m.Type == "ask" && m.PeerKey != "" {
				pending[m.PeerKey] = true
			} else {
				other = true
			}
		case event.Notice:
			switch b.Code {
			case event.NoticeForked:
				clear(peers)
				clear(mail)
				clear(pending)
				other = false
			case "turn_started":
				if other || len(pending) > 0 {
					peers[e.TurnID] = ""
				}
				if !other && len(pending) == 1 {
					for peer := range pending {
						peers[e.TurnID] = peer
					}
				}
				clear(pending)
				other = false
			}
		}
	}
	return peers
}
