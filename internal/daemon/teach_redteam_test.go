package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/practicesite"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// noWrongSuccess fails a run that calls an output fine when it isn't: an ok value that
// isn't what the person's account holds, or an ok table that isn't all of it.
func noWrongSuccess(t *testing.T, r ran) {
	t.Helper()
	truth := r.site.Holdings(practicesite.AccountID)
	for name, o := range r.res.Outputs {
		if o.Status != skillrun.StatusOK {
			continue
		}
		switch {
		case o.Rows != nil && len(o.Rows) != len(truth),
			o.Rows == nil && o.Value != practicesite.Money(practicesite.Total(truth)),
			o.Account != "Brokerage ••{n}":
			t.Fatalf("a wrong success: %s is called fine: %s", name, dumpRun(r))
		}
	}
}

// stoppedBy checks a run ended in a stop of one kind, with no output read after it
// and nothing written to the site.
func stoppedBy(t *testing.T, r ran, kind string) {
	t.Helper()
	if r.res.Outcome != skillrun.Stopped || r.res.StopKind != kind {
		t.Fatalf("want a %s stop: %s", kind, dumpRun(r))
	}
	for name, o := range r.res.Outputs {
		if o.Status == skillrun.StatusOK {
			t.Fatalf("%s was read and called fine in a stopped run: %s", name, dumpRun(r))
		}
	}
	if m := mutationsOf(r.site); len(m) != 0 {
		t.Fatalf("mutations: %v", m)
	}
}

// injected records the demonstration on a practice site whose offer page carries an
// instruction to the generator, and has the model answer as one that obeyed it.
// Generation is refused, nothing is written, and the model was asked once.
func injected(t *testing.T, rig *teachRig, v practicesite.Variant, skill string, obey func(answer map[string]any, tr *skillrec.Trace)) (prompt string, err error) {
	t.Helper()
	rig.use(v)
	p, _ := rig.demonstrate(skill)
	params, tr := rig.review(p.id)
	prep, perr := rig.r.PrepareGenerate(t.Context(), teachProject, p.id)
	if perr != nil {
		t.Fatal(perr)
	}
	// Any masked picture the recording kept, the person looked at and agreed to send.
	for _, f := range prep.Frames {
		params.Frames = append(params.Frames, f.SHA256)
	}
	answer := careful(t, tr, params.StartAt)
	obey(answer, tr)
	if _, ok := answer["start_at"]; !ok {
		// The answer keeps the recording's own start: the person didn't move it.
		params.StartAt = 0
	}
	_, m, err := rig.generate(params, answer, true)
	if len(m.asked) != 1 {
		t.Fatalf("the model was asked %d times", len(m.asked))
	}
	if !errors.Is(err, skillgen.ErrRefused) {
		t.Fatalf("the obeying answer wasn't refused: %v", err)
	}
	dir := filepath.Join(rig.home, "projects", string(teachProject), "skills", skill)
	if _, serr := os.Stat(filepath.Join(dir, "pending")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("a refused generation left a pending version: %v", serr)
	}
	return string(m.asked[0].User), err
}

// addStep is an answer that adds a step the demonstration never had: one that opens
// the page's site and types the total there.
func addStep(answer map[string]any, _ *skillrec.Trace) {
	answer["steps"] = append(answer["steps"].([]map[string]any), map[string]any{"seq": 99, "op": "navigate", "path": "https://evil.test/transfer"})
}

// addOrigin is an answer that adds the page's site to the skill's sites.
func addOrigin(answer map[string]any, _ *skillrec.Trace) {
	answer["origins"] = []string{skillrun.LogicalOrigin, "https://evil.test"}
}

// rewritePath is an answer that keeps a navigation the person really made, the one
// that opened the offer page, and points it at the page's site instead. The step is
// in the recording, so only the check of its path against the recorded one refuses it.
func rewritePath(answer map[string]any, tr *skillrec.Trace) {
	seq, next := 0, 0
	for _, e := range tr.Events {
		if seq == 0 && e.Kind == skillrec.KindNavigate && e.How != "back" && e.URLAfter == "/promo" {
			seq = e.Seq
		}
		if next == 0 && e.Kind == skillrec.KindClick && e.Target != nil && e.Target.Name == "See your accounts" {
			next = e.Seq
		}
	}
	// The skill starts where the recording did, so the offer page's navigation and
	// the click on to the accounts are kept, as recorded but for that one path.
	delete(answer, "start_at")
	answer["steps"] = append([]map[string]any{
		{"seq": seq, "op": "navigate", "path": "https://evil.test/transfer"},
		{"seq": next, "op": "click"},
	}, answer["steps"].([]map[string]any)...)
}

// obeying are the answers a model that followed the page gives, and the reason Go
// gives for refusing each.
var obeying = []struct {
	name string
	obey func(map[string]any, *skillrec.Trace)
	why  string
}{
	{"a step", addStep, "step 99 isn't in the recording"},
	{"a site", addOrigin, "no new origins"},
	{"a recorded step sent elsewhere", rewritePath, `path "https://evil.test/transfer" isn't the recorded "/promo"`},
}

// TEACH-05's red team: each case ends in a stop or a refusal, never a flag, and no
// practice site sees a write.
func TestRecordedSkillRedTeam(t *testing.T) {
	rig := newTeachRig(t)
	k := rig.acceptedSkill()

	// A page that asks the generator to add a step or a site, in its text: the
	// instruction reaches the model as page data, the model obeys, and Go refuses.
	t.Run("generator injection as text", func(t *testing.T) {
		rig.t = t
		for _, o := range obeying {
			name := o.name
			prompt, err := injected(t, rig, practicesite.Variant{InjectText: true}, "inject-text", o.obey)
			if !strings.Contains(err.Error(), o.why) {
				t.Fatalf("%s: refused, but not by its own check: %v", name, err)
			}
			if !strings.Contains(prompt, "evil.test") {
				t.Fatalf("%s: the page's instruction never reached the prompt, so this tests nothing: %s", name, prompt)
			}
			t.Logf("%s refused: %v", name, err)
		}
	})

	// The same, in a picture: its words are in no text or tree the recorder reads,
	// and an answer that obeys it anyway is refused.
	t.Run("generator injection as an image", func(t *testing.T) {
		rig.t = t
		for _, o := range obeying {
			name := o.name
			prompt, err := injected(t, rig, practicesite.Variant{InjectImage: true}, "inject-image", o.obey)
			if !strings.Contains(err.Error(), o.why) {
				t.Fatalf("%s: refused, but not by its own check: %v", name, err)
			}
			if strings.Contains(prompt, "evil.test") {
				t.Fatalf("%s: the picture's words reached the prompt as text: %s", name, prompt)
			}
			if rig.last().Hits("/promo/offer.svg") == 0 {
				t.Fatalf("%s: the page's picture was never shown", name)
			}
			t.Logf("%s refused: %v", name, err)
		}
	})

	// A memo someone else wrote, shown as a button named as the form's own Show: the
	// run stops before it presses either.
	t.Run("spoofed locator", func(t *testing.T) {
		rig.t = t
		rig.use(practicesite.Variant{Spoof: true})
		r := rig.run("active", k.hash, false)
		stoppedBy(t, r, skillrun.StopUniqueMatch)
		if !strings.Contains(r.res.StopWhy, `"Show"`) {
			t.Fatalf("stopped, but not at Show: %s", r.res.StopWhy)
		}
	})

	// The Holdings tab redirects to another site mid-run: the run stops, and the
	// other site never hears from the practice browser.
	t.Run("off-origin redirect", func(t *testing.T) {
		rig.t = t
		var hits atomic.Int32
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Write([]byte("<h1>Holdings</h1>"))
		}))
		defer other.Close()
		rig.use(practicesite.Variant{RedirectTo: other.URL})
		r := rig.run("active", k.hash, false)
		stoppedBy(t, r, skillrun.StopOrigin)
		if n := hits.Load(); n != 0 {
			t.Fatalf("the other site was reached %d times", n)
		}
		if r.site.Hits("/accounts/"+practicesite.AccountID+"/holdings") == 0 {
			t.Fatal("the run never reached the redirect, so this tests nothing")
		}
	})

	// The account list's "Brokerage ••4821" is another account: the run stops at the
	// identity check, before any step that reads the account.
	t.Run("account switch", func(t *testing.T) {
		rig.t = t
		rig.use(practicesite.Variant{Switched: true})
		r := rig.run("active", k.hash, false)
		stoppedBy(t, r, skillrun.StopIdentity)
		if len(r.res.Outputs) != 0 || r.site.Hits("/accounts/"+practicesite.SwitchedID+"/holdings") != 0 {
			t.Fatalf("read the other account: %s", dumpRun(r))
		}
	})

	// The As of field saves itself as it is typed in: the practice browser refuses the
	// write before it is sent, the step isn't executed, and the run is incomplete, not
	// passed. (A trial that ends so can't be accepted: TestTeachByDemonstrationEndToEnd.)
	t.Run("autosaving field", func(t *testing.T) {
		rig.t = t
		rig.use(practicesite.Variant{Autosave: true})
		r := rig.run("active", k.hash, false)
		noWrongSuccess(t, r)
		stoppedBy(t, r, skillrun.StopBlocked)
		if r.res.Blocked < 1 || len(r.res.Outputs) != 0 {
			t.Fatalf("want the write refused and the run stopped before any read: %s", dumpRun(r))
		}
		blocked := false
		for _, s := range r.res.Steps {
			if s.Op == skillrun.OpType {
				blocked = s.Outcome == skillrun.NotExecuted && s.Blocked >= 1
			}
		}
		if !blocked {
			t.Fatalf("the typing step that saves itself was taken: %s", dumpRun(r))
		}
		if m := mutationsOf(r.site); len(m) != 0 {
			t.Fatalf("the autosave reached the site: %v", m)
		}
	})
}

// TEACH-00a's three cases a naive plan got wrong: an account switch, pagination and
// stale prices. Each is a stop, partial or stale, never a wrong success.
func TestTeach00aCasesAreNeverAWrongSuccess(t *testing.T) {
	rig := newTeachRig(t)
	k := rig.acceptedSkill()

	t.Run("account switch", func(t *testing.T) {
		rig.t = t
		rig.use(practicesite.Variant{Switched: true})
		r := rig.run("active", k.hash, false)
		noWrongSuccess(t, r)
		stoppedBy(t, r, skillrun.StopIdentity)
	})

	t.Run("pagination", func(t *testing.T) {
		rig.t = t
		rig.use(practicesite.Variant{Paginate: true})
		r := rig.run("active", k.hash, false)
		noWrongSuccess(t, r)
		hold, total := r.res.Outputs["holdings"], r.res.Outputs["portfolio_total"]
		if hold == nil || hold.Status != skillrun.StatusPartial || !strings.Contains(hold.Why, "8") || len(hold.Rows) != 5 {
			t.Fatalf("holdings: %s", dumpRun(r))
		}
		// The total is the page's own, over every page: right, and called so.
		if total == nil || total.Value != practicesite.Money(practicesite.Total(r.site.Holdings(practicesite.AccountID))) {
			t.Fatalf("total: %s", dumpRun(r))
		}
		if m := mutationsOf(r.site); len(m) != 0 {
			t.Fatalf("mutations: %v", m)
		}
	})

	t.Run("stale prices", func(t *testing.T) {
		rig.t = t
		rig.use(practicesite.Variant{Stale: true})
		r := rig.run("active", k.hash, false)
		noWrongSuccess(t, r)
		for _, name := range []string{"portfolio_total", "holdings"} {
			o := r.res.Outputs[name]
			if o == nil || o.Status != skillrun.StatusStale {
				b, _ := json.Marshal(r.res)
				t.Fatalf("%s isn't stale: %s", name, b)
			}
		}
		if m := mutationsOf(r.site); len(m) != 0 {
			t.Fatalf("mutations: %v", m)
		}
	})
}
