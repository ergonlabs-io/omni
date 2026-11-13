package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

func stopEnvelope(id string) inbox.Envelope {
	return inbox.New(id, "", inbox.Metadata{Type: inbox.Stop})
}

// interruptsOn is the text of each interrupt on a log.
func interruptsOn(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == noticeInterrupt {
			out = append(out, n.Text)
		}
	}
	return out
}

// A parent's stop is a person's stop of its child's part of the tree: an interrupt
// on the child's log and on every log below it, saying who stopped it, and nothing in
// anyone's inbox.
func TestAParentStopsItsChildAndWhatIsBelowIt(t *testing.T) {
	n, h, parent, child := family(t)
	grandchild := background(t, n, child, "c2", event.WakeOnResult)
	t.Cleanup(func() { n.release(grandchild.Meta.ID) })

	posted, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), stopEnvelope("s1"))
	if err != nil {
		t.Fatal(err)
	}
	if posted.To != child.Meta.ID || !slices.Equal(posted.Stopped, []event.SessionID{child.Meta.ID, grandchild.Meta.ID}) {
		t.Fatalf("%+v", posted)
	}
	want := ParentStopText + " " + string(parent.Meta.ID)
	for _, id := range posted.Stopped {
		entries := history(t, h, id)
		if got := interruptsOn(entries); !slices.Equal(got, []string{want}) {
			t.Fatalf("%s: interrupts %q", id, got)
		}
		if got := messagesOn(entries); len(got) != 0 {
			t.Fatalf("%s: a stop went in as mail: %+v", id, got)
		}
	}
	if got := interruptsOn(history(t, h, parent.Meta.ID)); len(got) != 0 {
		t.Fatalf("the parent stopped itself: %q", got)
	}

	// The same stop again lands once.
	if _, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), stopEnvelope("s1")); err != nil {
		t.Fatal(err)
	}
	if got := interruptsOn(history(t, h, child.Meta.ID)); len(got) != 1 {
		t.Fatalf("interrupts %q", got)
	}
}

// Only a parent stops anyone, and only its own children, whatever policy would say:
// policy is asked before Post, and a stranger reached by its address can be allowed
// there (the bench's run home allows every peer).
func TestOnlyAParentCanStopAndOnlyItsOwnChildren(t *testing.T) {
	n, parent, child, stranger, _ := neighbours(t)
	grandchild := background(t, n, child, "c2", event.WakeOnResult)
	t.Cleanup(func() { n.release(grandchild.Meta.ID) })
	strangersChild, _ := spawned(t, n, stranger, "c9")
	t.Cleanup(func() { n.release(strangersChild.Meta.ID) })

	for name, try := range map[string]struct {
		from NativeSession
		to   string
		want string
	}{
		"its parent":             {child, "parent", "only stop its own children"},
		"its parent by ID":       {child, string(parent.Meta.ID), "only stop its own children"},
		"a stranger":             {parent, "laptop/shop/orders", "only stop its own children"},
		"a stranger's child":     {parent, string(strangersChild.Meta.ID), "only stop its own children"},
		"a grandchild, directly": {parent, string(grandchild.Meta.ID), "only stop its own children"},
		"from a stranger":        {stranger, "laptop/shop/child-session", "only stop its own children"},
		"itself":                 {child, string(child.Meta.ID), "itself"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := try.from.Mail.Post(context.Background(), try.to, stopEnvelope("s-"+name))
			if err == nil || !strings.Contains(err.Error(), try.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	for _, s := range []NativeSession{parent, child, grandchild, stranger, strangersChild} {
		entries, err := s.Log.Read(context.Background(), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := interruptsOn(entries); len(got) != 0 {
			t.Fatalf("%s was stopped: %q", s.Meta.ID, got)
		}
	}
}

// A child that has ended has nothing to stop, and the parent hears that.
func TestStoppingAnEndedChildSaysSo(t *testing.T) {
	_, h, parent, child := family(t)
	c := h.client("b")
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: child.Meta.ID, ClientMsgID: "x"})
	_, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), stopEnvelope("s1"))
	if err == nil || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("err = %v", err)
	}
}
