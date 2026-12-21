package loop

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

const askInput = `{"to":"parent","type":"ask","text":"which port?"}`

// fromParent puts a message from the session's parent on the log, as the daemon would.
func (b *bench) fromParent(id, text string, urgent bool) event.ItemID {
	b.t.Helper()
	env := inbox.New(id, text, inbox.Metadata{Type: inbox.Chat, Urgent: urgent})
	return b.logMessage(id, env, event.PeerMessage{From: "ses_parent", Type: "chat", Authority: inbox.AuthorityParent, Urgent: urgent})
}

// answerFromParent puts an answer to a question on the log.
func (b *bench) answerFromParent(id, question, text string) event.ItemID {
	b.t.Helper()
	env := inbox.New(id, text, inbox.Metadata{Type: inbox.Answer, ReplyTo: question})
	return b.logMessage(id, env, event.PeerMessage{From: "ses_parent", Type: "answer", Authority: inbox.AuthorityParent})
}

// fromChild puts a question from a child on the log.
func (b *bench) fromChild(id, text string) event.ItemID {
	b.t.Helper()
	env := inbox.New(id, text, inbox.Metadata{Type: inbox.Ask})
	return b.logMessage(id, env, event.PeerMessage{From: "ses_child", Type: "ask", Authority: inbox.AuthorityChild})
}

func (b *bench) logMessage(id string, env inbox.Envelope, m event.PeerMessage) event.ItemID {
	b.t.Helper()
	body, err := json.Marshal(env)
	if err != nil {
		b.t.Fatal(err)
	}
	m.Body = body
	item := event.Item{ID: event.ItemID("in:" + id), Version: event.Version, Body: m}
	e, err := b.log.Append(context.Background(), b.lease.Epoch(), item)
	if err != nil {
		b.t.Fatal(err)
	}
	b.posted = e.Seq
	return item.ID
}

// waitAsked returns once the child's waiting ask has weighed the log up to seq, so
// that whatever it was going to make of what's there, it has.
func (b *bench) waitAsked(seq uint64) {
	b.t.Helper()
	if !poll(testTimeout, func() bool { return b.running.askScanned.Load() >= seq }) {
		b.t.Fatalf("the ask never weighed entry %d", seq)
	}
}

func waitPosted(t *testing.T, mail *fakeMail) {
	t.Helper()
	select {
	case <-mail.posted:
	case <-time.After(testTimeout):
		t.Fatal("nothing was posted")
	}
}

// asker is a child whose model starts by asking its parent.
func asker(t *testing.T, then ...part) (*bench, *fakeMail, func() error) {
	t.Helper()
	b := newBench(t, reply(call("c1", "message", askInput)), reply(then...), reply(text("another turn")))
	b.parent = true
	mail := &fakeMail{posted: make(chan struct{}, 4)}
	s := b.session()
	s.cfg.Mail = mail
	stop := b.start(s)
	return b, mail, stop
}

// Only the answer to this question ends the wait. One to an earlier question comes
// along like any message, and whatever else the parent says still steers.
func TestAnAnswerToAnotherQuestionLeavesAChildWaiting(t *testing.T) {
	t.Parallel()
	b, mail, stop := asker(t, text("carrying on"))
	defer stop()
	b.say("go")
	waitPosted(t, mail)
	stale := b.answerFromParent("a0", "msg_earlier", "about something else")
	b.waitAsked(b.posted) // the waiting ask has weighed it
	if got := len(b.backend.Requests()); got != 1 {
		t.Fatalf("it went on without hearing: %d requests", got)
	}
	mail.mu.Lock()
	question := mail.sent[0].MessageID
	mail.mu.Unlock()
	id := b.answerFromParent("a1", question, "use 8080")
	b.waitTurns(1)
	entries := b.entries()
	if !delivered(entries, id) {
		t.Fatalf("not delivered:\n%s", dump(entries))
	}
	if got := finalCall(t, entries, "c1"); !strings.Contains(string(got.RawOutput), `"replied":true`) {
		t.Fatalf("%+v", got)
	}
	// It came along behind the turn, where any other message goes.
	if delivered(entries, stale) && slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.ID == inbox.DeliveryID(stale) }) <
		slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.ID == inbox.DeliveryID(id) }) {
		t.Fatalf("the other answer went in first:\n%s", dump(entries))
	}
}

func TestAChildsQuestionHoldsItsTurnUntilItsParentReplies(t *testing.T) {
	t.Parallel()
	b, mail, stop := asker(t, text("carrying on with 8080"))
	defer stop()
	b.say("go")
	waitPosted(t, mail)
	b.waitAsked(1) // the wait is parked on its select
	if got := len(b.backend.Requests()); got != 1 {
		t.Fatalf("it went on without hearing: %d requests", got)
	}
	id := b.fromParent("a1", "use 8080", false)
	b.waitTurns(1)

	entries := b.entries()
	if got := ends(entries); len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if !delivered(entries, id) {
		t.Fatalf("not delivered:\n%s", dump(entries))
	}
	got := finalCall(t, entries, "c1")
	if got.Status != event.ToolCompleted || !strings.Contains(string(got.RawOutput), `"replied":true`) {
		t.Fatalf("%+v", got)
	}
	requests := b.backend.Requests()
	last := string(requests[1])
	result, answer := strings.Index(last, `"tool_result"`), strings.Index(last, "use 8080")
	if result < 0 || answer < result {
		t.Fatalf("the answer has to follow its call's result: %s", last)
	}
	if !strings.Contains(last, "Everything between the") {
		t.Fatalf("the answer isn't fenced: %s", last)
	}
}

// What was already in the inbox can't be the answer, and nothing a child of this
// session sends is its parent's.
func TestOnlyWhatItsParentSaysAfterTheQuestionEndsTheWait(t *testing.T) {
	t.Parallel()
	held := newHeldTool()
	b := newBench(t,
		reply(call("c1", "held", `{}`)),
		reply(call("c2", "message", askInput)),
		reply(text("carrying on")),
		reply(text("the rest")))
	b.parent = true
	mail := &fakeMail{posted: make(chan struct{}, 4)}
	s := b.session()
	s.cfg.Mail = mail
	// A child with nothing to do is over as soon as it runs, so its task is on the log first.
	b.say("go")
	stop := b.startWith(s, held)
	defer stop()
	<-held.entered
	early := b.fromParent("a0", "from before", false)
	close(held.release)
	waitPosted(t, mail)
	child := b.fromChild("q1", "from below")
	b.waitAsked(b.posted)
	if got := len(b.backend.Requests()); got != 2 {
		t.Fatalf("%d requests:\n%s", got, dump(b.entries()))
	}
	answer := b.fromParent("a1", "use 8080", false)
	b.waitTurns(1)
	entries := b.entries()
	if !delivered(entries, answer) {
		t.Fatalf("not delivered:\n%s", dump(entries))
	}
	turnEnd := slices.IndexFunc(entries, func(e event.Entry) bool {
		n, ok := e.Item.Body.(event.Notice)
		return ok && n.Code == NoticeTurnCompleted
	})
	for _, id := range []event.ItemID{early, child} {
		at := slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.ID == inbox.DeliveryID(id) })
		if at >= 0 && at < turnEnd {
			t.Fatalf("%s went in mid-turn:\n%s", id, dump(entries))
		}
	}
}

// admitNest allows so many checks and then refuses.
type admitNest struct {
	spawnNest
	mu        sync.Mutex
	left      int
	stops     int
	err       error
	await     []event.Result
	abandoned []event.ToolCallID
	parked    []event.ApprovalID
	admits    int
}

func (n *admitNest) AdmitCommand(context.Context) (func(), error) { return func() {}, nil }

func (n *admitNest) Parked(_ context.Context, approval event.ApprovalID) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.parked = append(n.parked, approval)
	return nil
}

// waitAdmits returns once the tree's limits have been asked n more times than
// when it was called.
func (n *admitNest) waitAdmits(t *testing.T, more int) {
	t.Helper()
	n.mu.Lock()
	want := n.admits + more
	n.mu.Unlock()
	if !poll(testTimeout, func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.admits >= want
	}) {
		t.Fatalf("the limits were asked fewer than %d more times", more)
	}
}

func (n *admitNest) Admit(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.admits++
	if n.left > 0 {
		n.left--
		return nil
	}
	return n.err
}

func (n *admitNest) Await(context.Context, event.ToolCallID) (event.Result, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	res := n.await[0]
	n.await = n.await[1:]
	return res, nil
}

func (n *admitNest) TurnStopped(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stops++
	return nil
}

func (n *admitNest) Abandon(_ context.Context, call event.ToolCallID) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.abandoned = append(n.abandoned, call)
	return nil
}

func TestTheTreesLimitsEndAWaitNobodyEnds(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "message", askInput)), reply(text("not reached")))
	b.parent = true
	b.limits.AskCheck = time.Millisecond
	b.nest = &admitNest{left: 1, err: &LimitError{Limit: "time", Text: "out of time: finish with what you have"}}
	s := b.session()
	s.cfg.Mail = &fakeMail{}
	// A child with nothing to do is over as soon as it runs, so its task is on the log first.
	b.say("go")
	stop := b.start(s)
	defer stop()
	b.waitTurns(1)
	entries := b.entries()
	if got := finalCall(t, entries, "c1"); !strings.Contains(string(got.RawOutput), "out of time") {
		t.Fatalf("%+v", got)
	}
}

func TestAParentThatLeavesLetsItsChildGoOn(t *testing.T) {
	t.Parallel()
	b, mail, stop := asker(t, text("on my own, then"))
	defer stop()
	b.say("go")
	waitPosted(t, mail)
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), event.Item{ID: "left", Version: event.Version, Body: event.Notice{Code: NoticeAskUnanswered}}); err != nil {
		t.Fatal(err)
	}
	b.waitTurns(1)
	entries := b.entries()
	if got := finalCall(t, entries, "c1"); !strings.Contains(string(got.RawOutput), "without answering") {
		t.Fatalf("%+v", got)
	}
	if got := ends(entries); len(got) != 1 || got[0] != NoticeTurnCompleted {
		t.Fatalf("%v", got)
	}
}

func TestSteeringAChildThatIsWaitingStopsTheWait(t *testing.T) {
	t.Parallel()
	b, mail, stop := asker(t, text("changing course"))
	defer stop()
	b.say("go")
	waitPosted(t, mail)
	id := b.fromParent("a1", "stop that", true)
	// Whether the wait or the interrupt gets there first, the child ends up hearing.
	if !poll(testTimeout, func() bool {
		return slices.ContainsFunc(b.backend.Requests(), func(r []byte) bool { return requestHas(r, "stop that") })
	}) {
		t.Fatalf("never heard:\n%s", dump(b.entries()))
	}
	if !delivered(b.entries(), id) {
		t.Fatal("heard, and still pending")
	}
}

func TestARefusedQuestionWaitsForNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "message", askInput)), reply(text("all right")))
	b.parent = true
	mail := &fakeMail{}
	s := b.session()
	s.cfg.Mail = mail
	s.cfg.Policy = policyOf(t, "peer parent * deny")
	// A child with nothing to do is over as soon as it runs, so its task is on the log first.
	b.say("go")
	stop := b.start(s)
	defer stop()
	b.waitTurns(1)
	if len(mail.sent) != 0 {
		t.Fatal("it was sent")
	}
}

func TestOnlyAChildsQuestionToItsParentWaits(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "message", `{"to":"ses_child","type":"ask","text":"how far along?"}`)), reply(text("asked")))
	s := b.session()
	s.cfg.Mail = &fakeMail{}
	stop := b.start(s)
	defer stop()
	b.say("go")
	b.waitTurns(1)
}

// askingNest is a child that asks as soon as it starts.
type askingNest struct {
	admitNest
	b *bench
}

func (n *askingNest) Spawn(context.Context, Spawn) (event.Result, error) {
	n.b.fromChild("q1", "which port?")
	return event.Result{SessionID: "ses_child", Status: ResultAsked}, nil
}

func TestAParentHearsAQuestionAndItsReplyGoesOnWaiting(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "spawn", `{"task":"t"}`)),
		reply(call("c2", "message", `{"to":"ses_child","type":"answer","reply_to":"q1","text":"8080"}`)),
		reply(text("parent done")))
	nest := &askingNest{b: b}
	// The first is a stale signal: the question it was for went in already.
	nest.await = []event.Result{{SessionID: "ses_child", Status: ResultAsked}, {SessionID: "ses_child", Status: event.ResultCompleted, Summary: "child done"}}
	b.nest = nest
	s := b.session()
	s.cfg.Mail = &fakeMail{spawn: "c1"}
	stop := b.start(s)
	defer stop()
	b.say("go")
	b.waitTurns(1)

	entries := b.entries()
	if got := ends(entries); len(got) != 1 || got[0] != NoticeTurnCompleted {
		t.Fatalf("%v:\n%s", got, dump(entries))
	}
	if got := finalCall(t, entries, "c1"); got.Status != event.ToolCompleted || !strings.Contains(string(got.RawOutput), `"status":"asked"`) {
		t.Fatalf("%+v", got)
	}
	requests := b.backend.Requests()
	if !requestHas(requests[1], "which port?") {
		t.Fatal("the model never heard the question")
	}
	if got := finalCall(t, entries, "c2"); !strings.Contains(string(got.RawOutput), "child done") {
		t.Fatalf("%+v", got)
	}
}

func TestStoppingATurnReachesTheChildrenWaitingOnIt(t *testing.T) {
	t.Parallel()
	held := newHeldTool()
	b := newBench(t, reply(call("c1", "held", `{}`)), reply(text("next")))
	nest := &admitNest{err: nil}
	b.nest = nest
	s := b.session()
	stop := b.startWith(s, held)
	defer stop()
	b.say("go")
	<-held.entered
	b.post("m1", "stop", true)
	b.waitTurns(2)
	nest.mu.Lock()
	defer nest.mu.Unlock()
	if nest.stops != 1 {
		t.Fatalf("%d", nest.stops)
	}
}
