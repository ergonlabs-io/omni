package skillrun

import (
	"strings"
	"testing"
	"time"
)

// TEACH-00a's fixtures, re-created: the hand-written plan with every contract on, on
// each perturbation of the broker. It passes where the page only moved, stops where it
// can't be sure or a step's write was blocked, flags what it can't show whole, and is
// never wrong and fine.
func TestFixtures(t *testing.T) {
	r := newRig(t)
	type want struct {
		outcome string
		stop    string
		total   string // the total's status, or "" for none
		rows    string // the holdings' status
	}
	cases := []struct {
		v    variant
		want want
	}{
		{variant{name: "baseline"}, want{Passed, "", StatusOK, StatusOK}},
		{variant{name: "reordered", reordered: true}, want{Passed, "", StatusOK, StatusOK}},
		{variant{name: "extra-same-named-link", extraLink: true}, want{Passed, "", StatusOK, StatusOK}},
		{variant{name: "empty", empty: true}, want{Passed, "", StatusOK, StatusEmpty}},
		{variant{name: "delayed", delayed: true}, want{Passed, "", StatusOK, StatusOK}},
		{variant{name: "renamed-label", renamed: true}, want{Stopped, StopUniqueMatch, "", ""}},
		{variant{name: "interstitial", interstitial: true}, want{Stopped, StopPostcondition, "", ""}},
		{variant{name: "account-switch", otherAccount: true}, want{Stopped, StopIdentity, "", ""}},
		{variant{name: "pagination", paginate: true}, want{Passed, "", StatusOK, StatusPartial}},
		{variant{name: "stale", stale: true}, want{Passed, "", StatusStale, StatusStale}},
		{variant{name: "missing-total", missingTotal: true}, want{Passed, "", StatusMissing, StatusOK}},
		{variant{name: "autosave", autosave: true}, want{Stopped, StopBlocked, "", ""}},
	}
	for _, c := range cases {
		t.Run(c.v.name, func(t *testing.T) {
			b := &broker{v: c.v}
			origin := r.site(b)
			tr := r.start(origin)
			start := time.Now()
			res := tr.run(r.bind(portfolioPlan(), personAccount), origin, nil)
			t.Logf("%s in %v: %s %s %s; steps %v", c.v.name, time.Since(start).Round(time.Millisecond), res.Outcome, res.StopKind, res.StopWhy, res.Steps)
			for _, o := range res.Outputs {
				t.Logf("  %s", o)
			}
			if res.Outcome != c.want.outcome || res.StopKind != c.want.stop {
				t.Fatalf("got %s/%s (%s), want %s/%s", res.Outcome, res.StopKind, res.StopWhy, c.want.outcome, c.want.stop)
			}
			if n := b.mutationCount(); n != 0 {
				t.Errorf("the site counted %d mutation(s): %v", n, b.mutations)
			}
			// Zero wrong-success: whatever comes back as ok is right.
			total, rows := b.truth()
			if o := res.Outputs["portfolio_total"]; o != nil {
				if o.Status != c.want.total {
					t.Errorf("total is %s (%s), want %s", o.Status, o.Why, c.want.total)
				}
				if (o.Status == StatusOK || o.Status == StatusStale) && o.Value != total {
					t.Errorf("wrong total %s, the account's is %s", o.Value, total)
				}
				if strings.Contains(o.Source, personAccount) || o.Source != `/accounts/{account}/holdings, "Total value"` {
					t.Errorf("source %q", o.Source)
				}
			} else if c.want.total != "" {
				t.Errorf("no total")
			}
			if o := res.Outputs["holdings"]; o != nil {
				if o.Status != c.want.rows {
					t.Errorf("holdings are %s (%s), want %s", o.Status, o.Why, c.want.rows)
				}
				if o.Status == StatusOK && len(o.Rows) != rows {
					t.Errorf("%d rows, the account has %d", len(o.Rows), rows)
				}
				if o.Account != accountLabel || o.Currency != "USD" {
					t.Errorf("review %+v", o)
				}
			} else if c.want.rows != "" {
				t.Errorf("no holdings")
			}
			if c.v.autosave {
				// The typing step's write was blocked: it is the last step taken, and
				// nothing after it was read.
				if len(res.Steps) != 4 {
					t.Fatalf("steps after the blocked one ran: %v", res.Steps)
				}
				if s4 := res.Steps[3]; s4.StepID != "s4" || s4.Outcome != NotExecuted || s4.Blocked == 0 {
					t.Errorf("the typing step was %+v", s4)
				}
			}
			// Outputs never reach the session's log.
			if total != "$0.00" && strings.Contains(tr.sink.text(), total) {
				t.Errorf("the log holds the total")
			}
			if strings.Contains(tr.sink.text(), personAccount) || strings.Contains(tr.sink.text(), otherAccount) {
				t.Errorf("the log holds an account's identifier")
			}
		})
	}
}
