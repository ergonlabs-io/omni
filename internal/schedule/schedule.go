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
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
	// MaxCheckBytes bounds a check command, all of which a person has to read.
	MaxCheckBytes = 4 << 10
	// MaxCheckOutput is how much of what a check printed can reach a model.
	MaxCheckOutput = 8 << 10
	// CheckTimeout is how long a check can run. It is well under MinInterval.
	CheckTimeout = 2 * time.Minute

	// DefaultFiringTokens and DefaultTotalTokens are what a schedule may spend unless
	// it says otherwise, as loop.Spend counts it.
	DefaultFiringTokens = 1_000_000
	DefaultTotalTokens  = 10_000_000

	// DefaultTimeLimit is how long a run can take before it is stopped, unless the
	// schedule says otherwise. It is what keeps a question nobody answers from holding a
	// run for good.
	DefaultTimeLimit = time.Hour
	// MinTimeLimit and MaxTimeLimit bound what a schedule can ask for.
	MinTimeLimit = time.Minute
	MaxTimeLimit = 24 * time.Hour
	// MaxRuns is how many runs a schedule remembers.
	MaxRuns = 20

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

// When a check wakes the model. Change and exit compare with the last check, so the
// first one only sets what they compare with. Success and failure look at this one.
const (
	WakeChange  = "change"  // its exit code or its output changed
	WakeExit    = "exit"    // its exit code changed, for output that is never the same twice
	WakeSuccess = "success" // it exited 0
	WakeFailure = "failure" // it exited with anything else
)

// How a run went, or is going.
const (
	RunRunning  = "running"
	RunWaiting  = "needs_input" // a question is waiting for a person
	RunDone     = "done"
	RunFailed   = "failed"
	RunBlocked  = "blocked" // it finished, but a safety check stopped a step
	RunMissed   = "missed"  // it didn't run
	RunTimedOut = "timed_out"
	RunStopped  = "stopped" // a person stopped it
)

// RunStep is one line of what happened in a run, in words for a person.
type RunStep struct {
	AtMs int64  `json:"atMs,omitempty"`
	Text string `json:"text"`
}

// Run is one time a schedule ran, or didn't.
type Run struct {
	ID          string          `json:"id"`
	SlotMs      int64           `json:"slotMs"` // the time it was for
	StartedAtMs int64           `json:"startedAtMs,omitempty"`
	EndedAtMs   int64           `json:"endedAtMs,omitempty"`
	SessionID   event.SessionID `json:"sessionId,omitempty"`
	Status      string          `json:"status"`
	Detail      string          `json:"detail,omitempty"` // why, in words for a person
	// Times is how many times a missed run stands for.
	Times  int       `json:"times,omitempty"`
	LateMs int64     `json:"lateMs,omitempty"`
	Log    []RunStep `json:"log,omitempty"`
	// Answer is the start of the last thing the model said.
	Answer string `json:"answer,omitempty"`
}

// Who can write a prompt.
const (
	AuthorPerson = "person"
	AuthorAgent  = "agent"
)

// Spec is what someone asks for. Exactly one of At, In and Cron is set.
type Spec struct {
	Prompt string `json:"prompt"`
	// Title is a short name for the schedule, as the person would put it ("Monday check
	// of the Desktop mess folder"). It is the model's words, shown quoted, and the
	// schedule is listed by it; without one it is listed by its prompt.
	Title string `json:"title,omitempty"`
	// Check makes this a watch: a command that runs at each time, and the prompt only
	// goes in when Wake says. It needs Cron.
	Check    string `json:"check,omitempty"`
	Wake     string `json:"wake,omitempty"`
	At       string `json:"at,omitempty"`   // an RFC 3339 time
	In       string `json:"in,omitempty"`   // a Go duration from now
	Cron     string `json:"cron,omitempty"` // five fields
	TimeZone string `json:"timeZone,omitempty"`
	OnMissed string `json:"onMissed,omitempty"`
	// ExpiresIn is how long a recurring schedule lasts, as a Go duration.
	ExpiresIn          string `json:"expiresIn,omitempty"`
	MaxTokensPerFiring int64  `json:"maxTokensPerFiring,omitempty"`
	MaxTokensTotal     int64  `json:"maxTokensTotal,omitempty"`
	// TimeLimit is how long one run can take, as a Go duration.
	TimeLimit string `json:"timeLimit,omitempty"`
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

// Author is who wrote a prompt and a check, by the daemon's word.
type Author struct {
	Kind string `json:"kind"` // AuthorPerson or AuthorAgent
	// Client is the person's client, and Session the session that proposed it.
	Client  string          `json:"client,omitempty"`
	Session event.SessionID `json:"session,omitempty"`
	// Tainted says the session held outside content when it wrote this, which goes
	// wherever the prompt goes.
	Tainted bool `json:"tainted,omitempty"`
}

// CheckState is what a check found, as far as the next one needs to know. Output isn't
// kept, only a sum of it as redacted: what a command printed stays out of this file.
type CheckState struct {
	ExitCode  int    `json:"exitCode"`
	OutputSum string `json:"outputSum"`
	AtMs      int64  `json:"atMs"`
}

// Firing is one in progress. It is saved before anything happens, so that whatever a
// crash leaves can be told from what it interrupted.
type Firing struct {
	SlotMs  int64           `json:"slotMs"`
	Session event.SessionID `json:"session"`
	// Before is what the session's tree had spent, which what it spends is counted from.
	Before Spending `json:"before"`
	// Check is what woke it, which becomes LastCheck once the model has it. Until then
	// the change is still to tell, so a firing that never got there wakes it again.
	Check *CheckState `json:"check,omitempty"`
}

// Schedule is one schedule, as the daemon keeps it.
type Schedule struct {
	ID        string          `json:"id"`
	ProjectID event.ProjectID `json:"projectId"`
	// SessionID is the session it fires into, or with NewSession the session whose
	// folders and model each new one starts with. Empty means the project's.
	SessionID  event.SessionID `json:"sessionId,omitempty"`
	NewSession bool            `json:"newSession,omitempty"`
	// Folder is the folder a new session starts in, when a person picked one.
	Folder string `json:"folder,omitempty"`
	// Folders is what it could reach when a person last approved it. It never runs
	// with more.
	Folders []event.Folder `json:"folders,omitempty"`
	// Request is what made it, which tells a retry from a key used for something else.
	Request string `json:"request,omitempty"`

	Prompt string `json:"prompt"`
	// Title is the short name it was given, if any: see Spec.Title.
	Title string `json:"title,omitempty"`
	// Check is the command of a watch, which can't change after it is approved any more
	// than Prompt can, and Wake says what it has to find.
	Check      string `json:"check,omitempty"`
	Wake       string `json:"wake,omitempty"`
	Cron       string `json:"cron,omitempty"`
	TimeZone   string `json:"timeZone,omitempty"`
	OnMissed   string `json:"onMissed"`
	Author     Author `json:"author"`
	ApprovedBy string `json:"approvedBy,omitempty"` // empty only for a short one-shot with a person there

	CreatedAtMs int64     `json:"createdAtMs"`
	ExpiresAtMs int64     `json:"expiresAtMs,omitempty"` // a one-shot has none
	Limits      Allowance `json:"limits"`
	// TimeLimitMs is how long one run can take. Zero is DefaultTimeLimit.
	TimeLimitMs int64 `json:"timeLimitMs,omitempty"`
	// Runs is the latest runs, oldest first. It is replaced, never changed in place.
	Runs []Run `json:"runs,omitempty"`

	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"` // why it isn't running
	NextAtMs  int64    `json:"nextAtMs,omitempty"`
	LastAtMs  int64    `json:"lastAtMs,omitempty"`
	Failures  int      `json:"failures,omitempty"`
	LastError string   `json:"lastError,omitempty"`
	Spent     Spending `json:"spent"`
	Firing    *Firing  `json:"firing,omitempty"`
	// LastCheck is what the last check found that nothing is still to hear of.
	LastCheck *CheckState `json:"lastCheck,omitempty"`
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
	out := Schedule{Prompt: spec.Prompt, Title: spec.Title, Check: spec.Check, Wake: spec.Wake, Cron: spec.Cron, TimeZone: spec.TimeZone, OnMissed: spec.OnMissed, State: Active, CreatedAtMs: now.UnixMilli()}
	if strings.TrimSpace(spec.Prompt) == "" {
		return out, errors.New("a schedule needs a prompt")
	}
	if len(spec.Prompt) > MaxPromptBytes {
		return out, fmt.Errorf("the prompt is %d bytes, over the limit of %d: point to a file instead", len(spec.Prompt), MaxPromptBytes)
	}
	if err := checkTitle(spec.Title); err != nil {
		return out, err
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
	if err := out.planCheck(); err != nil {
		return out, err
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
	if spec.TimeLimit != "" {
		limit, err := time.ParseDuration(spec.TimeLimit)
		if err != nil || limit < MinTimeLimit || limit > MaxTimeLimit {
			return out, fmt.Errorf("timeLimit %q isn't a duration from %s to %s, such as 30m", spec.TimeLimit, MinTimeLimit, MaxTimeLimit)
		}
		out.TimeLimitMs = limit.Milliseconds()
	}
	if spec.Cron == "" {
		return oneShot(out, spec, now)
	}
	return recurring(out, spec, now)
}

// MaxTitleRunes bounds a schedule's title, which is a name read at a glance.
const MaxTitleRunes = 60

// checkTitle refuses a title that isn't a short name on one line: a person reads it in
// a list and in a line of omni's, where a long one or a line break would say more than
// a name does.
func checkTitle(t string) error {
	if t == "" {
		return nil
	}
	if strings.TrimSpace(t) != t || utf8.RuneCountInString(t) > MaxTitleRunes {
		return fmt.Errorf("the title has to be a short name, up to %d characters, with no space at either end", MaxTitleRunes)
	}
	for _, r := range t {
		// Right-to-left letters reorder what is drawn around them.
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || rightToLeft(r) {
			return errors.New("the title has to be a name on one line, with no control or hidden characters")
		}
		// The title is drawn in quotes, as the agent's: one with a quote mark of its
		// own could close them and go on as if in omni's words.
		if strings.ContainsRune(titleQuotes, r) {
			return errors.New("the title can't have quote marks in it")
		}
	}
	return nil
}

// titleQuotes are the quote marks, and the marks that pass for them, a title can't hold.
const titleQuotes = "\"'`“”„‟‘’‚‛«»‹›「」『』〝〞〟＂＇′″‵‶ʹʺʻʼʽˈˊˋˮ˝ꞌ"

// rightToLeft is a letter of a script written right to left (describe's own list).
func rightToLeft(r rune) bool {
	return r >= 0x0590 && r <= 0x08ff || r >= 0xfb1d && r <= 0xfdff || r >= 0xfe70 && r <= 0xfeff ||
		r >= 0x10800 && r <= 0x10fff || r >= 0x1e800 && r <= 0x1efff
}

// planCheck checks a watch's parts, and fills in what it left out.
func (s *Schedule) planCheck() error {
	if s.Check == "" {
		if s.Wake != "" {
			return errors.New("wake only goes with check")
		}
		return nil
	}
	if s.Cron == "" {
		return errors.New("a check runs again and again, so it needs cron")
	}
	if strings.TrimSpace(s.Check) == "" || strings.ContainsRune(s.Check, 0) {
		return errors.New("check isn't a command")
	}
	if len(s.Check) > MaxCheckBytes {
		return fmt.Errorf("the check is %d bytes, over the limit of %d: put it in a script instead", len(s.Check), MaxCheckBytes)
	}
	switch s.Wake {
	case "":
		s.Wake = WakeChange
	case WakeChange, WakeExit, WakeSuccess, WakeFailure:
	default:
		return fmt.Errorf("wake %q isn't one of change, exit, success and failure", s.Wake)
	}
	return nil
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

// Wakes reports whether what a check found is worth a model call.
func (s Schedule) Wakes(found CheckState) bool {
	last := s.LastCheck
	switch s.Wake {
	case WakeSuccess:
		return found.ExitCode == 0
	case WakeFailure:
		return found.ExitCode != 0
	case WakeExit:
		return last != nil && last.ExitCode != found.ExitCode
	}
	return last != nil && (last.ExitCode != found.ExitCode || last.OutputSum != found.OutputSum)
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

// TimeLimit is how long one of its runs can take.
func (s Schedule) TimeLimit() time.Duration {
	if s.TimeLimitMs <= 0 {
		return DefaultTimeLimit
	}
	return time.Duration(s.TimeLimitMs) * time.Millisecond
}

// Overdue reports whether its next time has gone by for long enough that a run now
// would be late.
func (s Schedule) Overdue(now time.Time) bool {
	return s.NextAtMs != 0 && now.Sub(time.UnixMilli(s.NextAtMs)) > lateAfter
}

// Missed is how many of its times came round before slot and didn't run.
func (s Schedule) Missed(slot time.Time) int {
	n := 0
	if !s.Recurring() || s.NextAtMs == 0 {
		return n
	}
	for at := time.UnixMilli(s.NextAtMs); !at.IsZero() && at.Before(slot); at = s.After(at) {
		n++
	}
	return n
}

// WithRun returns its runs with one added, or put in place of the run of the same ID,
// keeping the latest MaxRuns. The schedule's own slice is left as it was.
func (s Schedule) WithRun(run Run) []Run {
	out := slices.Clone(s.Runs)
	if i := slices.IndexFunc(out, func(r Run) bool { return r.ID == run.ID }); i >= 0 {
		out[i] = run
	} else {
		out = append(out, run)
	}
	return out[max(0, len(out)-MaxRuns):]
}

// Run is its run of an ID, if it remembers it.
func (s Schedule) Run(id string) (Run, bool) {
	i := slices.IndexFunc(s.Runs, func(r Run) bool { return r.ID == id })
	if i < 0 {
		return Run{}, false
	}
	return s.Runs[i], true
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
	loc := time.Local
	zone := ""
	if s.TimeZone != "" {
		if l, err := time.LoadLocation(s.TimeZone); err == nil {
			loc, zone = l, " ("+s.TimeZone+" time)"
		}
	}
	if !s.Recurring() {
		return "once, on " + time.UnixMilli(s.NextAtMs).In(loc).Format(dayAndTime) + zone
	}
	until := time.UnixMilli(s.ExpiresAtMs).In(loc).Format(dayOnly)
	if words, ok := cronWords(s.Cron); ok {
		return words + zone + ", until " + until
	}
	// A timetable with no short way to say it is said by when it starts, and the
	// person pointed at the exact timetable, which the request quotes beside the words
	// (above them in omni's dialog, below them in the app).
	return "again and again on the exact timetable quoted with this request, first on " + time.UnixMilli(s.NextAtMs).In(loc).Format(dayAndTime) + zone + ", until " + until
}

// dayAndTime and dayOnly are how a person is told a time and a day.
const (
	dayAndTime = "Monday 2 January at 15:04"
	dayOnly    = "Monday 2 January 2006"
)

// cronWords is a cron expression in words, for the timetables people set most: every
// few minutes, every hour, every day, every weekday, one day a week or a month.
// Anything else is false.
func cronWords(expr string) (string, bool) {
	f := strings.Fields(expr)
	if len(f) != 5 || f[3] != "*" {
		return "", false
	}
	min, hour, dom, dow := f[0], f[1], f[2], f[4]
	if n, ok := strings.CutPrefix(min, "*/"); ok && hour == "*" && dom == "*" && dow == "*" {
		// "*/45" runs at :00 and :45, gaps of 45 and 15 minutes: only a step that
		// divides the hour runs every so many minutes, as the words would say.
		if k, err := strconv.Atoi(n); err == nil && k > 0 && k < 60 && 60%k == 0 && strconv.Itoa(k) == n {
			if k == 1 {
				return "every minute", true
			}
			return fmt.Sprintf("every %d minutes", k), true
		}
		return "", false
	}
	m, err := strconv.Atoi(min)
	if err != nil || m < 0 || m > 59 || strconv.Itoa(m) != min {
		return "", false
	}
	if hour == "*" && dom == "*" && dow == "*" {
		return fmt.Sprintf("every hour, at %d minutes past", m), true
	}
	h, err := strconv.Atoi(hour)
	if err != nil || h < 0 || h > 23 || strconv.Itoa(h) != hour {
		return "", false
	}
	at := fmt.Sprintf("at %d:%02d", h, m)
	days := []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}
	switch {
	case dom == "*" && dow == "*":
		return "every day " + at, true
	case dom == "*" && dow == "1-5":
		return "every weekday " + at, true
	case dom == "*":
		d, err := strconv.Atoi(dow)
		if err != nil || d < 0 || d > 7 || strconv.Itoa(d) != dow {
			return "", false
		}
		return "every " + days[d] + " " + at, true
	case dow == "*":
		d, err := strconv.Atoi(dom)
		if err != nil || d < 1 || d > 31 || strconv.Itoa(d) != dom {
			return "", false
		}
		return fmt.Sprintf("on day %d of each month %s", d, at), true
	}
	return "", false
}

// Terms is everything a person is agreeing to, other than the prompt. Only omni's own
// words and values it has checked go in here, as a model wrote the rest of the request.
func (s Schedule) Terms() string {
	return fmt.Sprintf("Let the agent run a message it wrote %s, %s. %s %s%s",
		s.When(), s.Where(), s.Limit(), s.checkTerms(), s.Awake())
}

// Where is whether each run goes into the session that asked or a new one, in omni's words.
func (s Schedule) Where() string {
	if s.NewSession {
		return "each time in a new session with this session's folders and model"
	}
	return "in this session"
}

// Limit is how long and how much a run can use, in omni's words. The caps are said in
// tokens, as that is what omni counts and stops a run at: what they cost in money depends
// on the model and its price, which omni can't promise.
func (s Schedule) Limit() string {
	return fmt.Sprintf("Each run can go on for up to %s and use up to %s tokens of the AI model, "+
		"and all its runs together up to %s tokens; omni stops a run that reaches either.",
		spell(s.TimeLimit()), count(s.Limits.FiringTokens), count(s.Limits.TotalTokens))
}

// Watch is what a person is agreeing to of the command run first each time, or "" where
// there is none.
func (s Schedule) Watch() string { return strings.TrimSpace(s.checkTerms()) }

// Awake is the condition every schedule runs under.
func (s Schedule) Awake() string {
	return "It only runs while omni is running and your Mac is awake. If omni restarts, it waits until you start it again."
}

// count is a whole number as a person reads it, with commas between thousands. Plan
// refuses a negative limit, so n is never below 0.
func count(n int64) string {
	digits := strconv.FormatInt(n, 10)
	var b strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	return b.String()
}

// spell is a time limit in words: whole hours or whole minutes, else as Go writes it,
// never rounded down to look shorter than it is.
func spell(d time.Duration) string {
	n, unit := int64(d/time.Hour), "hour"
	switch {
	case d%time.Hour == 0:
	case d%time.Minute == 0:
		n, unit = int64(d/time.Minute), "minute"
	default:
		return d.String()
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// checkTerms is what a person is agreeing to of a watch.
func (s Schedule) checkTerms() string {
	if s.Check == "" {
		return ""
	}
	var when string
	switch s.Wake {
	case WakeExit:
		when = "its exit code changes"
	case WakeSuccess:
		when = "it exits 0"
	case WakeFailure:
		when = "it exits with anything but 0"
	default:
		when = "its exit code or output changes"
	}
	return fmt.Sprintf("At each of those times it first runs a command this session wrote, in this session's sandbox with nobody there, and the prompt only runs when %s. ", when)
}
