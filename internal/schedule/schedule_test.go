package schedule

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func cron(t *testing.T, expr string) Cron {
	t.Helper()
	c, err := ParseCron(expr)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCronFields(t *testing.T) {
	loc := time.UTC
	from := time.Date(2026, 11, 2, 8, 59, 30, 0, loc) // a Monday
	cases := []struct {
		expr string
		want time.Time
	}{
		{"* * * * *", time.Date(2026, 11, 2, 9, 0, 0, 0, loc)},
		{"0 9 * * *", time.Date(2026, 11, 2, 9, 0, 0, 0, loc)},
		{"*/15 * * * *", time.Date(2026, 11, 2, 9, 0, 0, 0, loc)},
		{"30 8 * * *", time.Date(2026, 11, 3, 8, 30, 0, 0, loc)},
		{"0 9 * * sat", time.Date(2026, 11, 7, 9, 0, 0, 0, loc)},
		{"0 9 * * 7", time.Date(2026, 11, 8, 9, 0, 0, 0, loc)},
		{"0 9 1 jan *", time.Date(2027, 1, 1, 9, 0, 0, 0, loc)},
		{"0 9 1-5/2 * *", time.Date(2026, 11, 3, 9, 0, 0, 0, loc)},
		{"0 8,10 * * *", time.Date(2026, 11, 2, 10, 0, 0, 0, loc)},
		// Both days set are either/or.
		{"0 9 15 * tue", time.Date(2026, 11, 3, 9, 0, 0, 0, loc)},
		// A step over * says nothing about the day.
		{"0 9 */2 * tue", time.Date(2026, 11, 3, 9, 0, 0, 0, loc)},
		{"0 9 29 2 *", time.Date(2028, 2, 29, 9, 0, 0, 0, loc)},
	}
	for _, c := range cases {
		if got := cron(t, c.expr).Next(from, loc); !got.Equal(c.want) {
			t.Errorf("%s: next = %s, want %s", c.expr, got, c.want)
		}
	}
}

func TestCronRefusesWhatItCantRead(t *testing.T) {
	for _, expr := range []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "a * * * *", "*/0 * * * *", "5-1 * * * *", "@daily"} {
		if _, err := ParseCron(expr); err == nil {
			t.Errorf("%q was accepted", expr)
		}
	}
}

// New York's clocks went forward at 2am on 8 March 2026, so 02:30 didn't happen.
func TestATimeTheClocksSkipRunsJustAfterTheSkip(t *testing.T) {
	ny := zone(t, "America/New_York")
	c := cron(t, "30 2 * * *")
	first := c.Next(time.Date(2026, 3, 7, 12, 0, 0, 0, ny), ny)
	if want := time.Date(2026, 3, 8, 3, 0, 0, 0, ny); !first.Equal(want) {
		t.Fatalf("next = %s, want %s", first.In(ny), want)
	}
	if want := time.Date(2026, 3, 9, 2, 30, 0, 0, ny); !c.Next(first, ny).Equal(want) {
		t.Fatalf("the day after = %s, want %s", c.Next(first, ny).In(ny), want)
	}
}

func TestSeveralTimesInsideASkipAreOneRun(t *testing.T) {
	ny := zone(t, "America/New_York")
	c := cron(t, "10,20 2 * * *")
	first := c.Next(time.Date(2026, 3, 7, 12, 0, 0, 0, ny), ny)
	second := c.Next(first, ny)
	if want := time.Date(2026, 3, 9, 2, 10, 0, 0, ny); !second.Equal(want) {
		t.Fatalf("after %s came %s, want %s", first.In(ny), second.In(ny), want)
	}
}

// New York's clocks went back at 2am on 1 November 2026, so 01:30 happened twice.
func TestATimeTheClocksRepeatRunsOnce(t *testing.T) {
	ny := zone(t, "America/New_York")
	c := cron(t, "30 1 * * *")
	first := c.Next(time.Date(2026, 10, 31, 12, 0, 0, 0, ny), ny)
	if want := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC); !first.Equal(want) {
		t.Fatalf("next = %s, want the first 01:30, %s", first.UTC(), want)
	}
	second := c.Next(first, ny)
	if want := time.Date(2026, 11, 2, 1, 30, 0, 0, ny); !second.Equal(want) {
		t.Fatalf("after the first 01:30 came %s, want %s", second.In(ny), want)
	}
}

// A half-hour change, for anything that assumed an hour.
func TestAShortSkip(t *testing.T) {
	howe := zone(t, "Australia/Lord_Howe")
	got := cron(t, "15 2 * * *").Next(time.Date(2026, 10, 3, 12, 0, 0, 0, howe), howe)
	if want := time.Date(2026, 10, 4, 2, 30, 0, 0, howe); !got.Equal(want) {
		t.Fatalf("next = %s, want %s", got.In(howe), want)
	}
}

func TestGap(t *testing.T) {
	cases := map[string]time.Duration{
		"* * * * *":       time.Minute,
		"*/5 * * * *":     5 * time.Minute,
		"0 9 * * *":       24 * time.Hour,
		"0,1 9 * * *":     time.Minute,
		"0 0,23 * * *":    time.Hour,
		"59 23 * * *":     24 * time.Hour,
		"0,30 9,10 * * *": 30 * time.Minute,
	}
	for expr, want := range cases {
		if got := cron(t, expr).Gap(); got != want {
			t.Errorf("%s: gap = %s, want %s", expr, got, want)
		}
	}
}

var now = time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

func TestPlanRefuses(t *testing.T) {
	cases := []struct {
		spec Spec
		want string
	}{
		{Spec{In: "10m"}, "needs a prompt"},
		{Spec{Prompt: "p", In: "10m", Check: "true"}, "needs cron"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", Wake: WakeExit}, "only goes with check"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", Check: "  \n"}, "isn't a command"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", Check: "a\x00b"}, "isn't a command"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", Check: strings.Repeat("x", MaxCheckBytes+1)}, "over the limit"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", Check: "true", Wake: "sometimes"}, "isn't one of"},
		{Spec{Prompt: "p"}, "exactly one"},
		{Spec{Prompt: "p", In: "10m", Cron: "0 9 * * *"}, "exactly one"},
		{Spec{Prompt: "p", In: "soon"}, "isn't a duration"},
		{Spec{Prompt: "p", In: "10s"}, "at least"},
		{Spec{Prompt: "p", In: "-1h"}, "at least"},
		{Spec{Prompt: "p", At: "tomorrow"}, "RFC 3339"},
		{Spec{Prompt: "p", At: "2020-01-01T00:00:00Z"}, "at least"},
		{Spec{Prompt: "p", Cron: "* * * * *"}, "at most"},
		{Spec{Prompt: "p", Cron: "0 0 31 2 *"}, "never comes round"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", TimeZone: "Mars/Olympus"}, "no time zone"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", TimeZone: "Local"}, "isn't a place"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", ExpiresIn: "9000h"}, "expiresIn"},
		{Spec{Prompt: "p", Cron: "0 9 * * *", ExpiresIn: "0s"}, "expiresIn"},
		{Spec{Prompt: "p", In: "10m", ExpiresIn: "1h"}, "doesn't expire"},
		{Spec{Prompt: "p", In: "10m", TimeZone: "UTC"}, "only goes with cron"},
		{Spec{Prompt: "p", In: "10m", OnMissed: "maybe"}, "onMissed"},
		{Spec{Prompt: "p", In: "10m", MaxTokensTotal: -1}, "negative"},
		{Spec{Prompt: strings.Repeat("p", MaxPromptBytes+1), In: "10m"}, "over the limit"},
		{Spec{Prompt: "p", In: "10m", Title: strings.Repeat("t", MaxTitleRunes+1)}, "short name"},
		{Spec{Prompt: "p", In: "10m", Title: " padded"}, "short name"},
		{Spec{Prompt: "p", In: "10m", Title: "two\nlines"}, "one line"},
		{Spec{Prompt: "p", In: "10m", Title: "hidden\u202eeman"}, "one line"},
		{Spec{Prompt: "p", In: "10m", Title: "בדיקה"}, "one line"},
		{Spec{Prompt: "p", In: "10m", Title: "𞤀𞤁"}, "one line"},
		{Spec{Prompt: "p", In: "10m", Title: "Tidy” Runs: once, today “ok"}, "quote marks"},
		{Spec{Prompt: "p", In: "10m", Title: "Sam's files"}, "quote marks"},
	}
	for _, c := range cases {
		_, err := Plan(c.spec, now)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.spec, err, c.want)
		}
	}
}

func TestPlanFillsInTheDefaults(t *testing.T) {
	s, err := Plan(Spec{Prompt: "p", Cron: "0 9 * * *", TimeZone: "UTC"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC).UnixMilli(); s.NextAtMs != want {
		t.Errorf("next = %d, want %d", s.NextAtMs, want)
	}
	if want := now.Add(DefaultExpiry).UnixMilli(); s.ExpiresAtMs != want {
		t.Errorf("expires = %d, want %d", s.ExpiresAtMs, want)
	}
	if s.OnMissed != MissedRun || s.Limits != (Allowance{DefaultFiringTokens, DefaultTotalTokens}) {
		t.Errorf("%+v", s)
	}
	one, err := Plan(Spec{Prompt: "p", In: "10m"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if one.ExpiresAtMs != 0 || one.NextAtMs != now.Add(10*time.Minute).UnixMilli() {
		t.Errorf("%+v", one)
	}
}

func TestDueTakesTheLatestTimeAndOnlyThat(t *testing.T) {
	s, err := Plan(Spec{Prompt: "p", Cron: "0 * * * *", TimeZone: "UTC"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, due := s.Due(now); due {
		t.Fatal("due before its time")
	}
	five := now.Add(5*time.Hour + 30*time.Minute)
	slot, late, due := s.Due(five)
	if !due || !late {
		t.Fatalf("due %v, late %v", due, late)
	}
	if want := now.Add(5 * time.Hour); !slot.Equal(want) {
		t.Fatalf("slot = %s, want %s", slot, want)
	}
}

func TestAFiringWaitsForItsJitterAndIsNotLate(t *testing.T) {
	s, err := Plan(Spec{Prompt: "p", Cron: "0 * * * *", TimeZone: "UTC"}, now)
	if err != nil {
		t.Fatal(err)
	}
	s.ID = "sch_a"
	slot := time.UnixMilli(s.NextAtMs)
	spread := Jitter(s.ID, slot)
	if spread <= 0 || spread >= maxJitter {
		t.Fatalf("jitter = %s", spread)
	}
	if spread != Jitter(s.ID, slot) {
		t.Fatal("jitter isn't the same for the same firing")
	}
	if _, _, due := s.Due(slot.Add(spread - time.Millisecond)); due {
		t.Fatal("due inside its jitter")
	}
	if _, late, due := s.Due(slot.Add(spread)); !due || late {
		t.Fatalf("due %v, late %v", due, late)
	}
	if !s.WaitUntil().Equal(slot.Add(spread)) {
		t.Fatalf("waits until %s", s.WaitUntil())
	}
}

func TestJitterIsSpread(t *testing.T) {
	seen := map[time.Duration]bool{}
	for _, id := range []string{"sch_a", "sch_b", "sch_c", "sch_d", "sch_e"} {
		seen[Jitter(id, now)] = true
	}
	if len(seen) < 5 {
		t.Fatalf("five schedules got %d times", len(seen))
	}
}

func TestStoreKeepsSchedules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "omni", "schedules.json")
	store := NewStore(path)
	got, err := store.Load()
	if err != nil || got != nil {
		t.Fatalf("a store with no file: %v, %v", got, err)
	}
	want := []Schedule{{ID: "sch_a", Prompt: "p", State: Active, Firing: &Firing{SlotMs: 5, Session: "ses_a"}}}
	if err := store.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err = store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "sch_a" || got[0].Firing == nil || got[0].Firing.Session != "ses_a" {
		t.Fatalf("%+v", got)
	}
}

func TestAStoreThatCantBeReadIsNotEmpty(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"bad.json": "{", "later.json": `{"version":99}`} {
		path := filepath.Join(dir, name)
		if err := writeFile(path, data); err != nil {
			t.Fatal(err)
		}
		if _, err := NewStore(path).Load(); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}

func writeFile(path, data string) error { return os.WriteFile(path, []byte(data), 0o600) }

func TestAWatchFillsInWhatItWakesOn(t *testing.T) {
	s, err := Plan(Spec{Prompt: "p", Cron: "0 9 * * *", Check: "make test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if s.Wake != WakeChange || s.Check != "make test" {
		t.Fatalf("%+v", s)
	}
	if plain, _ := Plan(Spec{Prompt: "p", Cron: "0 9 * * *"}, now); plain.Wake != "" {
		t.Fatalf("%+v", plain)
	}
}

func TestWakes(t *testing.T) {
	was := func(code int, sum string) *CheckState { return &CheckState{ExitCode: code, OutputSum: sum} }
	cases := []struct {
		wake string
		last *CheckState
		code int
		sum  string
		want bool
	}{
		{WakeChange, nil, 1, "a", false},
		{WakeChange, was(0, "a"), 0, "a", false},
		{WakeChange, was(0, "a"), 0, "b", true},
		{WakeChange, was(0, "a"), 1, "a", true},
		{WakeExit, nil, 1, "a", false},
		{WakeExit, was(0, "a"), 0, "b", false},
		{WakeExit, was(0, "a"), 1, "a", true},
		{WakeSuccess, nil, 0, "a", true},
		{WakeSuccess, was(0, "a"), 0, "a", true},
		{WakeSuccess, was(0, "a"), 1, "b", false},
		{WakeFailure, nil, 1, "a", true},
		{WakeFailure, was(1, "a"), 1, "a", true},
		{WakeFailure, was(1, "a"), 0, "b", false},
	}
	for _, c := range cases {
		s := Schedule{Wake: c.wake, LastCheck: c.last}
		if got := s.Wakes(CheckState{ExitCode: c.code, OutputSum: c.sum}); got != c.want {
			t.Errorf("%s after %+v, found %d %s: %v", c.wake, c.last, c.code, c.sum, got)
		}
	}
}

// A person is told what a watch does, and a schedule with no check says nothing of one.
func TestTermsSayWhatAWatchDoes(t *testing.T) {
	plan := func(wake, want string) {
		t.Helper()
		s, err := Plan(Spec{Prompt: "p", Cron: "0 9 * * *", Check: "secret-words", Wake: wake}, now)
		if err != nil {
			t.Fatal(err)
		}
		terms := s.Terms()
		if !strings.Contains(terms, "runs a command this session wrote") || !strings.Contains(terms, "sandbox") || !strings.Contains(terms, want) {
			t.Errorf("%q isn't in %s", want, terms)
		}
		if strings.Contains(terms, "secret-words") {
			t.Errorf("a model's words are in the terms: %s", terms)
		}
	}
	plan("", "exit code or output changes")
	plan(WakeExit, "its exit code changes")
	plan(WakeSuccess, "it exits 0")
	plan(WakeFailure, "anything but 0")
	if s, _ := Plan(Spec{Prompt: "p", Cron: "0 9 * * *"}, now); strings.Contains(s.Terms(), "command") {
		t.Error(s.Terms())
	}
}

// A person agreeing to a session's schedule is told how long each run can go on, in
// words, and never as less than it is.
func TestTheTermsSayTheTimeLimit(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	for limit, want := range map[string]string{
		"":      "up to 1 hour and",
		"24h":   "up to 24 hours and",
		"90m":   "up to 90 minutes and",
		"1m":    "up to 1 minute and",
		"1m30s": "up to 1m30s and",
	} {
		s, err := Plan(Spec{Prompt: "p", Cron: "0 9 * * *", TimeLimit: limit}, now)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s.Terms(), "Each run can go on for "+want) {
			t.Errorf("%q: %s", limit, s.Terms())
		}
	}
}

// A person is told when a schedule runs in words, never as a cron expression, and
// what holds it back without omni's inner names. The spend caps are said, as numbers a
// person reads: they are limits the person agrees to.
func TestTermsAreInPlainWords(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	for cron, want := range map[string]string{
		"0 9 * * *":    "every day at 9:00",
		"30 8 * * 1":   "every Monday at 8:30",
		"0 17 * * 1-5": "every weekday at 17:00",
		"0 9 1 * *":    "on day 1 of each month at 9:00",
		"*/15 * * * *": "every 15 minutes",
		"*/45 * * * *": "again and again on the exact timetable quoted with this request, first on",
		"5 * * * *":    "every hour, at 5 minutes past",
		"0 9 1-7 * 1":  "again and again on the exact timetable quoted with this request, first on",
	} {
		s, err := Plan(Spec{Prompt: "p", Cron: cron}, now)
		if err != nil {
			t.Fatal(err)
		}
		terms := s.Terms()
		if !strings.Contains(terms, want) {
			t.Errorf("%q: %q isn't in %s", cron, want, terms)
		}
		for _, cap := range []string{"use up to 1,000,000 tokens", "all its runs together up to 10,000,000 tokens"} {
			if !strings.Contains(terms, cap) {
				t.Errorf("%q: the terms don't say %q: %s", cron, cap, terms)
			}
		}
		for _, not := range []string{cron, "cron", "daemon", "UTC"} {
			if strings.Contains(terms, not) {
				t.Errorf("%q: the terms say %q: %s", cron, not, terms)
			}
		}
	}
}

// A cap the agent set is the cap the person is told, in their words for a number.
func TestTheTermsSayTheSpendCaps(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	s, err := Plan(Spec{Prompt: "p", Cron: "0 9 * * *", MaxTokensPerFiring: 200_000, MaxTokensTotal: 1_234_567}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"use up to 200,000 tokens", "up to 1,234,567 tokens"} {
		if !strings.Contains(s.Terms(), want) {
			t.Errorf("%q isn't in %s", want, s.Terms())
		}
	}
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 200_000: "200,000", 10_000_000: "10,000,000"} {
		if got := count(n); got != want {
			t.Errorf("count(%d) = %q, want %q", n, got, want)
		}
	}
}

// A schedule keeps the short name it was given, which the person's list shows.
func TestAScheduleKeepsItsTitle(t *testing.T) {
	sch, err := Plan(Spec{Prompt: "p", Cron: "0 9 * * 1", Title: "Monday check of Desktop mess"}, now)
	if err != nil || sch.Title != "Monday check of Desktop mess" {
		t.Fatalf("%q, %v", sch.Title, err)
	}
}
