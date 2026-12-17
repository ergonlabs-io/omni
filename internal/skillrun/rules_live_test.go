package skillrun

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A step the browser classes above what the plan declares isn't taken: the run stops
// and asks, on the session's log, as any question there is asked. No is a stop, and
// nothing was sent. Yes takes it, and the step is then asked about as it is.
func TestClassAboveDeclaredStopsAndAsks(t *testing.T) {
	r := newRig(t)
	plan := func() *Plan {
		p := portfolioPlan()
		p.Steps[4].Class = "navigate" // "Show" is a GET form's button, which the browser classes submit
		return r.bind(p, personAccount)
	}
	isClass := func(q event.ApprovalRequest) bool { return strings.Contains(q.Title, "recorded as a step that would") }

	t.Run("no", func(t *testing.T) {
		b := &broker{}
		origin := r.site(b)
		tr := r.start(origin)
		tr.gate.answer = func(q event.ApprovalRequest) event.ApprovalOption {
			if isClass(q) {
				return event.RejectOnce
			}
			return event.AllowOnce
		}
		res := tr.run(plan(), origin, nil)
		if res.Outcome != Stopped || res.StopKind != StopClass {
			t.Fatalf("%s %s %s", res.Outcome, res.StopKind, res.StopWhy)
		}
		s5 := res.Steps[4]
		if s5.Outcome != NotExecuted || s5.Driver != event.ClassSubmit || s5.Declared != event.ClassNavigate {
			t.Errorf("s5 %+v", s5)
		}
		if b.hit("/accounts/"+personAccount+"/holdings") != 1 {
			t.Errorf("the form was sent: %d loads of holdings", b.hit("/accounts/"+personAccount+"/holdings"))
		}
		// The question is on the log, as the approval path reads one.
		var onLog *event.ApprovalRequest
		for _, item := range tr.sink.all() {
			if q, ok := item.Body.(event.ApprovalRequest); ok && isClass(q) {
				onLog = &q
			}
		}
		if onLog == nil {
			t.Fatal("the class question isn't on the log")
		}
		if onLog.ReasonCode != event.ReasonPolicy || len(onLog.Options) != 2 || onLog.ApprovalID == "" || onLog.ToolCallID == "" {
			t.Errorf("question %+v", onLog)
		}
		t.Logf("asked: %s", onLog.Title)
	})

	t.Run("yes", func(t *testing.T) {
		b := &broker{}
		origin := r.site(b)
		tr := r.start(origin)
		res := tr.run(plan(), origin, nil)
		if res.Outcome != Passed {
			t.Fatalf("%s %s %s", res.Outcome, res.StopKind, res.StopWhy)
		}
		if s5 := res.Steps[4]; s5.Outcome != ConfirmedExecuted || s5.Driver != event.ClassSubmit {
			t.Errorf("s5 %+v", s5)
		}
	})
}

// The questions a practice run asks: typing, and the GET form's button,
// which is worded as what the interceptor does rather than as a send that can't be
// taken back.
func TestPracticePromptWording(t *testing.T) {
	r := newRig(t)
	b := &broker{}
	origin := r.site(b)
	tr := r.start(origin)
	res := tr.run(r.bind(portfolioPlan(), personAccount), origin, nil)
	if res.Outcome != Passed {
		t.Fatalf("%s %s", res.Outcome, res.StopWhy)
	}
	var submit, typed *event.ApprovalRequest
	for _, q := range tr.gate.questions() {
		t.Logf("asked: %s", q.Title)
		if a := q.Subject.Action; a != nil {
			if a.Tier != event.TierPractice {
				t.Errorf("tier %q", a.Tier)
			}
			q := q
			switch a.Class {
			case event.ClassSubmit:
				submit = &q
			case event.ClassType:
				typed = &q
			}
		}
	}
	if submit == nil || typed == nil {
		t.Fatal("the submit and the typing weren't asked about")
	}
	if !strings.Contains(submit.Title, "The practice browser blocks it before it is sent, unless it is a GET.") || strings.Contains(submit.Title, "may not be possible to take back") {
		t.Errorf("submit worded %q", submit.Title)
	}
	// The model's typed words are never the page's: they could carry a file it read.
	if !strings.Contains(submit.Title, "in the practice browser") || typed.Subject.Action.Flow != event.FlowCrossOrigin {
		t.Errorf("typed %+v", typed.Subject.Action)
	}
}

// A live run's journal: every step started before it was sent, and ended with the
// outcome the result has.
func TestRunJournal(t *testing.T) {
	r := newRig(t)
	b := &broker{v: variant{autosave: true}}
	origin := r.site(b)
	tr := r.start(origin)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	res := tr.run(r.bind(portfolioPlan(), personAccount), origin, j)
	j.Close()
	got, err := Recover(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(res.Steps) {
		t.Fatalf("journal %v, result %v", got, res.Steps)
	}
	for i, g := range got {
		if !g.Ended || g.StepID != res.Steps[i].StepID || g.Outcome != res.Steps[i].Outcome {
			t.Errorf("journal %+v, result %+v", g, res.Steps[i])
		}
	}
}
