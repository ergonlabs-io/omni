package api

import (
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// Everything in a history that names a seq has to go on meaning that one, and a
// grant the copy had kept could undo one made after it, as the latest wins.
func TestAForkCopiesNoGrants(t *testing.T) {
	grant := func(seq uint64, access event.FolderAccess) event.Entry {
		return event.Entry{Seq: seq, Item: event.Item{ID: event.ItemID("g"), Body: event.FolderGrant{Path: "/x", Access: access}}}
	}
	message := event.Entry{Seq: 2, Item: event.Item{ID: "m", Body: event.UserMessage{}}}
	history := []event.Entry{grant(1, event.AccessRW), message, grant(3, event.AccessRW)}
	before := slices.Clone(history)

	copied := withoutGrants(history)
	if !slices.EqualFunc(history, before, func(a, b event.Entry) bool { return a.Seq == b.Seq && a.Item.ID == b.Item.ID }) || history[0].Item.Body == nil {
		t.Fatal("the parent's history changed")
	}
	if _, ok := history[0].Item.Body.(event.FolderGrant); !ok {
		t.Fatal("the parent's history changed")
	}
	if len(copied) != len(history) {
		t.Fatalf("%d entries", len(copied))
	}
	for i, e := range copied {
		if e.Seq != history[i].Seq || e.Item.ID != history[i].Item.ID {
			t.Fatalf("entry %d moved: %+v", i, e)
		}
	}
	if got := project.WithGrants([]event.Folder{{Path: "/x", Access: event.AccessRO}}, copied); got[0].Access != event.AccessRO {
		t.Fatalf("%+v", got)
	}
	if n, ok := copied[0].Item.Body.(event.Notice); !ok || n.Code != noticeGrantLeft {
		t.Fatalf("%+v", copied[0])
	}
}
