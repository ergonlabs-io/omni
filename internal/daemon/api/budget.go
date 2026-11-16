package api

import (
	"context"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// Budget is what a person has said native sessions may spend. A zero limit is one
// nobody set. admit is the one place these are read.
type Budget struct {
	SessionTokens  int64
	SessionDollars float64
	DayTokens      int64
	DayDollars     float64
	// SessionMinutes is for wrapped agents, whose proxy keeps it. admit doesn't read it.
	SessionMinutes int64
	// Message and channel limits are enforced on peer delivery, with defaults when unset.
	WakeDayWakes       int64
	WakeDayTokens      int64
	MessageMaxHops     int64
	ChannelDayMessages int64
	ChannelDayTokens   int64
	// MessageMaxBytes bounds one message between sessions, encoded.
	MessageMaxBytes int64
	// Broken names a key that can't be read as a limit.
	Broken string
}

// spending is what some model calls add up to. A count of calls that couldn't be
// measured sits beside each figure, because those make it a floor, and a floor can't
// show that a budget has room.
type spending struct {
	Tokens    int64   `json:"tokens,omitempty"`    // as loop.Spend counts them
	Dollars   float64 `json:"dollars,omitempty"`   // at list price
	Unpriced  int     `json:"unpriced,omitempty"`  // calls Dollars has nothing for
	Uncounted int     `json:"uncounted,omitempty"` // calls that reported no tokens
}

func (u *spending) add(more spending) {
	u.Tokens += more.Tokens
	u.Dollars += more.Dollars
	u.Unpriced += more.Unpriced
	u.Uncounted += more.Uncounted
}

// since is what has been spent past an earlier figure.
func (u spending) since(before spending) spending {
	return spending{Tokens: u.Tokens - before.Tokens, Dollars: u.Dollars - before.Dollars, Unpriced: u.Unpriced - before.Unpriced, Uncounted: u.Uncounted - before.Uncounted}
}

// dayOf is the calendar day a moment fell on, here. A fold keeps the day as it was
// when it counted the call, so a person changing time zone moves no spending between
// days until something rebuilds it, which can't matter by more than those hours.
func dayOf(at time.Time) string { return at.Format(time.DateOnly) }

// charge adds a usage item to the day it reached the log. A call that crosses midnight
// counts towards the day it ended, when its cost could first be known.
func (f *fold) charge(u event.Usage, ms int64) {
	if u.Scope != loop.ModelCallScope {
		return
	}
	at := time.UnixMilli(ms)
	cost := usageSpend(u, at)
	if f.days == nil {
		f.days = map[string]spending{}
	}
	day := f.days[dayOf(at)]
	day.add(cost)
	f.days[dayOf(at)] = day
}

// usageSpend is what a usage item counts for, by the rule a wrapped agent's proxy
// counts by too.
func usageSpend(u event.Usage, at time.Time) spending {
	var cost spending
	for _, m := range u.Models {
		cost.add(spending(ledger.DefaultPrices().BudgetSpend(m, at)))
	}
	return cost
}

// dayUse adds up today across every session, native and wrapped. It stats every
// session, so only a day's limit pays for it.
func (s *Server) dayUse(ctx context.Context) (spending, error) {
	sums, err := s.sums.all(ctx)
	if err != nil {
		return spending{}, err
	}
	today := dayOf(s.now())
	var used spending
	for _, sum := range sums {
		if sum.meta.Kind == nativeKind {
			used.add(sum.fold.days[today])
		}
	}
	// Wrapped agents' calls are in the day ledger, which their proxies write. Native
	// sessions' are there too, for those proxies to read, and are counted here from
	// their logs instead, so no call counts twice.
	if s.cfg.Spend != nil {
		wrapped, err := s.cfg.Spend.Today(s.now(), breaker.KindWrapped)
		if err != nil {
			return spending{}, err
		}
		used.add(spending(wrapped))
		// The skill generator's calls are no session's, and are only in the ledger.
		gen, err := s.cfg.Spend.Today(s.now(), breaker.KindSkillGenerator)
		if err != nil {
			return spending{}, err
		}
		used.add(spending(gen))
	}
	return used, nil
}

// budget reads the budget, and refuses one that can't be read.
func (s *Server) budget(project event.ProjectID) (Budget, error) {
	if s.cfg.Budget == nil {
		return Budget{}, nil
	}
	b, err := s.cfg.Budget(project)
	if err != nil {
		return Budget{}, &loop.LimitError{Limit: loop.LimitBudget, Text: fmt.Sprintf("the budget in omni.conf can't be read, so nothing can be spent until it's fixed: %v", err)}
	}
	if b.Broken != "" {
		return Budget{}, &loop.LimitError{Limit: loop.LimitBudget, Text: fmt.Sprintf("%s in omni.conf can't be a limit, so nothing can be spent until it's fixed", b.Broken)}
	}
	return b, nil
}

// What a budget covers, as admit tells overBudget.
const (
	scopeSession = "session"
	scopeDay     = "day"
)

// unpricedModel is a dollar budget meeting a model it can't measure.
func unpricedModel(model, cap string, limit float64) error {
	text := fmt.Sprintf("omni has no price for %s, so a budget in dollars can't be kept to: take it out of omni.conf or use a budget in tokens", model)
	return &loop.LimitError{Limit: loop.LimitBudget, Text: text, Breaker: &event.Breaker{Cap: cap, Unit: breaker.UnitDollars, Limit: limit}}
}

// overBudget says if some spending has used up a budget, or can't show that it hasn't.
// A limit of zero is one nobody set.
func overBudget(scope string, used spending, tokens int64, dollars float64) error {
	who, after := "this session has", "raise it in omni.conf, or clear it with `omni breaker clear`, to go on"
	if scope == scopeDay {
		who, after = "sessions have", "it starts again at midnight, or raise it in omni.conf or clear it with `omni breaker clear` to go on"
	}
	key := "budget." + scope + "_max_"
	var text string
	tokenCap := &event.Breaker{Cap: scope + "_max_tokens", Unit: breaker.UnitTokens, Limit: float64(tokens)}
	dollarCap := &event.Breaker{Cap: scope + "_max_dollars", Unit: breaker.UnitDollars, Limit: dollars}
	var cap *event.Breaker
	switch {
	case tokens > 0 && used.Uncounted > 0:
		cap = tokenCap
		text = fmt.Sprintf("%s made %d model calls that reported no tokens, so %stokens can't be kept to: take it out of omni.conf or use a backend that reports them", who, used.Uncounted, key)
	case tokens > 0 && used.Tokens >= tokens:
		tokenCap.Value = ptr(float64(used.Tokens))
		cap = tokenCap
		text = fmt.Sprintf("%s spent the %d tokens of %stokens: %s", who, tokens, key, after)
	case dollars > 0 && used.Unpriced > 0:
		cap = dollarCap
		text = fmt.Sprintf("%s made %d model calls omni has no price for, so %sdollars can't be kept to: take it out of omni.conf or use a budget in tokens", who, used.Unpriced, key)
	case dollars > 0 && used.Dollars >= dollars:
		dollarCap.Value = ptr(used.Dollars)
		cap = dollarCap
		text = fmt.Sprintf("%s spent the $%g of %sdollars: %s", who, dollars, key, after)
	default:
		return nil
	}
	return &loop.LimitError{Limit: loop.LimitBudget, Text: text, Breaker: cap}
}

func ptr[T any](v T) *T { return &v }
