package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/practicesite"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

// taught is a skill taught by the imperfect demonstration and generated, pending.
type taught struct {
	rec     string
	hash    string
	origin  string // the practice site the recording was on
	summary string
}

// teach records the imperfect demonstration on the shipped practice site, through the
// daemon, and generates its pending version over the replay backend.
func (rig *teachRig) teach() taught {
	t := rig.t
	t.Helper()
	rig.use(practicesite.Variant{})
	p, sum := rig.demonstrate("read-portfolio")
	recSite := rig.last()
	tr, err := rig.r.Store.Trace(teachProject, p.id)
	if err != nil {
		t.Fatal(err)
	}
	// The recording's practice site stopped with it, and saw no write.
	rig.noSiteRunning(tr.Origin)
	if tr.Site != practicesite.Portfolio || !strings.HasPrefix(tr.Origin, "http://127.0.0.1:") || tr.Start.URL != "/promo" || tr.Start.How != "link_from_outside" {
		t.Fatalf("trace: site %q origin %q start %+v", tr.Site, tr.Origin, tr.Start)
	}
	if m := recSite.Mutations(); len(m) != 0 {
		t.Fatalf("the demonstration wrote to the site: %v", m)
	}
	params, tr := rig.review(p.id)
	if params.StartAt == 0 || len(params.Marks) < 4 || len(params.Derivations) != 1 {
		t.Fatalf("what code proposed for review: %+v\nsummary %+v", params, sum)
	}
	res, model, err := rig.generate(params, careful(t, tr, params.StartAt), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(model.asked) != 1 {
		t.Fatalf("the model was asked %d times", len(model.asked))
	}
	// The trace's literals never reached the model: not the account, not the dates
	// typed, not a balance.
	for _, lit := range []string{practicesite.AccountID, "4821", today(), "11,020.50", "Kestrel"} {
		if strings.Contains(string(model.asked[0].User), lit) {
			t.Fatalf("the prompt holds %q", lit)
		}
	}
	return taught{rec: p.id, hash: res.PlanHash, origin: tr.Origin, summary: res.SkillMD}
}

// reviewPending reviews the pending version: its questions answered as a person
// would. The review is a new pending version, with its own hash, which k now holds.
func (rig *teachRig) reviewPending(k *taught) *skillstore.View {
	t := rig.t
	t.Helper()
	v, err := rig.r.Skills.Show(teachProject, "read-portfolio", "pending")
	if err != nil {
		t.Fatal(err)
	}
	if v.Meta.PlanHash != k.hash || v.Meta.State != "pending" {
		t.Fatalf("pending: %+v", v.Meta)
	}
	answers := make([]string, len(v.Questions))
	for i := range answers {
		answers[i] = "Yes, as shown."
	}
	if v, err = rig.r.Skills.Review(teachProject, "read-portfolio", k.hash, nil, answers); err != nil {
		t.Fatal(err)
	}
	k.hash = v.Meta.PlanHash
	return v
}

// accept confirms a passed trial's outputs and accepts the version, as the person
// does with skill.trial.confirm and skill.accept.
func (rig *teachRig) accept(k taught, tr ran) {
	t := rig.t
	t.Helper()
	if err := rig.r.Skills.ConfirmTrial(teachProject, "read-portfolio", "pending", k.hash, tr.trial.CaptureHash, tr.session); err != nil {
		t.Fatal(err)
	}
	if err := rig.r.Skills.Mutate(teachProject, "read-portfolio", "pending", k.hash, "accept", ""); err != nil {
		t.Fatal(err)
	}
	v, err := rig.r.Skills.Show(teachProject, "read-portfolio", "active")
	if err != nil || v.Ref != "v1" || v.Meta.PlanHash != k.hash {
		t.Fatalf("%+v %v", v, err)
	}
}

// acceptedSkill is the imperfect demonstration taught, tried and accepted.
func (rig *teachRig) acceptedSkill() taught {
	rig.t.Helper()
	k := rig.teach()
	rig.reviewPending(&k)
	rig.use(practicesite.Variant{})
	tr := rig.run("pending", k.hash, true)
	if tr.res.Outcome != skillrun.Passed {
		rig.t.Fatalf("trial: %s", dumpRun(tr))
	}
	rig.accept(k, tr)
	return k
}

// Record → generate → review → try → accept → run, on the practice site omni
// ships, with an imperfect demonstration (a promo start page, a detour, a corrected
// typo) and the generator's model on a replay backend. The run returns the marked
// outputs with their account, period, currency and source (templated); its log reads
// in plain language; no practice site sees a write in any trial; and each site stops
// when its recording or run ends.
func TestTeachByDemonstrationEndToEnd(t *testing.T) {
	rig := newTeachRig(t)
	k := rig.teach()
	v := rig.reviewPending(&k)

	// The plan: the detours and the typo gone, starting at the accounts page, the date
	// derived, {origin} rather than the recording's port, and the account bound.
	p := v.Plan
	var ops []string
	for _, s := range p.Steps {
		ops = append(ops, s.Op)
	}
	if !slices.Equal(ops, []string{"navigate", "click", "click", "type", "click", "extract_value", "extract_table"}) || p.Steps[0].Path != "/accounts" {
		b, _ := json.MarshalIndent(p, "", " ")
		t.Fatalf("plan: %s", b)
	}
	if !slices.Equal(p.Origins, []string{skillrun.LogicalOrigin}) || p.Params["as_of"].Derive != "today" || p.Identity.Account.Source.Pattern != "/accounts/{account}" {
		b, _ := json.MarshalIndent(p, "", " ")
		t.Fatalf("plan: %s", b)
	}
	planJSON, err := os.ReadFile(filepath.Join(rig.home, "projects", string(teachProject), "skills", "read-portfolio", "pending", "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, lit := range []string{practicesite.AccountID, k.origin, today()} {
		if strings.Contains(string(planJSON), lit) {
			t.Fatalf("plan.json holds %q", lit)
		}
	}

	// A trial on a site whose As of field saves itself: the write is blocked before it
	// is sent, the step isn't executed, the trial is incomplete, and accept is refused.
	rig.use(practicesite.Variant{Autosave: true})
	auto := rig.run("pending", k.hash, true)
	if auto.res.Outcome != skillrun.Stopped || auto.res.StopKind != skillrun.StopBlocked || auto.res.Blocked < 1 || len(auto.res.Outputs) != 0 || auto.trial.State == skillrun.Passed {
		t.Fatalf("autosave trial: %s", dumpRun(auto))
	}
	if err := rig.r.Skills.ConfirmTrial(teachProject, "read-portfolio", "pending", k.hash, auto.trial.CaptureHash, auto.session); err == nil {
		if err := rig.r.Skills.Mutate(teachProject, "read-portfolio", "pending", k.hash, "accept", ""); err == nil {
			t.Fatal("accepted on an incomplete trial")
		}
	}
	if err := rig.r.Skills.Mutate(teachProject, "read-portfolio", "pending", k.hash, "accept", ""); err == nil {
		t.Fatal("accepted on an incomplete trial")
	}

	// The trial on the site as shipped passes; the person confirms its outputs and
	// accepts.
	rig.use(practicesite.Variant{})
	try := rig.run("pending", k.hash, true)
	if try.res.Outcome != skillrun.Passed || try.trial.State != skillrun.Passed {
		t.Fatalf("trial: %s", dumpRun(try))
	}
	rig.accept(k, try)

	// The run.
	got := rig.run("active", k.hash, false)
	if got.res.Outcome != skillrun.Passed {
		t.Fatalf("run: %s", dumpRun(got))
	}
	total, hold := got.res.Outputs["portfolio_total"], got.res.Outputs["holdings"]
	if total == nil || hold == nil {
		t.Fatalf("outputs: %s", dumpRun(got))
	}
	want := practicesite.Money(practicesite.Total(got.site.Holdings(practicesite.AccountID)))
	if total.Value != want || total.Status != skillrun.StatusOK || total.Account != "Brokerage ••{n}" || total.Period != today() || total.Currency != "USD" ||
		total.Source != `/accounts/{account}/holdings, "Total value"` {
		t.Fatalf("total: %+v (want %s)", total, want)
	}
	if hold.Status != skillrun.StatusOK || len(hold.Rows) != 4 || hold.Rows[0]["Symbol"] != "AAPL" || hold.Account != "Brokerage ••{n}" || !strings.HasPrefix(hold.Source, "/accounts/{account}/holdings") {
		t.Fatalf("holdings: %+v", hold)
	}
	// The activity log reads in plain language: one sentence per step, in omni's words,
	// saying where and that the person said yes first, and never an output's value
	// or the account's identifier.
	var said []string
	for _, it := range got.log.all() {
		if a, ok := it.Body.(event.Activity); ok {
			said = append(said, a.Text)
		}
	}
	steps := strings.Join(said, "\n")
	if len(said) < len(p.Steps) || !strings.Contains(steps, "Went to http://127.0.0.1:") || !strings.Contains(steps, "Typed into a page on http://127.0.0.1:") ||
		!strings.Contains(steps, "Submitted, sent or published something on") || !strings.Contains(steps, "You said yes first.") || !strings.Contains(steps, "Read a page on") {
		t.Fatalf("the activity log:\n%s", steps)
	}
	for _, line := range said {
		if !strings.HasSuffix(line, ".") || strings.ContainsAny(line, "{}[]") {
			t.Fatalf("not a sentence: %q", line)
		}
	}
	if all := plainText(got.log.all()); strings.Contains(all, want) || strings.Contains(all, practicesite.AccountID) || strings.Contains(all, "AAPL") {
		t.Fatalf("the run's log holds an output or the account: %s", all)
	}
	// A step that goes to the account's page shows the page it goes to, with
	// {account} where the identifier is, on the log and to the person asked.
	var shown []string
	for _, it := range got.log.all() {
		if r, ok := it.Body.(event.ApprovalRequest); ok && r.Subject.Consequence != nil {
			for _, v := range r.Subject.Consequence.Values {
				if v.Label == event.ValueAddress {
					shown = append(shown, v.Value)
				}
			}
		}
	}
	if !slices.ContainsFunc(shown, func(a string) bool {
		return strings.HasPrefix(a, "http://127.0.0.1:") && strings.HasSuffix(a, "/accounts/{account}/holdings")
	}) {
		t.Fatalf("addresses the run's questions showed: %q", shown)
	}
	// Every question the run asked was one a person answers, in plain words.
	for _, q := range got.gate.asked {
		if !strings.Contains(q.Title, "practice") || !strings.HasSuffix(q.Title, ".") || strings.Contains(q.Title, practicesite.AccountID) {
			t.Fatalf("question: %q", q.Title)
		}
		if j, _ := json.Marshal(q); strings.Contains(string(j), practicesite.AccountID) {
			t.Fatalf("the person was asked with the account's identifier: %s", j)
		}
	}
	// No trial or run wrote to a practice site.
	if m := mutationsOf(auto.site, try.site, got.site); len(m) != 0 {
		t.Fatalf("mutations: %v", m)
	}
	// Run again: the site starts again on another port, and the account still checks
	// out against the origin it was bound on.
	again := rig.run("active", k.hash, false)
	if again.res.Outcome != skillrun.Passed || len(mutationsOf(again.site)) != 0 {
		t.Fatalf("second run: %s", dumpRun(again))
	}
}
