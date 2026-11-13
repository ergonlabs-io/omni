// Package routing decides which segments of a session's work may run on another
// model (L-09). Only a fresh-context segment may, which today is a child started
// without its parent's context, and only on a proposal that carries an eval receipt:
// what L-08's replay-as-eval measured when that work ran on the other model.
//
// A session's own model never changes here. That is pinned in the loop: see
// loop.ModelPinned.
package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/eval"
)

// Replayed is what an eval replayed: the point of a recorded session it started from.
type Replayed struct {
	Session string `json:"session"`
	// Turn is how many of the session's turns came before the runs. 0 is a start from
	// nothing, which is the only kind of start a fresh-context segment is.
	Turn int    `json:"turn"`
	Seq  uint64 `json:"seq"`
	// PromptSHA256 is a hash of the input every run was given; the prompt itself stays
	// in the session's log.
	PromptSHA256 string `json:"prompt_sha256"`
}

// Score is k successes out of n runs.
type Score struct {
	K int `json:"k"`
	N int `json:"n"`
}

func (s Score) String() string { return fmt.Sprintf("%d/%d", s.K, s.N) }

// Delta is a paired difference, candidate less baseline, with its interval.
type Delta struct {
	Mean    float64 `json:"mean"`
	Lo      float64 `json:"lo"`
	Hi      float64 `json:"hi"`
	Defined bool    `json:"defined"`
}

// Receipt is the evidence a routing proposal stands on: one variant arm of an L-08
// experiment against its baseline. It is a summary, made by FromReport; the report
// itself is named by its hash.
type Receipt struct {
	// ID is a hash of everything else here, so a receipt edited by hand doesn't pass.
	ID       string   `json:"id"`
	Replayed Replayed `json:"replayed"`
	// Baseline is the model the recorded session ran on, Candidate the arm's.
	Baseline  string `json:"baseline_model"`
	Candidate string `json:"candidate_model"`
	Arm       string `json:"arm"`
	// PromptVariant says the arm changed the prompt too, so it doesn't measure a model.
	PromptVariant bool     `json:"prompt_variant,omitempty"`
	RunsPerArm    int      `json:"runs_per_arm"`
	Checks        []string `json:"checks"`
	// Compared says the report ran a baseline and paired it with this arm. Without one
	// there are no pairs, and nothing below that speaks of them.
	Compared         bool    `json:"compared"`
	Pairs            int     `json:"pairs"`
	BaselineSuccess  Score   `json:"baseline_success"`
	CandidateSuccess Score   `json:"candidate_success"`
	BetterOnly       int     `json:"better_only"`
	WorseOnly        int     `json:"worse_only"`
	SignP            float64 `json:"sign_p"`
	// Mean cost of a run on each side, in list-price USD; nil is unpriced.
	BaselineCostUSD  *float64 `json:"baseline_cost_usd"`
	CandidateCostUSD *float64 `json:"candidate_cost_usd"`
	// CostComplete says every run on both sides had a price.
	CostComplete bool      `json:"cost_complete"`
	CostPairs    int       `json:"cost_pairs"`
	CostDelta    Delta     `json:"cost_delta_usd"`
	PriceVersion string    `json:"price_version"`
	MadeAt       time.Time `json:"made_at"`
	ReportSHA256 string    `json:"report_sha256"`
}

// FromReport makes the receipt for one variant arm of a report. raw is the report as
// it was written, which the receipt names by hash. It refuses only what isn't a
// receipt at all: an arm the report doesn't have, or its baseline. Whether the
// receipt is good enough to route on is Check's to say.
func FromReport(r *eval.Report, arm string, raw []byte, now time.Time) (Receipt, error) {
	var found *eval.ArmReport
	var base *eval.ArmReport
	for i := range r.Arms {
		switch {
		case r.Arms[i].Baseline:
			base = &r.Arms[i]
		case r.Arms[i].Name == arm:
			found = &r.Arms[i]
		}
	}
	switch {
	case arm == eval.BaselineName:
		return Receipt{}, fmt.Errorf("routing: %q is the baseline; name the arm that ran the other model", arm)
	case found == nil:
		return Receipt{}, fmt.Errorf("routing: the report has no arm %q", arm)
	case found.Variant.Model == "":
		return Receipt{}, fmt.Errorf("routing: arm %q didn't run another model", arm)
	}
	reportSum := sha256.Sum256(raw)
	promptSum := sha256.Sum256([]byte(r.Source.Prompt))
	rc := Receipt{
		Replayed: Replayed{Session: string(r.Source.Session), Turn: r.Source.Turn, Seq: r.Source.Seq,
			PromptSHA256: hex.EncodeToString(promptSum[:])},
		Baseline:         r.Source.Model,
		Candidate:        found.Variant.Model,
		Arm:              found.Name,
		PromptVariant:    found.Variant.Prompt != "",
		RunsPerArm:       r.RunsPerArm,
		Checks:           append([]string{}, r.Checks...),
		CandidateSuccess: Score{found.Success.K, found.Success.N},
		CandidateCostUSD: found.CostUSD,
		CostComplete:     found.CostComplete && found.CostRuns == found.Observed,
		PriceVersion:     r.PriceVersion,
		MadeAt:           now.UTC().Truncate(time.Second),
		ReportSHA256:     hex.EncodeToString(reportSum[:]),
	}
	if base != nil {
		rc.BaselineCostUSD = base.CostUSD
		rc.CostComplete = rc.CostComplete && base.CostComplete && base.CostRuns == base.Observed
	}
	for _, c := range r.Comparisons {
		if c.Arm != arm {
			continue
		}
		rc.Compared = true
		rc.Pairs = c.Pairs
		rc.BaselineSuccess = Score{c.Success.Baseline.K, c.Success.Baseline.N}
		rc.CandidateSuccess = Score{c.Success.Arm.K, c.Success.Arm.N}
		rc.BetterOnly, rc.WorseOnly, rc.SignP = c.Success.BetterOnly, c.Success.WorseOnly, c.Success.P
		rc.CostPairs = c.CostPairs
		rc.CostDelta = Delta{Mean: c.CostUSD.Mean, Lo: c.CostUSD.Lo, Hi: c.CostUSD.Hi, Defined: c.CostUSD.Defined}
	}
	rc.ID = rc.digest()
	return rc, nil
}

// digest is the hash of the receipt with no ID.
func (r Receipt) digest() string {
	r.ID = ""
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Summary is the receipt as a person reads it, in a line.
func (r Receipt) Summary() string {
	cost := "cost unpriced"
	if r.CostDelta.Defined {
		cost = fmt.Sprintf("cost per run %+.4f USD (%+.4f to %+.4f)", r.CostDelta.Mean, r.CostDelta.Lo, r.CostDelta.Hi)
	}
	return fmt.Sprintf("receipt %s: %s vs %s from turn %d of %s, %d pairs, success %s vs %s, %s, prices %s, made %s",
		short(r.ID), r.Candidate, r.Baseline, r.Replayed.Turn, r.Replayed.Session, r.Pairs,
		r.CandidateSuccess, r.BaselineSuccess, cost, r.PriceVersion, r.MadeAt.Format(time.DateOnly))
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
