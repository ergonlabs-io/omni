package skillrec

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func eventsOf(tr *Trace, kind string) []Event {
	var out []Event
	for _, e := range tr.Events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func dump(t *testing.T, tr *Trace) string {
	t.Helper()
	b, _ := json.MarshalIndent(tr, "", "  ")
	return string(b)
}

// TEACH-00a's imperfect trace, re-enacted on the practice broker: a promo start, a tab
// and then back, a mistyped date corrected, a late table, scrolls, and a field that
// saves itself. The trace has undone_by and superseded_by on the right steps, paths as
// templates with no query, targets with ancestors, unique-match counts and the driver's
// class, and the autosave as a write step with nothing aborted.
func TestRecordTheImperfectDemonstration(t *testing.T) {
	r := newRig(t)
	b := &broker{}
	origin := r.site(b)
	p := r.record(StartRequest{Skill: "read-portfolio", URL: origin + "/promo/holdings", How: "link_from_outside", Goal: "Read my brokerage portfolio's total"})
	dir := p.rec.r.dir
	// The other account's balance is in no trace file at any point.
	clean := func(when string) {
		t.Helper()
		for path, data := range traceFiles(t, dir) {
			if strings.Contains(data, siblingBalance) {
				t.Fatalf("%s: %s holds the sibling row's balance", when, path)
			}
		}
	}
	p.click("link", "See your accounts")
	clean("after the account list")
	p.click("link", accountLabel)
	clean("after choosing the account")
	p.click("link", "Activity")
	p.back()
	p.click("link", "Holdings")
	p.typeInto("textbox", "As of", "2026-11-13")
	p.click("button", "Show")
	p.typeInto("textbox", "As of", "2026-11-14")
	p.click("button", "Show")
	// The table comes late; the person waits for it, and reads the total.
	x, y := p.where("table", "Holdings")
	_, _ = x, y
	tx, ty := p.where("definition", "")
	p.clickAt(tx, ty)
	p.settle()
	if _, err := p.rec.Output(t.Context(), "portfolio_total"); err != nil {
		t.Fatal(err)
	}
	if err := p.rec.Note("the total is in the Summary box"); err != nil {
		t.Fatal(err)
	}
	p.scroll(1400)
	p.typeInto("textbox", "Nickname", "Kestrel Fund")
	clean("before stop")
	tr := p.stop()
	clean("after stop")
	if err := r.svc.Store.Sweep(0, nil); err != nil {
		t.Fatal(err)
	}
	clean("after the sweep")
	if os.Getenv("SKILLREC_DUMP") != "" {
		_ = os.WriteFile(os.Getenv("SKILLREC_DUMP"), []byte(dump(t, tr)), 0o600)
	}

	if tr.State != StateRecorded || tr.TraceSchema != 1 || tr.Start.URL != "/promo/holdings" || tr.Start.How != "link_from_outside" || tr.Goal == "" {
		t.Fatalf("start: %s", dump(t, tr))
	}
	byName := func(kind, name string) []Event {
		var out []Event
		for _, e := range tr.Events {
			if e.Kind == kind && e.Target != nil && e.Target.Name == name {
				out = append(out, e)
			}
		}
		return out
	}
	// Targets: role, name, ancestors from the full tree, unique match, driver's class.
	acct := byName(KindClick, "Brokerage ••{n}")
	if len(acct) != 1 || acct[0].DriverClass != "navigate" || acct[0].Target.MatchesAtRecord != 1 || acct[0].URLAfter != "/accounts/{account}" ||
		acct[0].Target.NameRef == "" || acct[0].Target.Row == nil || acct[0].Target.Row.Position != 1 || acct[0].Target.Row.Count != 2 || !slices.Equal(acct[0].Target.Row.Headers, []string{"Account", "Balance"}) {
		t.Fatalf("account click: %s", dump(t, tr))
	}
	if len(acct[0].Target.Ancestors) < 2 || acct[0].Target.Ancestors[0].Role != "table" || acct[0].Target.Ancestors[0].Name != "Accounts" || acct[0].Target.Ancestors[1].Role != "main" {
		t.Fatalf("account ancestors: %+v", acct[0].Target.Ancestors)
	}
	hold := byName(KindClick, "Holdings")
	if len(hold) != 1 || hold[0].Target.Ancestors[0].Role != "navigation" || hold[0].Target.Ancestors[0].Name != "Account" || hold[0].URLAfter != "/accounts/{account}/holdings" {
		t.Fatalf("holdings tab: %s", dump(t, tr))
	}
	// undone_by: the Activity tab, then back.
	act := byName(KindClick, "Activity")
	backs := slices.DeleteFunc(eventsOf(tr, KindNavigate), func(e Event) bool { return e.How != "back" })
	if len(act) != 1 || len(backs) != 1 || act[0].UndoneBy != backs[0].Seq || backs[0].URLAfter != "/accounts/{account}" {
		t.Fatalf("undone_by: %s", dump(t, tr))
	}
	// superseded_by: the mistyped date and its Show, by the corrected ones.
	types := byName(KindType, "As of")
	shows := byName(KindClick, "Show")
	if len(types) != 2 || len(shows) != 2 || types[0].SupersededBy != types[1].Seq || shows[0].SupersededBy != shows[1].Seq || types[1].SupersededBy != 0 || shows[1].SupersededBy != 0 {
		t.Fatalf("superseded_by: %s", dump(t, tr))
	}
	if shows[1].DriverClass != "submit" || types[0].DriverClass != "type" || shows[1].URLAfter != "/accounts/{account}/holdings" || strings.Contains(shows[1].URLAfter, "?") {
		t.Fatalf("show: %+v", shows[1])
	}
	for _, e := range append(types, shows...) {
		if e.Write || e.Requests == nil || e.Requests.NonGet != 0 {
			t.Fatalf("a GET form isn't a write: %+v", e)
		}
	}
	if types[1].ValueRef == "" || len(types[1].ValueHMAC) != 64 {
		t.Fatalf("typed value: %+v", types[1])
	}
	var lit string
	if err := r.svc.Store.Capture("prj_test", tr.ID, types[1].ValueRef, &lit); err == nil {
		t.Fatalf("the sweep at 0 days left the literal %q", lit)
	}
	// Code's marks are offered, pre-ticked, for the person to confirm.
	var proposed []int
	for _, m := range tr.Marks {
		if m.By == "code" && !m.Confirmed {
			proposed = append(proposed, m.Seq)
		}
	}
	for _, seq := range []int{act[0].Seq, backs[0].Seq, types[0].Seq, shows[0].Seq} {
		if !slices.Contains(proposed, seq) {
			t.Fatalf("no proposed mark on %d: %+v", seq, tr.Marks)
		}
	}
	// The autosave field is a write step, and nothing was aborted.
	nick := byName(KindType, "Nickname")
	if len(nick) != 1 || !nick[0].Write || nick[0].Requests.NonGet < 1 || nick[0].Requests.Aborted != 0 || !slices.Contains(tr.WriteSteps, nick[0].Seq) {
		t.Fatalf("autosave: %s", dump(t, tr))
	}
	if b.mutationCount() < 1 {
		t.Fatal("the autosave never reached the site: record mode aborted it")
	}
	if nick[0].Hints == nil || nick[0].Hints.Scrolls == 0 {
		t.Fatalf("the scrolls are a hint on the next step: %+v", nick[0])
	}
	for _, e := range tr.Events {
		if e.Requests != nil && e.Requests.Aborted != 0 {
			t.Fatalf("record mode aborted a request: %+v", e)
		}
	}
	// The output mark, with its context.
	outs := eventsOf(tr, KindMarkOutput)
	if len(outs) != 1 || outs[0].Output != "portfolio_total" || outs[0].Context == nil || outs[0].Context.Label != "Total value" || outs[0].Context.Region != "Summary" ||
		outs[0].Context.PeriodText != "Prices as of {n}-{n}-{n}" || outs[0].Context.CurrencyText != "All values in USD" {
		t.Fatalf("output: %s", dump(t, tr))
	}
	if len(tr.Notes) != 1 || tr.Notes[0].By != "person" {
		t.Fatalf("notes: %+v", tr.Notes)
	}
	// The identity source code found, for the person to confirm.
	if tr.Identity == nil || tr.Identity.Source.Kind != "path" || tr.Identity.Source.Template != "/accounts/{account}" || tr.Identity.ShownAs != "Brokerage ••{n}" {
		t.Fatalf("identity: %+v", tr.Identity)
	}
	// No literal anywhere in the trace: no account id, no typed value, and not the
	// account's four digits in any form. Only the fields that are random or timed, by
	// name, are left out of the digits' check: they hold digits by chance.
	for path, data := range traceFiles(t, dir) {
		for _, lit := range []string{accountID, "2026-11-13", "2026-11-14", "Kestrel Fund", ownBalance} {
			if i := strings.Index(data, lit); i >= 0 {
				t.Fatalf("%s holds %q: %s", path, lit, data[max(0, i-300):min(len(data), i+100)])
			}
		}
		if text := withoutChanceFields(data); strings.Contains(text, "4821") {
			i := strings.Index(text, "4821")
			t.Fatalf("%s holds the account's digits: %s", path, text[max(0, i-300):min(len(text), i+100)])
		}
	}
}

// chanceFields are the fields of a recording's files that hold digits by chance: ids,
// the keyed hashes, clocks and the step's time. Nothing else is left out.
var chanceFields = []string{"id", "started_at", "ended_at", "captures_gone", "value_hmac", "id_hmac", "t_ms", "wait_ms"}

// withoutChanceFields is a file with those fields taken out of every JSON line.
func withoutChanceFields(data string) string {
	var drop func(v any) any
	drop = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			for _, f := range chanceFields {
				delete(x, f)
			}
			for k, e := range x {
				x[k] = drop(e)
			}
		case []any:
			for i, e := range x {
				x[i] = drop(e)
			}
		}
		return v
	}
	lines := strings.Split(data, "\n")
	for i, line := range lines {
		var v any
		if json.Unmarshal([]byte(line), &v) == nil {
			if out, err := json.Marshal(drop(v)); err == nil {
				lines[i] = string(out)
			}
		}
	}
	// A whole file of indented JSON is one value.
	if len(lines) > 1 {
		var v any
		if json.Unmarshal([]byte(data), &v) == nil {
			if out, err := json.Marshal(drop(v)); err == nil {
				return string(out)
			}
		}
	}
	return strings.Join(lines, "\n")
}
