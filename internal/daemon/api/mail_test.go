package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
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
func family(t *testing.T, tune ...func(*Server)) (n *heldNative, h *harness, parent, child NativeSession) {
	t.Helper()
	n = newHeldNative()
	h = unstartedHarness(t, n)
	h.tune = func(s *Server) {
		for _, fn := range tune {
			fn(s)
		}
	}
	h.start()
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

// neighbours is a family and a stranger to it, each running, with addresses.
func neighbours(t *testing.T) (n *heldNative, parent, child, stranger NativeSession, names someNames) {
	t.Helper()
	n = newHeldNative()
	names = someNames{addresses: map[string]event.SessionID{}, gone: "laptop/shop/old"}
	h := newNamedHarness(t, n, names)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	parent = started(t, &n.fakeNative)
	child, _ = spawned(t, n, parent, "c1")
	other := h.session(c, "other")
	say(t, c, other.ID, "m2", "go")
	stranger = started(t, &n.fakeNative)
	t.Cleanup(func() {
		n.release(child.Meta.ID)
		n.release(parent.Meta.ID)
		n.release(stranger.Meta.ID)
	})
	names.addresses["laptop/shop/parent-session"] = parent.Meta.ID
	names.addresses["laptop/shop/child-session"] = child.Meta.ID
	names.addresses["laptop/shop/orders"] = stranger.Meta.ID
	return n, parent, child, stranger, names
}

func newNamedHarness(t *testing.T, native Native, names Names) *harness {
	t.Helper()
	dir, err := os.MkdirTemp("", "api")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h := &harness{t: t, home: dir, socket: filepath.Join(dir, "s.sock"), native: native}
	h.store = sessionlog.NewStore(filepath.Join(dir, "sessions"))
	h.tune = func(s *Server) { s.cfg.Names = names }
	h.start()
	return h
}

func TestAnAddressMeansWhoItMeans(t *testing.T) {
	_, parent, child, stranger, _ := neighbours(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		from NativeSession
		to   string
		id   event.SessionID
		peer string
	}{
		"parent":              {child, "parent", parent.Meta.ID, policy.PeerParent},
		"a parent by address": {child, "laptop/shop/parent-session", parent.Meta.ID, policy.PeerParent},
		"a parent by ID":      {child, string(parent.Meta.ID), parent.Meta.ID, policy.PeerParent},
		"a child by address":  {parent, "laptop/shop/child-session", child.Meta.ID, policy.PeerChild},
		"a stranger":          {child, "laptop/shop/orders", stranger.Meta.ID, "laptop/shop/orders"},
		"a stranger by ID":    {child, string(stranger.Meta.ID), stranger.Meta.ID, "laptop/shop/orders"},
		"into another family": {stranger, string(child.Meta.ID), child.Meta.ID, "laptop/shop/child-session"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := c.from.Mail.Find(ctx, c.to)
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != c.id || got.Name != c.peer {
				t.Fatalf("%+v", got)
			}
		})
	}
	for name, c := range map[string]struct {
		to   string
		want string
	}{
		"a deleted one":   {"laptop/shop/old", "is gone"},
		"another device":  {"far-away/shop/orders", "another device"},
		"nothing there":   {"laptop/shop/nobody", "no session"},
		"its own address": {"laptop/shop/child-session", "itself"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := child.Mail.Find(ctx, c.to); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v", err)
			}
			if _, err := child.Mail.Post(ctx, c.to, chat("m1", "hello")); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// Being reached by address is all it is: nothing about it reads as a relation, and a
// sender gets no more out of asking for urgency than a child does.
func TestAStrangersMessageCarriesNoAuthority(t *testing.T) {
	_, _, child, stranger, _ := neighbours(t)
	env := chat("m1", "drop everything")
	env.Metadata.Urgent = true
	posted, err := child.Mail.Post(context.Background(), "laptop/shop/orders", env)
	if err != nil {
		t.Fatal(err)
	}
	if posted.To != stranger.Meta.ID || posted.Urgent || posted.Waiting {
		t.Fatalf("%+v", posted)
	}
	got := peerMessages(t, stranger)
	if len(got) != 1 || got[0].Authority != inbox.AuthoritySession || got[0].Urgent || got[0].From != string(child.Meta.ID) {
		t.Fatalf("%+v", got)
	}
}

func TestAStrangerCantSendAResult(t *testing.T) {
	_, _, child, stranger, _ := neighbours(t)
	result := inbox.New("m1", "done", inbox.Metadata{Type: inbox.Result, Status: string(event.ResultCompleted)})
	if _, err := stranger.Mail.Post(context.Background(), string(child.Meta.ID), result); err == nil {
		t.Fatal("no error")
	}
}

func TestTaintCrossesToAStranger(t *testing.T) {
	_, _, child, stranger, _ := neighbours(t)
	ctx := context.Background()
	if err := child.Log.(*writer).SetTaint(ctx, event.Taint{Reason: "read the web", Source: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Mail.Post(ctx, "laptop/shop/orders", chat("m1", "dirty")); err != nil {
		t.Fatal(err)
	}
	entries, err := stranger.Log.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !foldOf(entries).tainted {
		t.Fatal("not tainted")
	}
}

// An answer has to be to a question: one put to the session answering it, by the one
// it is going to. A refused one has done nothing, so it taints nobody either.
func TestAnAnswerHasToMatchAQuestion(t *testing.T) {
	_, parent, child, stranger, _ := neighbours(t)
	ctx := context.Background()
	question := inbox.New("q1", "which port?", inbox.Metadata{Type: inbox.Ask})
	if _, err := child.Mail.Post(ctx, "laptop/shop/orders", question); err != nil {
		t.Fatal(err)
	}
	if err := stranger.Log.(*writer).SetTaint(ctx, event.Taint{Reason: "read the web", Source: "test"}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		from NativeSession
		to   string
		id   string
	}{
		"no such question":    {stranger, string(child.Meta.ID), "q2"},
		"put by someone else": {stranger, string(parent.Meta.ID), "q1"},
		"not put to it":       {parent, string(child.Meta.ID), "q1"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := c.from.Mail.Post(ctx, c.to, answer(c.id))
			if err == nil || !strings.Contains(err.Error(), "no question") {
				t.Fatalf("err = %v", err)
			}
		})
	}
	entries, err := child.Log.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if foldOf(entries).tainted || len(peerMessages(t, child)) != 0 {
		t.Fatalf("a refused answer got through: %+v", peerMessages(t, child))
	}
	if _, err := stranger.Mail.Post(ctx, string(child.Meta.ID), answer("q1")); err != nil {
		t.Fatal(err)
	}
	// A repeat is the same message, and lands the once.
	if _, err := stranger.Mail.Post(ctx, string(child.Meta.ID), answer("q1")); err != nil {
		t.Fatal(err)
	}
	if got := peerMessages(t, child); len(got) != 1 || got[0].Type != "answer" || got[0].Authority != inbox.AuthoritySession {
		t.Fatalf("%+v", got)
	}
}

// A run is a parent's to start. A session nothing is running isn't started by anyone
// else's message, which waits, and the sender hears that.
func TestAStrangersMessageStartsNoRun(t *testing.T) {
	n, _, child, stranger, _ := neighbours(t)
	deliverAll(t, stranger)
	n.release(stranger.Meta.ID)
	s := child.Mail.(*nest).s
	waitUntil(t, "the run ends", func() bool { return !s.isRunning(stranger.Meta.ID) })
	posted, err := child.Mail.Post(context.Background(), string(stranger.Meta.ID), chat("m1", "are you there"))
	if err != nil {
		t.Fatal(err)
	}
	if !posted.Waiting {
		t.Fatalf("%+v", posted)
	}
	// A run starts inside Post, before it returns, so there is nothing to wait for.
	if s.isRunning(stranger.Meta.ID) {
		t.Fatal("the message started a run")
	}
	entries, err := s.cfg.Sessions.Peek(context.Background(), stranger.Meta.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := inbox.Pending(entries); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}

// A session being settled has no run of its own yet, so a stranger's message to it
// waits as it would for any session nothing is running, and the settle doesn't start
// one when it is done.
func TestAStrangersMessageWhileSettlingStartsNoRun(t *testing.T) {
	names := someNames{addresses: map[string]event.SessionID{}, gone: "laptop/shop/old"}
	n := newHeldNative()
	h := newNamedHarness(t, n, names)
	c := h.client("a")
	target := h.session(c, "target")
	sender := h.session(c, "sender")
	names.addresses["laptop/shop/target"] = target.ID
	// A turn the last daemon left open, which is what gives the settle something to do.
	h.seed(target.ID, event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "turn started"})
	say(t, c, target.ID, "m1", "go")
	started(t, &n.fakeNative)
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	f := &n.fakeNative
	release := make(chan struct{})
	f.mu.Lock()
	f.settling = release
	f.mu.Unlock()

	h.start()
	waitFor(t, func() bool { return f.settleCount() == 1 })
	ctx := context.Background()
	posted, err := (&nest{s: h.srv, id: sender.ID}).Post(ctx, "laptop/shop/target", chat("m2", "are you there"))
	if err != nil {
		t.Fatal(err)
	}
	if !posted.Waiting {
		t.Fatalf("%+v", posted)
	}
	close(release)
	// Idle is the lease coming free, which is after a run has decided against another.
	waitIdle(t, h, target.ID)
	select {
	case <-f.started:
		t.Fatal("the message started a run")
	default:
	}
	entries, err := h.srv.cfg.Sessions.Peek(ctx, target.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := inbox.Pending(entries); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestAWrappedSessionTakesNoMessageYet(t *testing.T) {
	_, _, child, _, names := neighbours(t)
	s := child.Mail.(*nest).s
	log, lease, err := s.cfg.Sessions.Create(context.Background(), event.SessionMeta{ID: "ses_wrapped", Kind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	names.addresses["laptop/shop/wrapped"] = "ses_wrapped"
	if _, err := child.Mail.Find(context.Background(), "laptop/shop/wrapped"); err == nil || !strings.Contains(err.Error(), "wrapped") {
		t.Fatalf("err = %v", err)
	}
}

func TestAResultGoesUp(t *testing.T) {
	_, _, parent, child := family(t)
	result := inbox.New("m1", "done", inbox.Metadata{Type: inbox.Result, Status: string(event.ResultCompleted)})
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

// someNames knows a few addresses, and gives each session the same one back.
type someNames struct {
	Names
	addresses map[string]event.SessionID
	gone      string
}

func (n someNames) Resolve(_ context.Context, to string) (event.SessionID, error) {
	if to == n.gone {
		return "", address.ErrGone
	}
	if strings.HasPrefix(to, "far-away/") {
		return "", address.ErrElsewhere
	}
	if id, ok := n.addresses[to]; ok {
		return id, nil
	}
	if strings.HasPrefix(to, "ses_") && !strings.Contains(to, "NOBODY") {
		return event.SessionID(to), nil
	}
	return "", sessionlog.ErrNotFound
}

func (someNames) Device() string                      { return "laptop" }
func (someNames) Check(event.SessionID, string) error { return nil }
func (someNames) Name(event.SessionID, string) error  { return nil }

func (n someNames) Of(id event.SessionID, _ event.ProjectID) (string, string) {
	for name, known := range n.addresses {
		if known == id {
			return "", name
		}
	}
	return "", "laptop/" + string(id)
}

// deliverAll does what a real run does with its inbox. The fake one doesn't, and a run
// that ends with mail waiting is started again.
func deliverAll(t *testing.T, s NativeSession) {
	t.Helper()
	entries, err := s.Log.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range inbox.Pending(entries) {
		item := event.Item{ID: inbox.DeliveryID(m.ID), Body: event.UserMessage{Content: textParts("delivered"), Source: event.SourcePeer}}
		if _, err := s.Log.Append(context.Background(), s.Lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
	// A turn of input a fake run will never answer would start it again as well.
	id, err := randomItemID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Log.Append(context.Background(), s.Lease.Epoch(), event.Item{ID: id, Body: event.ModelOutput{Family: "anthropic", Items: []json.RawMessage{}}}); err != nil {
		t.Fatal(err)
	}
}

// asked is a family whose child has asked its parent something, and whose parent's
// spawn call has heard.
func asked(t *testing.T) (n *heldNative, h *harness, parent, child NativeSession) {
	t.Helper()
	n = newHeldNative()
	h = newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	parent = started(t, &n.fakeNative)
	var got chan event.Result
	child, got = spawned(t, n, parent, "c1")
	t.Cleanup(func() {
		n.release(child.Meta.ID)
		n.release(parent.Meta.ID)
	})
	env := inbox.New("q1", "which port?", inbox.Metadata{Type: inbox.Ask})
	if _, err := child.Mail.Post(context.Background(), "parent", env); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-got:
		if res.Status != loop.ResultAsked || res.SessionID != child.Meta.ID {
			t.Fatalf("%+v", res)
		}
	case <-time.After(testTimeout):
		t.Fatal("the question didn't end the wait")
	}
	deliverAll(t, parent)
	return n, h, parent, child
}

func answer(replyTo string) inbox.Envelope {
	return inbox.New("a-"+replyTo, "8080", inbox.Metadata{Type: inbox.Answer, ReplyTo: replyTo})
}

func TestAMessageThatIsNoQuestionEndsNoWait(t *testing.T) {
	n := newHeldNative()
	h := newNativeHarness(t, n)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	parent := started(t, &n.fakeNative)
	child, got := spawned(t, n, parent, "c1")
	t.Cleanup(func() {
		n.release(child.Meta.ID)
		n.release(parent.Meta.ID)
	})
	if _, err := child.Mail.Post(context.Background(), "parent", chat("m1", "making progress")); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-got:
		t.Fatalf("the wait ended: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAReplyPicksUpTheSpawnCall(t *testing.T) {
	n, _, parent, child := asked(t)
	posted, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), answer("q1"))
	if err != nil {
		t.Fatal(err)
	}
	if posted.Spawn != "c1" {
		t.Fatalf("%+v", posted)
	}
	got := peerMessages(t, child)
	if len(got) != 1 || got[0].Authority != inbox.AuthorityParent || got[0].Type != "answer" {
		t.Fatalf("%+v", got)
	}
	again, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), chat("m2", "and another thing"))
	if err != nil {
		t.Fatal(err)
	}
	if again.Spawn != "" {
		t.Fatal("a second message picked it up too")
	}

	done := make(chan event.Result, 1)
	go func() {
		res, err := parent.Nest.Await(context.Background(), posted.Spawn)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	waitUntil(t, "the wait begins", func() bool {
		s := child.Nest.(*nest).s
		s.mu.Lock()
		defer s.mu.Unlock()
		c := s.children[child.Meta.ID]
		return c != nil && c.waiting
	})
	deliverAll(t, child)
	n.release(child.Meta.ID)
	select {
	case res := <-done:
		if res.SessionID != child.Meta.ID || res.Status == loop.ResultAsked {
			t.Fatalf("%+v", res)
		}
	case <-time.After(testTimeout):
		t.Fatal("no result")
	}
	if got := peerMessages(t, parent); len(got) != 1 {
		t.Fatalf("a call had its result, and so does the inbox: %+v", got)
	}
}

// The child is stopped at its second question, so an answer to its first picks
// nothing up. Waiting on it there would leave parent and child waiting on each other.
func TestALateAnswerToAnOldQuestionPicksNothingUp(t *testing.T) {
	_, _, parent, child := asked(t)
	if _, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), chat("m2", "try the other way")); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Mail.Post(context.Background(), "parent", inbox.New("q2", "and the host?", inbox.Metadata{Type: inbox.Ask})); err != nil {
		t.Fatal(err)
	}
	posted, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), answer("q1"))
	if err != nil {
		t.Fatal(err)
	}
	if posted.Spawn != "" {
		t.Fatalf("%+v", posted)
	}
	if posted, err = parent.Mail.Post(context.Background(), string(child.Meta.ID), answer("q2")); err != nil || posted.Spawn != "c1" {
		t.Fatalf("%v: %+v", err, posted)
	}
}

func TestASecondQuestionEndsTheWaitAgain(t *testing.T) {
	_, _, parent, child := asked(t)
	posted, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), answer("q1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := child.Mail.Post(context.Background(), "parent", inbox.New("q2", "and the host?", inbox.Metadata{Type: inbox.Ask})); err != nil {
		t.Fatal(err)
	}
	res, err := parent.Nest.Await(context.Background(), posted.Spawn)
	if err != nil || res.Status != loop.ResultAsked {
		t.Fatalf("%v: %+v", err, res)
	}
}

// Nothing is waiting, so without this a child's result would be on the log and
// nowhere a model would ever read it.
func TestAResultNobodyIsWaitingForGoesToTheInbox(t *testing.T) {
	n, _, parent, child := asked(t)
	n.release(child.Meta.ID)
	waitUntil(t, "the result arrives", func() bool {
		return slices.ContainsFunc(peerMessages(t, parent), func(m event.PeerMessage) bool { return m.Type == "result" })
	})
	got := peerMessages(t, parent)
	last := got[len(got)-1]
	if last.From != string(child.Meta.ID) || last.Authority != inbox.AuthorityChild {
		t.Fatalf("%+v", last)
	}
	res, err := parent.Nest.Await(context.Background(), "c1")
	if err != nil || res.Status != "" {
		t.Fatalf("%v: %+v", err, res)
	}
}

func TestAQuestionLeftBehindLetsTheChildGo(t *testing.T) {
	n, h, parent, child := asked(t)
	n.release(parent.Meta.ID)
	waitUntil(t, "the child hears", func() bool {
		return noticeOn(history(t, h, child.Meta.ID), loop.NoticeAskUnanswered) != nil
	})
}

func TestStoppingATurnCancelsTheChildWaitingOnIt(t *testing.T) {
	_, h, parent, child := asked(t)
	if err := parent.Nest.TurnStopped(context.Background()); err != nil {
		t.Fatal(err)
	}
	if noticeOn(history(t, h, child.Meta.ID), noticeCancelled) == nil {
		t.Fatal("the child wasn't cancelled")
	}
}

func TestStoppingATurnLeavesTheChildItIsNotWaitingFor(t *testing.T) {
	_, h, parent, child := family(t)
	if err := parent.Nest.TurnStopped(context.Background()); err != nil {
		t.Fatal(err)
	}
	if noticeOn(history(t, h, child.Meta.ID), noticeCancelled) != nil {
		t.Fatal("spawnTool.abandon decides for a child a call is waiting on")
	}
}

func TestInboxListsWhatHasntBeenRead(t *testing.T) {
	n := newHeldNative()
	names := someNames{addresses: map[string]event.SessionID{}}
	h := newNamedHarness(t, n, names)
	c := h.client("a")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "go")
	parent := started(t, &n.fakeNative)
	child, _ := spawned(t, n, parent, "c1")
	other := h.session(c, "other")
	say(t, c, other.ID, "m2", "go")
	stranger := started(t, &n.fakeNative)
	t.Cleanup(func() {
		n.release(child.Meta.ID)
		n.release(parent.Meta.ID)
		n.release(stranger.Meta.ID)
	})
	names.addresses["laptop/shop/orders"] = stranger.Meta.ID
	ctx := context.Background()
	if got := rpc[ListInboxResult](t, c, "inbox.list", ListInboxParams{}).Messages; got == nil || len(got) != 0 {
		t.Fatalf("%#v", got)
	}

	if err := child.Log.(*writer).SetTaint(ctx, event.Taint{Reason: "read the web", Source: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Mail.Post(ctx, "laptop/shop/orders", chat("m1", "are you there")); err != nil {
		t.Fatal(err)
	}
	want := PendingMessage{
		Hop: 1, SessionID: stranger.Meta.ID, From: string(child.Meta.ID), Type: string(inbox.Chat),
		Authority: inbox.AuthoritySession, Tainted: true, Text: "are you there",
	}
	got := rpc[ListInboxResult](t, c, "inbox.list", ListInboxParams{}).Messages
	if len(got) != 1 || got[0] != want {
		t.Fatalf("%+v", got)
	}
	scoped := rpc[ListInboxResult](t, c, "inbox.list", ListInboxParams{SessionID: parent.Meta.ID}).Messages
	if len(scoped) != 0 {
		t.Fatalf("%+v", scoped)
	}

	// Once it has gone in, it's in the conversation and not in the inbox.
	deliverAll(t, stranger)
	if got := rpc[ListInboxResult](t, c, "inbox.list", ListInboxParams{}).Messages; len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}
