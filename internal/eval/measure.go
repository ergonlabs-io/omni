package eval

import (
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

func evalSymlinks(p string) (string, error) { return filepath.EvalSymlinks(p) }

// Observation is what one run came to.
type Observation struct {
	Ending Ending `json:"ending"`
	Why    string `json:"why,omitempty"`
	// Checks is what each check found, in the order they were asked for.
	Checks []Verdict `json:"checks"`
	// Success says every check passed.
	Success bool `json:"success"`

	// CostUSD is the run's own model calls at list prices, and nil if none could be
	// priced. CostComplete says every call was priced, so nil or false is a floor.
	CostUSD      *float64 `json:"cost_usd"`
	CostComplete bool     `json:"cost_complete"`
	// Tokens are the run's own, by billing class; TokensComplete says none was missing.
	Tokens         Tokens `json:"tokens"`
	TokensComplete bool   `json:"tokens_complete"`
	// ModelCalls is how many calls the run made to a model, which is what its turns
	// came to. ToolCalls is how many tools it called.
	ModelCalls int   `json:"model_calls"`
	ToolCalls  int   `json:"tool_calls"`
	WallMs     int64 `json:"wall_ms"`
	// TimedOut says the run was stopped for taking too long.
	TimedOut bool `json:"timed_out,omitempty"`
}

// Tokens are counts by billing class, as the ledger reads them.
type Tokens struct {
	Input      int64 `json:"input"`
	CacheWrite int64 `json:"cache_write"`
	CacheRead  int64 `json:"cache_read"`
	Output     int64 `json:"output"`
}

// Total adds up every class.
func (t Tokens) Total() int64 { return t.Input + t.CacheWrite + t.CacheRead + t.Output }

// Measure reads a finished run: how it ended, what the checks say, and what it cost.
// Only the fork's own calls count, never the history it copied, which the recorded
// session already paid for.
func Measure(res RunResult, checks []Check, prices *ledger.PriceTable) Observation {
	t := Observe(res.Entries, res.TimedOut)
	obs := Observation{Ending: t.Ending, Why: t.Why, Success: true, WallMs: res.Wall.Milliseconds(), TimedOut: res.TimedOut,
		Checks: []Verdict{}, ToolCalls: len(t.Calls)}
	for _, c := range checks {
		v := c.Check(t)
		obs.Checks = append(obs.Checks, v)
		obs.Success = obs.Success && v.Status == Pass
	}
	rows := ledger.FromLog(res.Entries)
	obs.ModelCalls = len(rows)
	s := prices.Session(rows)
	if s.Priced > 0 || s.Unpriced == 0 {
		cost := s.Effective
		obs.CostUSD = &cost
	}
	obs.CostComplete = s.Exact()
	obs.TokensComplete = true
	for _, r := range rows {
		value := func(p *int64) int64 {
			if p == nil {
				return 0
			}
			return *p
		}
		writes := max(value(r.CacheWrite), value(r.CacheWrite5m)+value(r.CacheWrite1h)+value(r.CacheWrite30m)+value(r.CacheWrite12h))
		obs.Tokens.Input += value(r.Uncached)
		obs.Tokens.CacheWrite += writes
		obs.Tokens.CacheRead += value(r.CacheRead)
		obs.Tokens.Output += value(r.Output)
		if r.Uncached == nil || r.Output == nil || len(r.Flags) > 0 {
			obs.TokensComplete = false
		}
	}
	return obs
}
