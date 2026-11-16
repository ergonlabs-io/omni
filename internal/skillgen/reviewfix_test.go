package skillgen

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// withhold names an ancestor of a step's target as a text omni didn't keep, as the
// recorder does when a page's label trips the scans.
func withhold(tr *skillrec.Trace, seq int, name string) {
	for i := range tr.Events {
		if tr.Events[i].Seq != seq {
			continue
		}
		for j := range tr.Events[i].Target.Ancestors {
			if tr.Events[i].Target.Ancestors[j].Name == name {
				tr.Events[i].Target.Ancestors[j].Name = skillrec.Withheld
			}
		}
	}
}

// A within naming an ancestor omni withheld is refused, with why: the step and the
// person's output are never left out of the plan quietly. Such an ancestor isn't
// offered to the model either.
func TestAWithheldAncestorLeavesNothingOutQuietly(t *testing.T) {
	d := imperfect(t, demoOptions{})
	tr := d.review(t, confirmed)
	withhold(tr, 4, "Account")
	withhold(tr, 11, "Summary")
	ans := edit(t, func(m map[string]any) {
		stepAt(m, 1)["within"] = map[string]any{"role": "navigation", "name": skillrec.Withheld}
		stepAt(m, 4)["within"] = map[string]any{"role": "region", "name": skillrec.Withheld}
		delete(m, "invariants")
	})
	plan, err := Build(tr, d.captures(), mustParse(t, ans))
	if plan != nil {
		t.Fatalf("accepted, with steps %s", dump(plan.Steps))
	}
	refused(t, err, "step 4: within names a text omni didn't keep")
	refused(t, err, "step 11: within names a text omni didn't keep")
	user, _ := UserPrompt(tr, nil)
	if strings.Contains(string(user), skillrec.Withheld) {
		t.Fatalf("the prompt offers a withheld ancestor:\n%s", user)
	}
}

// The period and currency prefixes are code's: a model's has to be exactly what code
// derives, not merely some start of a text the page showed.
func TestPrefixesAreExactlyCodes(t *testing.T) {
	d := imperfect(t, demoOptions{})
	tr := d.review(t, confirmed)
	for name, c := range map[string]struct {
		change func(m map[string]any)
		want   string
	}{
		"a shorter period prefix":   {func(m map[string]any) { m["period_prefix"] = "P" }, `period prefix "P" isn't the one code derives`},
		"a shorter currency prefix": {func(m map[string]any) { m["currency_prefix"] = "All values" }, `currency prefix "All values" isn't the one code derives`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Build(tr, d.captures(), mustParse(t, edit(t, c.change)))
			refused(t, err, c.want)
		})
	}
	same := edit(t, func(m map[string]any) { m["period_prefix"], m["currency_prefix"] = "Prices as of", "All values in" })
	if _, err := Build(tr, d.captures(), mustParse(t, same)); err != nil {
		t.Fatalf("code's own prefixes, echoed: %v", err)
	}
}

// A value typed into a field from a link goes from the one output the person marked
// on the step the link names, not from any output between that step and this one.
func TestALinkBindsTheOutputItNames(t *testing.T) {
	d := imperfect(t, demoOptions{link: true})
	rv := confirmed
	rv.Links = []int{14}
	tr := d.review(t, rv)
	with := func(output string) string {
		return edit(t, func(m map[string]any) {
			m["steps"] = append(steps(m),
				map[string]any{"seq": 13, "op": "extract_value", "output": "positions", "type": "text"},
				map[string]any{"seq": 14, "op": "type", "value": map[string]any{"output": output}})
		})
	}
	plan, err := Build(tr, d.captures(), mustParse(t, with("portfolio_total")))
	if err != nil || plan.Steps[len(plan.Steps)-1].Value.Output != "portfolio_total" {
		t.Fatalf("%v", err)
	}
	_, err = Build(tr, d.captures(), mustParse(t, with("positions")))
	refused(t, err, `output "positions" isn't the text the recorded link names`)
}

// Pictures go only with the generation the person agreed to send them with: a yes left
// on disk by one that never finished sends nothing, and a restart forgets it.
func TestAStaleYesToPicturesSendsNothing(t *testing.T) {
	d := imperfect(t, demoOptions{frame: true})
	frames, _ := d.store.Frames(project, d.id)
	if err := d.store.ConfirmFrames(project, d.id, []string{frames[0].SHA256}); err != nil {
		t.Fatal(err)
	}
	f := &fake{answer: good, images: true}
	if _, err := Generate(context.Background(), Options{Home: d.home, Store: d.store, Project: project, Recording: d.id, Review: confirmed, Model: f}); err != nil {
		t.Fatal(err)
	}
	if len(f.asked.Images) != 0 {
		t.Fatal("a picture went that the person didn't agree to send this time")
	}

	d = imperfect(t, demoOptions{frame: true})
	frames, _ = d.store.Frames(project, d.id)
	if err := d.store.ConfirmFrames(project, d.id, []string{frames[0].SHA256}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.Recover(7); err != nil {
		t.Fatal(err)
	}
	if err := d.store.SendFrames(project, d.id, func(int, []byte) error { return nil }); !errors.Is(err, skillrec.ErrNotConfirmed) {
		t.Fatalf("a yes outlived a restart: %v", err)
	}
}

// Pictures that changed since the person looked are refused before any call, and the
// pictures stay for them to look at again.
func TestChangedPicturesStopTheCall(t *testing.T) {
	d := imperfect(t, demoOptions{frame: true})
	f := &fake{answer: good, images: true}
	_, err := Generate(context.Background(), Options{Home: d.home, Store: d.store, Project: project, Recording: d.id, Review: confirmed, Model: f, Frames: []string{strings.Repeat("0", 64)}})
	if !errors.Is(err, ErrFramesChanged) || f.calls != 0 {
		t.Fatalf("%v %d", err, f.calls)
	}
	if left, _ := d.store.Frames(project, d.id); len(left) != 1 {
		t.Fatal("pictures nobody sent were deleted")
	}
}

// Refused before any call (a pending version there, or the budget spent) nothing was
// sent, so the pictures stay; once the model is called they go, and its usage is
// charged.
func TestPicturesStayUntilACallIsMade(t *testing.T) {
	d := imperfect(t, demoOptions{frame: true})
	frames, _ := d.store.Frames(project, d.id)
	hashes := []string{frames[0].SHA256}
	f := &fake{answer: good, images: true}
	spent := errors.New("budget.day_max_tokens is spent")
	var charged []event.ModelUsage
	o := Options{Home: d.home, Store: d.store, Project: project, Recording: d.id, Review: confirmed, Model: f, Frames: hashes,
		Admit: func(model string) error {
			if model != "fixture-model" {
				t.Errorf("admitted %q", model)
			}
			return spent
		},
		Charge: func(u event.ModelUsage) { charged = append(charged, u) }}
	if _, err := Generate(context.Background(), o); !errors.Is(err, spent) || f.calls != 0 || len(charged) != 0 {
		t.Fatalf("%v %d", err, f.calls)
	}
	if left, _ := d.store.Frames(project, d.id); len(left) != 1 {
		t.Fatal("a budget refusal deleted pictures nobody sent")
	}
	o.Admit = nil
	if _, err := Generate(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if len(charged) != 1 || *charged[0].InputTokens != 1234 || len(f.asked.Images) != 1 {
		t.Fatalf("charged %+v", charged)
	}
	if left, _ := d.store.Frames(project, d.id); len(left) != 0 {
		t.Fatal("pictures stayed after the call")
	}
	// A second generation finds the first's pending version: refused before any call.
	d2 := imperfect(t, demoOptions{frame: true})
	o.Home, o.Store, o.Recording = d.home, d2.store, d2.id
	frames, _ = d2.store.Frames(project, d2.id)
	o.Frames = []string{frames[0].SHA256}
	if _, err := Generate(context.Background(), o); !errors.Is(err, ErrPending) {
		t.Fatalf("%v", err)
	}
	if left, _ := d2.store.Frames(project, d2.id); len(left) != 1 {
		t.Fatal("ErrPending deleted pictures nobody sent")
	}
}

// One generation at a time per project: a second while the first's call is out is
// refused. The first goes by the confirmations it was given, though the journal's
// changed meanwhile, and a pending version that appears meanwhile isn't replaced
// without the person's say-so.
func TestOneGenerationAtATime(t *testing.T) {
	d := imperfect(t, demoOptions{})
	f := &fake{answer: good, block: make(chan struct{}), started: make(chan struct{}, 1)}
	o := Options{Home: d.home, Store: d.store, Project: project, Recording: d.id, Review: confirmed, Model: f}
	type result struct {
		res *Result
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := Generate(context.Background(), o)
		done <- result{res, err}
	}()
	select {
	case <-f.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the first generation never called the model")
	}
	if _, err := Generate(context.Background(), Options{Home: d.home, Store: d.store, Project: project, Recording: d.id, Review: confirmed, Model: &fake{answer: good}}); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second generation ran alongside: %v", err)
	}
	// Someone else's review lands in the journal: it changes nothing here.
	d.review(t, skillrec.Review{})
	close(f.block)
	r := <-done
	if r.err != nil || r.res.Plan.Steps[0].Path != "/accounts" {
		t.Fatalf("%v", r.err)
	}

	// A pending version written behind the lock's back while the call is out is not
	// superseded by a generation the person didn't ask to replace anything.
	d = imperfect(t, demoOptions{})
	f = &fake{answer: good, block: make(chan struct{}), started: make(chan struct{}, 1)}
	o = Options{Home: d.home, Store: d.store, Project: project, Recording: d.id, Review: confirmed, Model: f}
	go func() {
		res, err := Generate(context.Background(), o)
		done <- result{res, err}
	}()
	<-f.started
	pending := filepath.Join(d.home, "projects", string(project), "skills", "read-portfolio", "pending")
	if err := os.MkdirAll(pending, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pending, "plan.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	close(f.block)
	if r := <-done; !errors.Is(r.err, ErrPending) {
		t.Fatalf("%v", r.err)
	}
	if data, _ := os.ReadFile(filepath.Join(pending, "plan.json")); string(data) != "{}" {
		t.Fatal("the other pending version was replaced")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(pending), "superseded")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the other pending version was superseded")
	}
}

// A recording too big for one request is refused before the call.
func TestInputIsBoundedBeforeTheCall(t *testing.T) {
	home := t.TempDir()
	s := skillrec.NewStore(home)
	p := &pane{frames: map[int]map[string]any{}}
	rec, err := skillrec.Begin(context.Background(), skillrec.Options{Store: s, Project: project, Skill: "read-portfolio", URL: "http://127.0.0.1:9/accounts",
		Pane: p, Poll: time.Hour, Now: time.Now, Zone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	p.queue = append(p.queue, step(1, skillrec.KindNavigate, "/accounts", nil),
		step(2, skillrec.KindClick, "/accounts/"+accountID, map[string]any{"target": target("link", accountLabel, anc{"main", ""})}))
	for seq := 3; seq <= MaxEvents+2; seq++ {
		p.queue = append(p.queue, step(seq, skillrec.KindClick, "/accounts/"+accountID+"/holdings", map[string]any{"target": target("link", "Holdings", anc{"main", ""})}))
	}
	if _, err := rec.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BindIdentity(project, rec.ID(), keychaintest.New(), string(project)); err != nil {
		t.Fatal(err)
	}
	f := &fake{answer: good}
	_, err = Generate(context.Background(), Options{Home: home, Store: s, Project: project, Recording: rec.ID(), Model: f})
	refused(t, err, "more than one skill's")
	if f.calls != 0 {
		t.Fatal("the model was asked")
	}
}

// Every path a page controls reaches the model under a key that says it is the page's.
func TestPathsAreMarkedAsThePages(t *testing.T) {
	d := imperfect(t, demoOptions{})
	user, _ := UserPrompt(d.review(t, confirmed), nil)
	for _, want := range []string{`"url_after_from_page": "/accounts"`, `"recording_began_at_from_page": "/promo/holdings"`} {
		if !strings.Contains(string(user), want) {
			t.Errorf("lacks %s", want)
		}
	}
	if strings.Contains(string(user), `"url_after":`) || strings.Contains(string(user), `"recording_began_at":`) {
		t.Fatal("a path outside the page's keys")
	}
}

// Page text in SKILL.md is a code span, so markdown in it renders as text.
func TestPageTextInSkillMDIsInert(t *testing.T) {
	for in, want := range map[string]string{
		"Holdings":                           "` Holdings ` (text from the page)",
		"[click](https://evil.test) **now**": "` [click](https://evil.test) **now** ` (text from the page)",
		"a `tick` and ``two``":               "``` a `tick` and ``two`` ``` (text from the page)",
		"line\nbreak\x1b[31m":                "` line break�[31m ` (text from the page)",
	} {
		if got := page(in); got != want {
			t.Errorf("page(%q) = %q, want %q", in, got, want)
		}
	}
	d := imperfect(t, demoOptions{accountsLabel: "Accounts](https://evil.test)"})
	rv := confirmed
	rv.StartAt = 0
	tr := d.review(t, rv)
	asRecorded := edit(t, func(m map[string]any) {
		delete(m, "start_at")
		m["steps"] = append([]any{map[string]any{"seq": 1, "op": "navigate"}, map[string]any{"seq": 2, "op": "click"}}, steps(m)...)
	})
	plan, err := Build(tr, d.captures(), mustParse(t, asRecorded))
	if err != nil {
		t.Fatal(err)
	}
	md := SkillMD(plan, tr)
	if !strings.Contains(md, "` Accounts](https://evil.test) ` (text from the page)") {
		t.Fatalf("%s", md)
	}
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "#") && strings.Contains(line, "evil") {
			t.Fatalf("page text made a heading: %q", line)
		}
	}
}

// A model's param name may be a param and nothing else: the walk at the end refuses it
// anywhere a param isn't.
func TestAParamNameIsOnlyAParam(t *testing.T) {
	d := imperfect(t, demoOptions{})
	tr := d.review(t, confirmed)
	b, err := build(tr, d.captures(), mustParse(t, good))
	if err != nil {
		t.Fatal(err)
	}
	b.provenance()
	if len(b.errs) != 0 {
		t.Fatalf("the plan as built: %v", b.errs)
	}
	b.plan.Steps[1].Target.Within = &skillrun.Locator{Role: "main", Name: "as_of"}
	b.provenance()
	if !strings.Contains(strings.Join(b.errs, ";"), `"as_of"`) {
		t.Fatalf("a param's name passed where no param goes: %v", b.errs)
	}
}

// A navigate's path is the recorded one: a model that writes another is refused.
func TestAChangedNavigatePathIsRefused(t *testing.T) {
	d := imperfect(t, demoOptions{})
	rv := confirmed
	rv.StartAt = 0
	tr := d.review(t, rv)
	answer := edit(t, func(m map[string]any) {
		delete(m, "start_at")
		m["steps"] = append([]any{map[string]any{"seq": 1, "op": "navigate", "path": "/transfer/all"}, map[string]any{"seq": 2, "op": "click"}}, steps(m)...)
	})
	_, err := Build(tr, d.captures(), mustParse(t, answer))
	refused(t, err, `path "/transfer/all" isn't the recorded "/promo/holdings"`)
}
