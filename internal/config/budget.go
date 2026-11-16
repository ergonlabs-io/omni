package config

import (
	"fmt"
	"math"
)

// Budget is what [budget] says. A zero limit is one nobody set.
type Budget struct {
	SessionTokens  int64
	SessionDollars float64
	DayTokens      int64
	DayDollars     float64
	// SessionMinutes is how long a wrapped agent may run. A native session is held to
	// its tree's limits and native.max_steps instead.
	SessionMinutes int64
	// Message and channel limits are enforced on peer delivery, with defaults when unset.
	WakeDayWakes       int64
	WakeDayTokens      int64
	MessageMaxHops     int64
	ChannelDayMessages int64
	ChannelDayTokens   int64
	// MessageMaxBytes bounds one message between sessions, encoded, with a default
	// when unset.
	MessageMaxBytes int64
	// Broken names a key that holds something that can't be a limit. What it was meant
	// to allow can't be told, so nothing runs until that's fixed.
	Broken string
}

// ModelSpend is the part of [budget] that limits model spending, with no peer
// delivery limits: what a client shows when a person adds a key. Its fields match
// the daemon API's BudgetLimits, so one converts to the other.
type ModelSpend struct {
	SessionTokens  int64
	SessionDollars float64
	DayTokens      int64
	DayDollars     float64
	SessionMinutes int64
	Broken         string
}

// ModelSpend returns b's model-spending limits.
func (b Budget) ModelSpend() ModelSpend {
	return ModelSpend{
		SessionTokens:  b.SessionTokens,
		SessionDollars: b.SessionDollars,
		DayTokens:      b.DayTokens,
		DayDollars:     b.DayDollars,
		SessionMinutes: b.SessionMinutes,
		Broken:         b.Broken,
	}
}

// Budget resolves [budget].
func (e *Effective) Budget() Budget {
	b := Budget{
		SessionTokens:      e.BudgetSessionTokens.V,
		SessionDollars:     e.BudgetSessionDollars.V,
		DayTokens:          e.BudgetDayTokens.V,
		DayDollars:         e.BudgetDayDollars.V,
		SessionMinutes:     e.BudgetSessionMinutes.V,
		WakeDayWakes:       e.BudgetWakeDayWakes.V,
		WakeDayTokens:      e.BudgetWakeDayTokens.V,
		MessageMaxHops:     e.BudgetMessageMaxHops.V,
		ChannelDayMessages: e.BudgetChannelDayMessages.V,
		ChannelDayTokens:   e.BudgetChannelDayTokens.V,
		MessageMaxBytes:    e.BudgetMessageMaxBytes.V,
	}
	switch {
	case e.BudgetWakeDayWakes.Source != "" && b.WakeDayWakes < 1:
		b.Broken = "budget.wake_day_max_wakes"
	case e.BudgetWakeDayTokens.Source != "" && b.WakeDayTokens < 1:
		b.Broken = "budget.wake_day_max_tokens"
	case e.BudgetMessageMaxHops.Source != "" && b.MessageMaxHops < 1:
		b.Broken = "budget.message_max_hops"
	case e.BudgetChannelDayMessages.Source != "" && b.ChannelDayMessages < 1:
		b.Broken = "budget.channel_day_max_messages"
	case e.BudgetChannelDayTokens.Source != "" && b.ChannelDayTokens < 1:
		b.Broken = "budget.channel_day_max_tokens"
	case e.BudgetMessageMaxBytes.Source != "" && (b.MessageMaxBytes < 1 || b.MessageMaxBytes > MessageBytesCeiling):
		b.Broken = "budget.message_max_bytes"
	case e.BudgetSessionTokens.Source != "" && b.SessionTokens < 1:
		b.Broken = "budget.session_max_tokens"
	case e.BudgetSessionDollars.Source != "" && !dollarsOK(b.SessionDollars):
		b.Broken = "budget.session_max_dollars"
	case e.BudgetDayTokens.Source != "" && b.DayTokens < 1:
		b.Broken = "budget.day_max_tokens"
	case e.BudgetDayDollars.Source != "" && !dollarsOK(b.DayDollars):
		b.Broken = "budget.day_max_dollars"
	case e.BudgetSessionMinutes.Source != "" && b.SessionMinutes < 1:
		b.Broken = "budget.session_max_minutes"
	}
	return b
}

// MessageBytesCeiling is the most budget.message_max_bytes can say: the size of an
// envelope the inbox takes at all. The setting can only lower it.
const MessageBytesCeiling = 64 << 10

// dollarsOK refuses what TOML can write and a budget can't be. NaN compares false with
// everything, so it could never be reached.
func dollarsOK(d float64) bool { return d > 0 && !math.IsInf(d, 0) }

// applyBudget overlays [budget] onto e. Unlike a key with a default, a bad value is
// kept: dropping it would leave no limit at all, so Budget reports it instead.
func applyBudget(e *Effective, r rawBudget, loc locator, issues *[]Issue) {
	refuse := func(path, shown string) {
		*issues = append(*issues, Issue{
			Path:    path,
			Message: fmt.Sprintf("%s can't be a budget (want more than 0), so sessions stop until it's fixed", shown),
			Source:  loc(path),
			Level:   LevelError,
		})
	}
	tokens := func(p *int64, path string, to *Value[int64]) {
		if p == nil {
			return
		}
		if *p < 1 {
			refuse(path, fmt.Sprint(*p))
		}
		*to = Value[int64]{*p, loc(path)}
	}
	dollars := func(p *float64, path string, to *Value[float64]) {
		if p == nil {
			return
		}
		if !dollarsOK(*p) {
			refuse(path, fmt.Sprint(*p))
		}
		*to = Value[float64]{*p, loc(path)}
	}
	tokens(r.SessionMaxTokens, "budget.session_max_tokens", &e.BudgetSessionTokens)
	dollars(r.SessionMaxDollars, "budget.session_max_dollars", &e.BudgetSessionDollars)
	tokens(r.DayMaxTokens, "budget.day_max_tokens", &e.BudgetDayTokens)
	dollars(r.DayMaxDollars, "budget.day_max_dollars", &e.BudgetDayDollars)
	tokens(r.WakeDayMaxWakes, "budget.wake_day_max_wakes", &e.BudgetWakeDayWakes)
	tokens(r.WakeDayMaxTokens, "budget.wake_day_max_tokens", &e.BudgetWakeDayTokens)
	tokens(r.MessageMaxHops, "budget.message_max_hops", &e.BudgetMessageMaxHops)
	tokens(r.ChannelDayMaxMessages, "budget.channel_day_max_messages", &e.BudgetChannelDayMessages)
	tokens(r.ChannelDayMaxTokens, "budget.channel_day_max_tokens", &e.BudgetChannelDayTokens)
	tokens(r.MessageMaxBytes, "budget.message_max_bytes", &e.BudgetMessageMaxBytes)
	if p := r.MessageMaxBytes; p != nil && *p > MessageBytesCeiling {
		*issues = append(*issues, Issue{
			Path:    "budget.message_max_bytes",
			Message: fmt.Sprintf("%d is over the most a message can be (%d bytes), so messages between sessions stop until it's fixed", *p, MessageBytesCeiling),
			Source:  loc("budget.message_max_bytes"),
			Level:   LevelError,
		})
	}
	tokens(r.SessionMaxMinutes, "budget.session_max_minutes", &e.BudgetSessionMinutes)
}

// Lines say what each cap does, for a person deciding whether to set one.
func (b Budget) Lines() []string {
	var lines []string
	if b.Broken != "" {
		lines = append(lines, fmt.Sprintf("%s can't be read as a cap, so no native session runs until it's fixed.", b.Broken))
	}
	if b.DayDollars > 0 {
		lines = append(lines, fmt.Sprintf("Every session together stops for the day once it has spent $%.2f at list price.", b.DayDollars))
	}
	if b.DayTokens > 0 {
		lines = append(lines, fmt.Sprintf("Every session together stops for the day after %d tokens.", b.DayTokens))
	}
	if b.SessionDollars > 0 {
		lines = append(lines, fmt.Sprintf("A session, with any it starts, stops once it has spent $%.2f at list price.", b.SessionDollars))
	}
	if b.SessionTokens > 0 {
		lines = append(lines, fmt.Sprintf("A session, with any it starts, stops after %d tokens.", b.SessionTokens))
	}
	if b.SessionMinutes > 0 {
		lines = append(lines, fmt.Sprintf("Claude Code and Codex sessions stop after %d minutes.", b.SessionMinutes))
	}
	if len(lines) == 0 {
		lines = append(lines, "No spend cap is set: native sessions can spend as much as your provider account allows. "+
			"A day's cap in dollars stops every session once it's reached, until the next day.")
	}
	return append(lines, "A cap is a circuit breaker: the session that reaches it stops, keeps its work, and says why. "+
		"Prices are list prices, so set a limit with your provider too.")
}
