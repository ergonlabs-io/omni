package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func chat(id, text string) inbox.Envelope {
	return inbox.New(id, text, inbox.Metadata{Type: inbox.Chat})
}

func peerMessages(t *testing.T, s NativeSession) []event.PeerMessage {
	t.Helper()
	entries, err := s.Log.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []event.PeerMessage
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.PeerMessage); ok {
			out = append(out, m)
		}
	}
	return out
}

// family is a parent with one child, both running.
func family(t *testing.T) (n *heldNative, h *harness, parent, child NativeSession) {
	t.Helper()
	n = newHeldNative()
	h = newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	parent = started(t, &n.fakeNative)
	child, _ = spawned(t, n, parent, "c1")
	t.Cleanup(func() {
		n.release(child.Meta.ID)
		n.release(parent.Meta.ID)
	})
	return n, h, parent, child
}

func TestAChildReachesItsParent(t *testing.T) {
	_, _, parent, child := family(t)
	posted, err := child.Mail.Post(context.Background(), "parent", chat("m1", "a question"))
	if err != nil {
		t.Fatal(err)
	}
	if posted.To != parent.Meta.ID || posted.Urgent {
		t.Fatalf("%+v", posted)
	}
	got := peerMessages(t, parent)
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	if got[0].From != string(child.Meta.ID) || got[0].Authority != inbox.AuthorityChild || got[0].Type != "chat" {
		t.Fatalf("%+v", got[0])
	}
	var env inbox.Envelope
	if err := json.Unmarshal(got[0].Body, &env); err != nil || env.Text() != "a question" {
		t.Fatalf("%v: %s", err, got[0].Body)
	}
}

func TestAParentCanSteerItsChild(t *testing.T) {
	_, _, parent, child := family(t)
	env := chat("m1", "change of plan")
	env.Metadata.Urgent = true
	posted, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), env)
	if err != nil {
		t.Fatal(err)
	}
	if !posted.Urgent {
		t.Fatal("not urgent")
	}
	got := peerMessages(t, child)
	if len(got) != 1 || got[0].Authority != inbox.AuthorityParent || !got[0].Urgent {
		t.Fatalf("%+v", got)
	}
}

// A child can ask to interrupt all it likes. Its parent's turn is usually waiting on
// it, and stopping that turn would cancel the child.
func TestAChildCantInterruptItsParent(t *testing.T) {
	_, _, parent, child := family(t)
	env := chat("m1", "drop everything")
	env.Metadata.Urgent = true
	posted, err := child.Mail.Post(context.Background(), "parent", env)
	if err != nil {
		t.Fatal(err)
	}
	if posted.Urgent {
		t.Fatal("told it was urgent")
	}
	if got := peerMessages(t, parent); len(got) != 1 || got[0].Urgent {
		t.Fatalf("%+v", got)
	}
}

func TestSendingTheSameMessageTwiceLandsOnce(t *testing.T) {
	_, _, parent, child := family(t)
	for range 2 {
		if _, err := child.Mail.Post(context.Background(), "parent", chat("m1", "once")); err != nil {
			t.Fatal(err)
		}
	}
	if got := peerMessages(t, parent); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestOnlyFamilyCanBeReached(t *testing.T) {
	n, h, parent, child := family(t)
	c := h.client("b")
	other := h.session(c, "other")
	say(t, c, other.ID, "m1", "go")
	stranger := started(t, &n.fakeNative)
	t.Cleanup(func() { n.release(stranger.Meta.ID) })

	for name, try := range map[string]struct {
		from NativeSession
		to   string
		want string
	}{
		"a stranger":          {child, string(stranger.Meta.ID), "no session"},
		"nobody at all":       {child, "ses_NOBODY", "no session"},
		"into another family": {stranger, string(child.Meta.ID), "no session"},
		"itself":              {child, string(child.Meta.ID), "itself"},
		"a top session's up":  {parent, "parent", "no parent"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := try.from.Mail.Post(context.Background(), try.to, chat("m1", "hello"))
			if err == nil || !strings.Contains(err.Error(), try.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	if got := peerMessages(t, stranger); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestAResultGoesUp(t *testing.T) {
	_, _, parent, child := family(t)
	result := inbox.New("m1", "done", inbox.Metadata{Type: inbox.Result, Status: event.ResultCompleted})
	if _, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), result); err == nil {
		t.Fatal("a parent sent its child a result")
	}
	if _, err := child.Mail.Post(context.Background(), "parent", result); err != nil {
		t.Fatal(err)
	}
}

func TestAnIncompleteMessageIsRefusedWhateverSentIt(t *testing.T) {
	_, _, _, child := family(t)
	if _, err := child.Mail.Post(context.Background(), "parent", chat("m1", "")); err == nil {
		t.Fatal("no error")
	}
}

func TestAnEndedSessionTakesNoMessage(t *testing.T) {
	_, h, parent, child := family(t)
	c := h.client("c")
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: child.Meta.ID, ClientMsgID: "stop"})
	_, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), chat("m1", "are you there"))
	if err == nil || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("err = %v", err)
	}
	if got := peerMessages(t, child); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestTaintCrossesWithTheMessage(t *testing.T) {
	_, _, parent, child := family(t)
	ctx := context.Background()
	if _, err := child.Mail.Post(ctx, "parent", chat("m1", "clean")); err != nil {
		t.Fatal(err)
	}
	entries, err := parent.Log.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if foldOf(entries).tainted {
		t.Fatal("tainted by an untainted sender")
	}

	if err := child.Log.(*writer).SetTaint(ctx, event.Taint{Reason: "read the web", Source: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Mail.Post(ctx, "parent", chat("m2", "dirty")); err != nil {
		t.Fatal(err)
	}
	entries, err = parent.Log.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !foldOf(entries).tainted {
		t.Fatal("not tainted")
	}
	// The taint has to be there before the message can be read.
	taint := slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.Kind() == event.KindTaint })
	dirty := slices.IndexFunc(entries, func(e event.Entry) bool {
		m, ok := e.Item.Body.(event.PeerMessage)
		return ok && strings.Contains(string(m.Body), "dirty")
	})
	if taint < 0 || taint > dirty {
		t.Fatalf("taint at %d, message at %d", taint, dirty)
	}
}

// A session that nothing is running is started by a message, and a run that finds
// nothing to do leaves it for the next one.
func TestAMessageStartsASessionWithNoRun(t *testing.T) {
	n, _, parent, child := family(t)
	n.release(child.Meta.ID)
	n.mu.Lock()
	n.released[child.Meta.ID] = make(chan struct{})
	n.mu.Unlock()
	if _, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), chat("m1", "one more thing")); err != nil {
		t.Fatal(err)
	}
	again := started(t, &n.fakeNative)
	if again.Meta.ID != child.Meta.ID {
		t.Fatalf("started %s", again.Meta.ID)
	}
}

// goneNames knows one address, and it's gone.
type goneNames struct {
	Names
	gone string
}

func (n goneNames) Resolve(_ context.Context, to string) (event.SessionID, error) {
	if to == n.gone {
		return "", address.ErrGone
	}
	return "", sessionlog.ErrNotFound
}

func TestASenderHearsAnAddressIsGone(t *testing.T) {
	s := &Server{cfg: Config{Names: goneNames{gone: "laptop/shop/old"}}}
	refused := errors.New("no session that this one can reach")
	if err := s.goneOr(context.Background(), "laptop/shop/old", refused); err == nil || !strings.Contains(err.Error(), "is gone") {
		t.Errorf("a deleted address: %v", err)
	}
	if err := s.goneOr(context.Background(), "laptop/shop/new", refused); !errors.Is(err, refused) {
		t.Errorf("anything else: %v", err)
	}
}
