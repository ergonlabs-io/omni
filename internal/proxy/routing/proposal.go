package routing

import (
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// Segment is a piece of a session's work that could, in principle, run on a model of
// its own.
type Segment string

const (
	// SegmentChild is a child started from nothing but its task. It is the only fresh
	// context there is, so the only segment a route may move.
	SegmentChild Segment = "child"
	// SegmentFork is a child that starts from its parent's context and cache.
	SegmentFork Segment = "fork"
	// SegmentWake is a session woken by a peer: it forks and replays the whole
	// context, so a cheaper model would rebuild the cache and often cost more (D8, D31).
	SegmentWake Segment = "wake"
	// SegmentCompaction stays on the session's model while the cache is warm (D21).
	SegmentCompaction Segment = "compaction"
	// SegmentMain is a session's own thread, whose model is pinned for its life.
	SegmentMain Segment = "main"
)

// Fresh says the segment starts with no context of anyone else's.
func (s Segment) Fresh() bool { return s == SegmentChild }

// Refusal reasons, stable for scripts and tests.
const (
	RefusedNoReceipt   = "no_receipt"
	RefusedNotFresh    = "not_fresh"
	RefusedAltered     = "altered"
	RefusedMismatch    = "mismatch"
	RefusedStaleSource = "not_fresh_source"
	RefusedFailing     = "failing"
	RefusedStale       = "stale"
)

// Refusal is a proposal that can't be routed on, and why.
type Refusal struct {
	Reason string
	Text   string
}

func (r *Refusal) Error() string { return "routing: " + r.Text }

func refuse(reason, format string, args ...any) *Refusal {
	return &Refusal{Reason: reason, Text: fmt.Sprintf(format, args...)}
}

// Policy is what a receipt has to show. The zero value is filled from DefaultPolicy.
type Policy struct {
	// MaxAge is how old a receipt may be at the moment it's used.
	MaxAge time.Duration
	// PriceVersion is the price table now in use. A receipt priced against another
	// can't say what routing saves today. Empty doesn't compare.
	PriceVersion string
	// MinPairs is how many paired runs a receipt needs: L-08's own minimum.
	MinPairs int
}

// DefaultPolicy is the policy for a price table: receipts as old as the ledger lets a
// price go unverified, and at least five pairs.
func DefaultPolicy(priceVersion string) Policy {
	return Policy{MaxAge: ledger.PriceFreshnessWindow, PriceVersion: priceVersion, MinPairs: 5}
}

// Proposal is a route: a segment that would run on From goes to To instead, on the
// evidence of its Receipt.
type Proposal struct {
	Segment Segment   `json:"segment"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	Receipt *Receipt  `json:"receipt"`
	AddedAt time.Time `json:"added_at"`
}

// Check says whether a proposal can be routed on now. It is asked when one is added
// and again each time it would be used, so a receipt that has gone stale stops
// routing with nobody touching the table.
func (p Proposal) Check(pol Policy, now time.Time) error {
	if pol.MinPairs <= 0 {
		pol.MinPairs = 5
	}
	if pol.MaxAge <= 0 {
		pol.MaxAge = ledger.PriceFreshnessWindow
	}
	r := p.Receipt
	switch {
	case !p.Segment.Fresh():
		return refuse(RefusedNotFresh, "a %s segment is never routed: only a child started without its parent's context is fresh", p.Segment)
	case r == nil:
		return refuse(RefusedNoReceipt, "a route from %s to %s has no eval receipt; run omni eval fork --baseline --variant model=%s and add its report", p.From, p.To, p.To)
	case r.ID == "" || r.ID != r.digest():
		return refuse(RefusedAltered, "receipt %s doesn't match what it says: it was changed after it was made", short(r.ID))
	case p.From == "" || p.To == "" || p.From == p.To:
		return refuse(RefusedMismatch, "a route needs two different models, not %q and %q", p.From, p.To)
	case r.Baseline != p.From || r.Candidate != p.To:
		return refuse(RefusedMismatch, "receipt %s compares %s with %s, not %s with %s", short(r.ID), r.Candidate, r.Baseline, p.To, p.From)
	case r.Replayed.Turn != 0:
		return refuse(RefusedStaleSource, "receipt %s replayed %d turns of context first, so it says nothing about a fresh start", short(r.ID), r.Replayed.Turn)
	}
	if err := failing(*r, pol); err != nil {
		return err
	}
	switch {
	case now.Sub(r.MadeAt) > pol.MaxAge:
		return refuse(RefusedStale, "receipt %s was made %s, more than %d days ago; run the eval again", short(r.ID), r.MadeAt.Format(time.DateOnly), int(pol.MaxAge.Hours()/24))
	case r.MadeAt.After(now.Add(time.Hour)):
		return refuse(RefusedStale, "receipt %s says it was made %s, which is later than now", short(r.ID), r.MadeAt.Format(time.RFC3339))
	case pol.PriceVersion != "" && r.PriceVersion != pol.PriceVersion:
		return refuse(RefusedStale, "receipt %s was priced with table %s and the ledger now uses %s; run the eval again", short(r.ID), r.PriceVersion, pol.PriceVersion)
	}
	return nil
}

// failing says what a receipt fails to show, if anything: that the candidate does as
// well as the baseline, on enough pairs, for demonstrably less.
func failing(r Receipt, pol Policy) error {
	id := short(r.ID)
	switch {
	case !r.Compared:
		return refuse(RefusedFailing, "receipt %s has no baseline to compare with; run the eval with --baseline", id)
	case r.PromptVariant:
		return refuse(RefusedFailing, "receipt %s changed the prompt as well as the model, so it doesn't measure the model", id)
	case r.Pairs < pol.MinPairs:
		return refuse(RefusedFailing, "receipt %s has %d pairs, and a route needs at least %d", id, r.Pairs, pol.MinPairs)
	case r.BaselineSuccess.K == 0:
		return refuse(RefusedFailing, "receipt %s: the baseline never succeeded, so the runs show nothing about quality", id)
	case r.WorseOnly > r.BetterOnly:
		return refuse(RefusedFailing, "receipt %s: %s failed in %d pairs %s passed, and passed in only %d it failed (success %s vs %s)",
			id, r.Candidate, r.WorseOnly, r.Baseline, r.BetterOnly, r.CandidateSuccess, r.BaselineSuccess)
	case !r.CostComplete || r.CostPairs < r.Pairs || r.BaselineCostUSD == nil || r.CandidateCostUSD == nil:
		return refuse(RefusedFailing, "receipt %s: not every run had a price, so the saving isn't measured", id)
	case !r.CostDelta.Defined || r.CostDelta.Hi >= 0:
		return refuse(RefusedFailing, "receipt %s doesn't show %s is cheaper: cost per run %+.4f USD, interval up to %+.4f", id, r.Candidate, r.CostDelta.Mean, r.CostDelta.Hi)
	}
	return nil
}

// Decision is a route taken: the segment runs on To instead of From.
type Decision struct {
	Segment Segment `json:"segment"`
	From    string  `json:"from"`
	To      string  `json:"to"`
	Receipt Receipt `json:"receipt"`
}
