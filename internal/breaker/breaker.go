// Package breaker holds circuit breakers: limits that stop a session before a
// runaway agent costs money, and keep the work it has done.
//
// A wrapped agent's breaker lives in its proxy, which refuses a model call over a
// limit with an error in the provider's own shape. A native session's limits are
// kept by the daemon before each model call, by the same counting rule, and both
// write what they spend to one day ledger, so a day's limit covers every session
// once. A trip is sticky: every later model call is refused until a person clears
// it from the CLI, with a new limit or a one-off allowance.
package breaker

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// The caps, by the [budget] key that sets each. CapLoop has no key: it is always on.
const (
	CapSessionTokens   = "session_max_tokens"
	CapSessionDollars  = "session_max_dollars"
	CapDayTokens       = "day_max_tokens"
	CapDayDollars      = "day_max_dollars"
	CapSessionMinutes  = "session_max_minutes"
	CapChannelMessages = "channel_day_max_messages"
	CapChannelTokens   = "channel_day_max_tokens"
	CapMessageLoop     = "message_loop"
	CapLoop            = "identical_requests"
)

// Caps lists every cap, in the order they are checked.
var Caps = []string{CapSessionMinutes, CapSessionTokens, CapSessionDollars, CapDayTokens, CapDayDollars, CapLoop, CapChannelMessages, CapChannelTokens, CapMessageLoop}

// The units a cap's limit and value are in.
const (
	UnitMessages = "messages"
	UnitTokens   = "tokens"
	UnitDollars  = "dollars"
	UnitMinutes  = "minutes"
	UnitRepeats  = "repeats"
)

// UnitOf says what a cap counts in.
func UnitOf(cap string) string {
	switch cap {
	case CapChannelMessages:
		return UnitMessages
	case CapSessionTokens, CapDayTokens, CapChannelTokens:
		return UnitTokens
	case CapSessionDollars, CapDayDollars:
		return UnitDollars
	case CapSessionMinutes:
		return UnitMinutes
	case CapLoop, CapMessageLoop:
		return UnitRepeats
	}
	return ""
}

// Loop detection. A model call that sends the same request as LoopRepeats-1 earlier
// ones, each of which got an answer, all inside LoopWindow, is the LoopRepeats-th and
// is refused. A request sent again after an error or a cut response is a retry and
// doesn't count, as agents retry a failed call with the same body.
const (
	LoopRepeats = 5
	LoopWindow  = 10 * time.Minute
)

// StopAfter is how long a wrapped agent goes on after a trip before omni stops it. It
// is the time a person has to clear the trip; the agent's model calls are refused all
// the while, so it can spend nothing.
const StopAfter = time.Minute

// The kinds of session a breaker is for.
const (
	KindWrapped = "wrapped"
	KindNative  = "native"
	KindChannel = "channel"
	// KindSkillGenerator is the skill generator's one call per generation: no
	// session's, and counted towards the day's limits like any.
	KindSkillGenerator = "skill_generator"
)

// Limits are what a person said a session may do. A zero limit is one nobody set.
// Loop is how many identical requests trip, LoopRepeats if zero.
type Limits struct {
	SessionTokens  int64
	SessionDollars float64
	DayTokens      int64
	DayDollars     float64
	SessionMinutes int64
	Loop           int
}

// Any says whether some cap has a limit, other than the loop's, which always has.
func (l Limits) Any() bool {
	return l.SessionTokens > 0 || l.SessionDollars > 0 || l.DayTokens > 0 || l.DayDollars > 0 || l.SessionMinutes > 0
}

func (l Limits) get(cap string) float64 {
	switch cap {
	case CapSessionTokens:
		return float64(l.SessionTokens)
	case CapSessionDollars:
		return l.SessionDollars
	case CapDayTokens:
		return float64(l.DayTokens)
	case CapDayDollars:
		return l.DayDollars
	case CapSessionMinutes:
		return float64(l.SessionMinutes)
	case CapLoop:
		if l.Loop == 0 {
			return LoopRepeats
		}
		return float64(l.Loop)
	}
	return 0
}

func (l *Limits) set(cap string, v float64) {
	switch cap {
	case CapSessionTokens:
		l.SessionTokens = int64(v)
	case CapSessionDollars:
		l.SessionDollars = v
	case CapDayTokens:
		l.DayTokens = int64(v)
	case CapDayDollars:
		l.DayDollars = v
	case CapSessionMinutes:
		l.SessionMinutes = int64(v)
	case CapLoop:
		l.Loop = int(v)
	}
}

// With is the limits a session has once a person's clearances are applied, in the
// order they were given. A new limit replaces what there was; an allowance is added
// to it. An allowance on a cap nobody set means nothing, as there is nothing to add
// to. The loop's allowance only starts its count again, which apply does.
func (l Limits) With(clears []Clearance) Limits {
	for _, c := range clears {
		if c.Limit != nil {
			l.set(c.Cap, *c.Limit)
		}
		if c.Allow != nil && c.Cap != CapLoop {
			if cur := l.get(c.Cap); cur > 0 {
				l.set(c.Cap, cur+*c.Allow)
			}
		}
	}
	return l
}

// Trip is a cap a session reached.
type Trip struct {
	Session string  `json:"session"`
	Kind    string  `json:"kind"`
	Cap     string  `json:"cap"`
	Unit    string  `json:"unit"`
	Limit   float64 `json:"limit"`
	// Value is what had been reached, or nil where it can't be known.
	Value *float64  `json:"value,omitempty"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	// PID is the process that holds the session's breaker: omni's own, for a wrapped
	// agent, or the daemon's.
	PID int `json:"pid,omitempty"`
}

// Notice is the trip as an item for the session's log.
func (t Trip) Notice() event.Notice {
	return event.Notice{Level: "error", Code: event.NoticeBreakerTripped, Text: t.Text,
		Breaker: &event.Breaker{Cap: t.Cap, Unit: t.Unit, Limit: t.Limit, Value: t.Value}}
}

// Clearance is a person letting a session past a cap it reached.
type Clearance struct {
	ID      string    `json:"id"`
	Session string    `json:"session"`
	Cap     string    `json:"cap"`
	Limit   *float64  `json:"limit,omitempty"` // a new limit, for the rest of the session
	Allow   *float64  `json:"allow,omitempty"` // a one-off allowance on top of the limit
	At      time.Time `json:"at"`
	By      string    `json:"by"`
}

// Notice is the clearance as an item for the session's log, about the trip it cleared.
func (c Clearance) Notice(t Trip) event.Notice {
	what := "a one-off allowance of " + Amount(t.Unit, deref(c.Allow))
	if c.Limit != nil {
		what = "a new limit of " + Amount(t.Unit, *c.Limit)
	}
	return event.Notice{Level: "info", Code: event.NoticeBreakerCleared,
		Text: fmt.Sprintf("%s cleared %s with %s", c.By, t.Cap, what),
		Breaker: &event.Breaker{Cap: t.Cap, Unit: t.Unit, Limit: t.Limit, Value: t.Value,
			NewLimit: c.Limit, Allow: c.Allow, By: c.By}}
}

// Amount says a figure in a cap's unit.
func Amount(unit string, v float64) string {
	switch unit {
	case UnitMessages:
		return strconv.FormatFloat(v, 'f', 0, 64) + " messages"
	case UnitDollars:
		return "$" + strconv.FormatFloat(v, 'f', -1, 64)
	case UnitTokens:
		return strconv.FormatFloat(v, 'f', 0, 64) + " tokens"
	case UnitMinutes:
		return strconv.FormatFloat(v, 'f', -1, 64) + " minutes"
	case UnitRepeats:
		return strconv.FormatFloat(v, 'f', 0, 64) + " identical requests"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func deref(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// Config is what a Breaker keeps to.
type Config struct {
	Session string
	Kind    string
	Limits  Limits
	// Day is where every session's spending today is kept. Nil counts this session's
	// own, which is the least a day can have spent.
	Day *Day
	// Store is where trips and clearances are kept. Nil keeps them in memory, and no
	// person can clear a trip.
	Store  *Store
	Prices *ledger.PriceTable // nil is ledger.DefaultPrices
	Now    func() time.Time   // nil is time.Now
	PID    int
	// OnTrip and OnClear are told of a trip and of a person clearing one, once each.
	// They are called with no lock held.
	OnTrip  func(Trip)
	OnClear func(Clearance, Trip)
}

// Breaker keeps one session to its limits.
type Breaker struct {
	cfg   Config
	start time.Time

	mu      sync.Mutex
	limits  Limits
	cleared int // how many of the store's clearances have been applied
	clearAt int64
	spent   ledger.Spend
	today   ledger.Spend // this session's own, for a nil Day
	todayOn string
	trip    *Trip
	tripAt  time.Time
	loop    loopWatch
}

// New starts a breaker. The session's wall clock starts now.
func New(cfg Config) *Breaker {
	if cfg.Prices == nil {
		cfg.Prices = ledger.DefaultPrices()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Breaker{cfg: cfg, start: cfg.Now(), limits: cfg.Limits}
}

// Request is a model call about to go out.
type Request struct {
	Model string // what it asks for
	Body  []byte
}

// Ticket is an admitted call, to be told how it ended.
type Ticket struct {
	b     *Breaker
	model string
	seen  *sighting
}

// Admit says whether a model call can go out: nil, with a ticket for its response,
// or the trip that stops it. A trip stays until a person clears it.
func (b *Breaker) Admit(req Request) (*Ticket, *Trip) {
	now := b.cfg.Now()
	fp := fingerprint(req.Body)
	b.mu.Lock()
	cleared := b.refreshLocked(now)
	trip := b.trip
	if trip == nil {
		trip = b.checkLocked(now, req.Model, fp)
	}
	var t *Ticket
	if trip == nil {
		t = &Ticket{b: b, model: req.Model, seen: b.loop.sent(fp, now)}
	}
	fresh := trip != nil && b.trip == nil
	if fresh {
		b.tripLocked(trip, now)
	}
	b.mu.Unlock()
	b.tell(cleared, fresh, trip)
	if trip != nil {
		return nil, trip
	}
	return t, nil
}

// Check applies a person's clearances and trips the session's wall clock if it has
// run out, without a call to admit: a wrapped agent sitting idle still runs out of
// time. It returns the trip the session is under, if any, and when it tripped.
func (b *Breaker) Check() (*Trip, time.Time) {
	now := b.cfg.Now()
	b.mu.Lock()
	cleared := b.refreshLocked(now)
	var fresh *Trip
	if b.trip == nil {
		if t := b.wallLocked(now); t != nil {
			b.tripLocked(t, now)
			fresh = t
		}
	}
	trip, at := b.trip, b.tripAt
	b.mu.Unlock()
	b.tell(cleared, fresh != nil, fresh)
	return trip, at
}

// Tripped is the trip the session is under, if any.
func (b *Breaker) Tripped() *Trip {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.trip
}

// Spent is what the session has spent since its breaker started.
func (b *Breaker) Spent() ledger.Spend {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent
}

// clearedTrip is a clearance and the trip it lifted, for OnClear.
type clearedTrip struct {
	c    Clearance
	trip Trip
}

func (b *Breaker) tell(cleared []clearedTrip, fresh bool, trip *Trip) {
	if b.cfg.OnClear != nil {
		for _, c := range cleared {
			b.cfg.OnClear(c.c, c.trip)
		}
	}
	if fresh && b.cfg.OnTrip != nil {
		b.cfg.OnTrip(*trip)
	}
}

func (b *Breaker) tripLocked(t *Trip, now time.Time) {
	t.Session, t.Kind, t.At, t.PID = b.cfg.Session, b.cfg.Kind, now, b.cfg.PID
	b.trip, b.tripAt = t, now
	if b.cfg.Store != nil {
		if err := b.cfg.Store.Trip(*t); err != nil {
			t.Text += fmt.Sprintf(" (omni couldn't record the trip, so it can't be cleared: %v)", err)
		}
	}
}

// refreshLocked applies clearances a person has given since the last look. One that
// names the cap the session tripped on lifts the trip, if it leaves room.
func (b *Breaker) refreshLocked(now time.Time) []clearedTrip {
	if b.cfg.Store == nil {
		return nil
	}
	mod := b.cfg.Store.clearsChanged(b.cfg.Session)
	if mod == b.clearAt {
		return nil
	}
	b.clearAt = mod
	clears, err := b.cfg.Store.Clearances(b.cfg.Session)
	if err != nil || len(clears) <= b.cleared {
		return nil
	}
	fresh := clears[b.cleared:]
	b.cleared = len(clears)
	b.limits = b.limits.With(fresh)
	var out []clearedTrip
	for _, c := range fresh {
		if c.Cap == CapLoop {
			b.loop.reset()
		}
		if b.trip == nil || c.Cap != b.trip.Cap {
			continue
		}
		trip := *b.trip
		b.trip = nil
		if again := b.checkLocked(now, "", ""); again != nil && again.Cap == trip.Cap {
			// Not enough: the trip stands, at its new limit.
			b.tripLocked(again, b.tripAt)
			continue
		}
		_ = b.cfg.Store.Untrip(b.cfg.Session)
		out = append(out, clearedTrip{c, trip})
	}
	return out
}

// checkLocked is every cap, in order. fp is "" when there is no request to check.
func (b *Breaker) checkLocked(now time.Time, model, fp string) *Trip {
	if t := b.wallLocked(now); t != nil {
		return t
	}
	l := b.limits
	if t := over(CapSessionTokens, l.SessionTokens, b.spent, "this session has", "this run of the agent"); t != nil {
		return t
	}
	if l.SessionDollars > 0 || l.DayDollars > 0 {
		if model != "" && !b.cfg.Prices.Priced(model, now) {
			cap, limit := CapSessionDollars, l.SessionDollars
			if limit == 0 {
				cap, limit = CapDayDollars, l.DayDollars
			}
			return &Trip{Cap: cap, Unit: UnitDollars, Limit: limit,
				Text: fmt.Sprintf("omni has no price for %s, so budget.%s can't be kept to: take it out of omni.conf or use a limit in tokens", model, cap)}
		}
	}
	if t := overDollars(CapSessionDollars, l.SessionDollars, b.spent, "this session has"); t != nil {
		return t
	}
	if l.DayTokens > 0 || l.DayDollars > 0 {
		today := b.todayLocked(now)
		if t := over(CapDayTokens, l.DayTokens, today, "sessions have", "today"); t != nil {
			return t
		}
		if t := overDollars(CapDayDollars, l.DayDollars, today, "sessions have"); t != nil {
			return t
		}
	}
	if fp != "" {
		if n := b.loop.repeats(fp, now); n+1 >= int(l.get(CapLoop)) {
			v := float64(n + 1)
			return &Trip{Cap: CapLoop, Unit: UnitRepeats, Limit: l.get(CapLoop), Value: &v,
				Text: fmt.Sprintf("this agent sent the same request %d times in %s, each after an answer, which is a loop: omni refused it", n+1, LoopWindow)}
		}
	}
	return nil
}

func (b *Breaker) wallLocked(now time.Time) *Trip {
	limit := b.limits.SessionMinutes
	if limit <= 0 {
		return nil
	}
	ran := now.Sub(b.start)
	if ran < time.Duration(limit)*time.Minute {
		return nil
	}
	v := float64(int64(ran / time.Minute))
	return &Trip{Cap: CapSessionMinutes, Unit: UnitMinutes, Limit: float64(limit), Value: &v,
		Text: fmt.Sprintf("this agent has run for %s, the %d minutes of budget.session_max_minutes", ran.Round(time.Second), limit)}
}

// over is a token cap. A call that reported no tokens can't be measured, so a token
// cap can't be kept to once there is one.
func over(cap string, limit int64, used ledger.Spend, who, what string) *Trip {
	if limit <= 0 {
		return nil
	}
	if used.Uncounted > 0 {
		return &Trip{Cap: cap, Unit: UnitTokens, Limit: float64(limit),
			Text: fmt.Sprintf("%s made %d model calls that reported no tokens, so budget.%s can't be kept to", who, used.Uncounted, cap)}
	}
	if used.Tokens < limit {
		return nil
	}
	v := float64(used.Tokens)
	return &Trip{Cap: cap, Unit: UnitTokens, Limit: float64(limit), Value: &v,
		Text: fmt.Sprintf("%s spent %d tokens %s, over the %d of budget.%s", who, used.Tokens, what, limit, cap)}
}

// overDollars is a dollar cap. A call to a model with no price can't be measured, so
// a dollar cap can't be kept to once there is one: its value is unknown.
func overDollars(cap string, limit float64, used ledger.Spend, who string) *Trip {
	if limit <= 0 {
		return nil
	}
	if used.Unpriced > 0 {
		return &Trip{Cap: cap, Unit: UnitDollars, Limit: limit,
			Text: fmt.Sprintf("%s made %d model calls omni has no price for, so budget.%s can't be kept to", who, used.Unpriced, cap)}
	}
	if used.Dollars < limit {
		return nil
	}
	v := used.Dollars
	return &Trip{Cap: cap, Unit: UnitDollars, Limit: limit, Value: &v,
		Text: fmt.Sprintf("%s spent $%.2f at list price, over the $%g of budget.%s", who, used.Dollars, limit, cap)}
}

// todayLocked is what every session has spent today, by the person's clock.
func (b *Breaker) todayLocked(now time.Time) ledger.Spend {
	if b.cfg.Day != nil {
		s, err := b.cfg.Day.Today(now, "")
		if err != nil {
			// What was spent can't be read, so it can't be shown to have room.
			return ledger.Spend{Uncounted: 1, Unpriced: 1}
		}
		return s
	}
	if b.todayOn != DayOf(now) {
		return ledger.Spend{}
	}
	return b.today
}

// Done says how an admitted call ended: its status, and what its response said it
// used. A failed call that reported nothing spent nothing, as a native session's
// doesn't. An answer that reported nothing can't be measured.
func (t *Ticket) Done(status int, resp ledger.Response, provider string) {
	if t == nil {
		return
	}
	b := t.b
	now := b.cfg.Now()
	ok := status >= 200 && status < 300
	var spend ledger.Spend
	if ok || resp.Tokens != (ledger.Tokens{}) {
		u := resp.ModelUsage(provider)
		if u.Model == "" {
			u.Model = t.model
		}
		spend = b.cfg.Prices.BudgetSpend(u, now)
	}
	b.mu.Lock()
	b.spent.Add(spend)
	if day := DayOf(now); b.todayOn != day {
		b.todayOn, b.today = day, ledger.Spend{}
	}
	b.today.Add(spend)
	if ok && t.seen != nil {
		t.seen.answered = true
	}
	b.mu.Unlock()
	if b.cfg.Day != nil && spend != (ledger.Spend{}) {
		_ = b.cfg.Day.Add(Entry{At: now, Session: b.cfg.Session, Kind: b.cfg.Kind, Spend: spend})
	}
}

// Watch checks the breaker every tick until ctx ends: it applies clearances, trips
// the wall clock of an agent that has gone quiet, and calls stop, once, when a trip
// has stood for after without a person clearing it. That trip is final.
func (b *Breaker) Watch(ctx context.Context, tick, after time.Duration, stop func(Trip)) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		if trip, at := b.Check(); trip != nil && b.cfg.Now().Sub(at) >= after {
			stop(*trip)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
