// Package schedule is what a schedule is: when it runs, what it may spend, who wrote
// it and who said it could run. It starts nothing. The daemon owns the clock, and a
// firing is input on a session's log, so what happens then is what happens to any
// input.
//
// A schedule is a standing permission from a person, so what it can do is only ever
// narrowed here. Its prompt can't change after it is approved, nothing in a repository
// can make one, and the store is under the omni home, on the sandbox's floor.
package schedule

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	// DefaultExpiry is how long a recurring schedule lasts unless it says otherwise.
	DefaultExpiry = 7 * 24 * time.Hour
	// MaxExpiry is the longest a schedule can be set or extended to run for at once. It
	// is what makes "every recurring schedule ends" mean something.
	MaxExpiry = 30 * 24 * time.Hour
	// MinInterval is the shortest time a recurring schedule can leave between firings.
	MinInterval = 5 * time.Minute
	// MinDelay is the soonest a one-shot can be set for. A chain of these is a loop.
	MinDelay = time.Minute
	// MaxPerProject is how many schedules a project can have that aren't finished.
	MaxPerProject = 20
	// MaxPromptBytes bounds a prompt, which has to fit in a message with room to spare.
	MaxPromptBytes = 16 << 10

	// DefaultFiringTokens and DefaultTotalTokens are what a schedule may spend unless
	// it says otherwise, as loop.Spend counts it.
	DefaultFiringTokens = 1_000_000
	DefaultTotalTokens  = 10_000_000

	// Short is how far off a one-shot can be for a session to set it on its own, while
	// a person is there.
	Short = time.Hour

	// MaxFailures is how many firings can fail in a row before a schedule pauses.
	MaxFailures = 3

	// maxJitter is how far a recurring firing can be spread.
	maxJitter = 10 * time.Second
	// lateAfter is how far past its time a firing counts as late. It is more than a
	// firing's jitter and the daemon's look at the clock add up to.
	lateAfter = 90 * time.Second
)

// A schedule's states. A schedule that is active and that this daemon has no approval
// for is shown as Held, which is never stored: it is what a restart does, and so
// there is no moment after one when a schedule could look approved.
const (
	Active  = "active"
	Paused  = "paused"
	Expired = "expired"
	Done    = "done" // a one-shot that has run
	Held    = "held"
)

// What to do about a time that went by with the machine asleep or the daemon gone.
const (
	MissedRun  = "run" // run once, late
	MissedSkip = "skip"
)

// Who can write a prompt.
const (
	AuthorPerson = "person"
	AuthorAgent  = "agent"
)

// Spec is what someone asks for. Exactly one of At, In and Cron is set.
type Spec struct {
	Prompt   string `json:"prompt"`
	At       string `json:"at,omitempty"`   // an RFC 3339 time
	In       string `json:"in,omitempty"`   // a Go duration from now
	Cron     string `json:"cron,omitempty"` // five fields
	TimeZone string `json:"timeZone,omitempty"`
	OnMissed string `json:"onMissed,omitempty"`
	// ExpiresIn is how long a recurring schedule lasts, as a Go duration.
	ExpiresIn          string `json:"expiresIn,omitempty"`
	MaxTokensPerFiring int64  `json:"maxTokensPerFiring,omitempty"`
	MaxTokensTotal     int64  `json:"maxTokensTotal,omitempty"`
}

// Allowance is what a schedule may spend. The daemon reads these in one place, with
// every other limit on what sessions spend.
type Allowance struct {
	FiringTokens int64 `json:"firingTokens"`
	TotalTokens  int64 `json:"totalTokens"`
}

// Spending is what a schedule's firings have cost.
type Spending struct {
	Tokens    int64   `json:"tokens,omitempty"`
	Dollars   float64 `json:"dollars,omitempty"`
	Unpriced  int     `json:"unpriced,omitempty"`
	Uncounted int     `json:"uncounted,omitempty"`
}

// Author is who wrote a prompt, by the daemon's word.
type Author struct {
	Kind string `json:"kind"` // AuthorPerson or AuthorAgent
	// Client is the person's client, and Session the session that proposed it.
	Client  string          `json:"client,omitempty"`
	Session event.SessionID `json:"session,omitempty"`
	// Tainted says the session held outside content when it wrote this, which goes
	// wherever the prompt goes.
	Tainted bool `json:"tainted,omitempty"`
}

// Firing is one in progress. It is saved before anything happens, so that whatever a
// crash leaves can be told from what it interrupted.
type Firing struct {
	SlotMs  int64           `json:"slotMs"`
	Session event.SessionID `json:"session"`
	// Before is what the session's tree had spent, which what it spends is counted from.
	Before Spending `json:"before"`
}

// Schedule is one schedule, as the daemon keeps it.
type Schedule struct {
	ID        string          `json:"id"`
	ProjectID event.ProjectID `json:"projectId"`
	// SessionID is the session it fires into, or with NewSession the session whose
	// folders and model each new one starts with. Empty means the project's.
	SessionID  event.SessionID `json:"sessionId,omitempty"`
	NewSession bool            `json:"newSession,omitempty"`
	// Request is what made it, which tells a retry from a key used for something else.
	Request string `json:"request,omitempty"`

	Prompt     string `json:"prompt"`
	Cron       string `json:"cron,omitempty"`
	TimeZone   string `json:"timeZone,omitempty"`
	OnMissed   string `json:"onMissed"`
	Author     Author `json:"author"`
	ApprovedBy string `json:"approvedBy,omitempty"` // empty only for a short one-shot with a person there

	CreatedAtMs int64     `json:"createdAtMs"`
	ExpiresAtMs int64     `json:"expiresAtMs,omitempty"` // a one-shot has none
	Limits      Allowance `json:"limits"`

	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"` // why it isn't running
	NextAtMs  int64    `json:"nextAtMs,omitempty"`
	LastAtMs  int64    `json:"lastAtMs,omitempty"`
	Failures  int      `json:"failures,omitempty"`
	LastError string   `json:"lastError,omitempty"`
	Spent     Spending `json:"spent"`
	Firing    *Firing  `json:"firing,omitempty"`
	// Retries counts firings taken back before they went in, so that the same time can
	// go again under a new ID.
	Retries   int   `json:"retries,omitempty"`
	FinalAtMs int64 `json:"finalAtMs,omitempty"` // when it stopped for good
}

// Location is the zone a schedule's cron goes by. Empty is the machine's.
func Location(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	if strings.EqualFold(name, "Local") {
		return nil, errors.New(`time zone "Local" isn't a place: leave it out for this machine's, or name one such as Europe/London`)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("no time zone %q: name one such as Europe/London", name)
	}
	return loc, nil
}

// Plan checks a Spec and fills in what it left out. It is the one place a schedule's
// shape is decided, whoever is asking.
func Plan(spec Spec, now time.Time) (Schedule, error) {
	out := Schedule{Prompt: spec.Prompt, Cron: spec.Cron, TimeZone: spec.TimeZone, OnMissed: spec.OnMissed, State: Active, CreatedAtMs: now.UnixMilli()}
	if strings.TrimSpace(spec.Prompt) == "" {
		return out, errors.New("a schedule needs a prompt")
	}
	if len(spec.Prompt) > MaxPromptBytes {
		return out, fmt.Errorf("the prompt is %d bytes, over the limit of %d: point to a file instead", len(spec.Prompt), MaxPromptBytes)
	}
	forms := 0
	for _, form := range []string{spec.At, spec.In, spec.Cron} {
		if form != "" {
			forms++
		}
	}
	if forms != 1 {
		return out, errors.New("a schedule needs exactly one of at, in and cron")
	}
	switch spec.OnMissed {
	case "":
		out.OnMissed = MissedRun
	case MissedRun, MissedSkip:
	default:
		return out, fmt.Errorf("onMissed %q isn't one of run and skip", spec.OnMissed)
	}
	out.Limits = Allowance{FiringTokens: spec.MaxTokensPerFiring, TotalTokens: spec.MaxTokensTotal}
	if out.Limits.FiringTokens == 0 {
		out.Limits.FiringTokens = DefaultFiringTokens
	}
	if out.Limits.TotalTokens == 0 {
		out.Limits.TotalTokens = DefaultTotalTokens
	}
	if out.Limits.FiringTokens < 0 || out.Limits.TotalTokens < 0 {
		return out, errors.New("a schedule's spending limits can't be negative")
	}
	if spec.Cron == "" {
		return oneShot(out, spec, now)
	}
	return recurring(out, spec, now)
}

func oneShot(out Schedule, spec Spec, now time.Time) (Schedule, error) {
	if spec.TimeZone != "" {
		return out, errors.New("a time zone only goes with cron: at carries its own offset")
	}
	if spec.ExpiresIn != "" {
		return out, errors.New("a one-shot doesn't expire: expiresIn only goes with cron")
	}
	at := now
	if spec.In != "" {
		in, err := time.ParseDuration(spec.In)
		if err != nil {
			return out, fmt.Errorf("in %q isn't a duration such as 10m or 2h", spec.In)
		}
		at = now.Add(in)
	} else {
		var err error
		if at, err = time.Parse(time.RFC3339, spec.At); err != nil {
			return out, fmt.Errorf("at %q isn't an RFC 3339 time such as 2026-11-03T15:00:00Z", spec.At)
		}
	}
	if at.Before(now.Add(MinDelay)) {
		return out, fmt.Errorf("that is under %s from now: a one-shot has to be at least that far off", MinDelay)
	}
	out.NextAtMs = at.UnixMilli()
	return out, nil
}

func recurring(out Schedule, spec Spec, now time.Time) (Schedule, error) {
	c, err := ParseCron(spec.Cron)
	if err != nil {
		return out, err
	}
	if gap := c.Gap(); gap < MinInterval {
		return out, fmt.Errorf("cron %q runs every %s: a schedule can run every %s at most", spec.Cron, gap, MinInterval)
	}
	loc, err := Location(spec.TimeZone)
	if err != nil {
		return out, err
	}
	expiry := DefaultExpiry
	if spec.ExpiresIn != "" {
		if expiry, err = time.ParseDuration(spec.ExpiresIn); err != nil {
			return out, fmt.Errorf("expiresIn %q isn't a duration such as 72h", spec.ExpiresIn)
		}
	}
	if expiry <= 0 || expiry > MaxExpiry {
		return out, fmt.Errorf("expiresIn %q isn't over nothing and up to %s", spec.ExpiresIn, MaxExpiry)
	}
	next := c.Next(now, loc)
	if next.IsZero() {
		return out, fmt.Errorf("cron %q never comes round", spec.Cron)
	}
	out.NextAtMs, out.ExpiresAtMs = next.UnixMilli(), now.Add(expiry).UnixMilli()
	return out, nil
}

// Recurring reports whether a schedule goes on after a firing.
func (s Schedule) Recurring() bool { return s.Cron != "" }

// After is the first time it runs past a moment, zero if it doesn't. A cron that was
// good when it was saved and isn't now counts as not running again.
func (s Schedule) After(at time.Time) time.Time {
	if !s.Recurring() {
		return time.Time{}
	}
	c, err := ParseCron(s.Cron)
	if err != nil {
		return time.Time{}
	}
	loc, err := Location(s.TimeZone)
	if err != nil {
		return time.Time{}
	}
	return c.Next(at, loc)
}

// Jitter is how far a firing of a recurring schedule is spread, so that a fleet of
// schedules for the same minute doesn't reach a provider at once. It comes from the
// schedule and the time, so a retry of a firing lands on the same moment.
func Jitter(id string, slot time.Time) time.Duration {
	sum := sha256.Sum256([]byte(id + "\x00" + strconv.FormatInt(slot.UnixMilli(), 10)))
	return time.Duration(binary.BigEndian.Uint64(sum[:8]) % uint64(maxJitter))
}

// Due is the moment a schedule should fire for, if it should fire now, and whether that
// is late. However many times have gone by, it is the latest of them and only that:
// a schedule that missed five runs once.
func (s Schedule) Due(now time.Time) (slot time.Time, late, due bool) {
	if s.NextAtMs == 0 {
		return time.Time{}, false, false
	}
	slot = time.UnixMilli(s.NextAtMs)
	if s.Recurring() {
		for next := s.After(slot); !next.IsZero() && !next.After(now); next = s.After(slot) {
			slot = next
		}
		if now.Before(slot.Add(Jitter(s.ID, slot))) {
			return time.Time{}, false, false
		}
	} else if now.Before(slot) {
		return time.Time{}, false, false
	}
	return slot, now.Sub(slot) > lateAfter, true
}

// WaitUntil is the next moment Due could say yes, which is zero if it never will.
func (s Schedule) WaitUntil() time.Time {
	if s.NextAtMs == 0 {
		return time.Time{}
	}
	slot := time.UnixMilli(s.NextAtMs)
	if s.Recurring() {
		return slot.Add(Jitter(s.ID, slot))
	}
	return slot
}

// When says when a schedule runs and ends, in words for a person.
func (s Schedule) When() string {
	if !s.Recurring() {
		return "once, at " + time.UnixMilli(s.NextAtMs).Format(time.RFC1123)
	}
	zone := s.TimeZone
	if zone == "" {
		zone = "this machine's time"
	}
	return fmt.Sprintf("on cron %q in %s, until %s", s.Cron, zone, time.UnixMilli(s.ExpiresAtMs).Format(time.RFC1123))
}

// Terms is everything a person is agreeing to, other than the prompt. Only omni's own
// words and values it has checked go in here, as a model wrote the rest of the request.
func (s Schedule) Terms() string {
	target := "in this session"
	if s.NewSession {
		target = "each time in a new session with this session's folders and model"
	}
	return fmt.Sprintf("Let this session schedule a prompt it wrote, to run %s, %s. It can spend up to %d tokens a firing and %d in all. "+
		"It only runs while the daemon is running on an awake machine, and a daemon restart holds it until a person resumes it.",
		s.When(), target, s.Limits.FiringTokens, s.Limits.TotalTokens)
}
