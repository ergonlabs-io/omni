package schedule

import (
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"time"
)

// maxCronDays is how far Next looks. The rarest time a calendar has is the 29th of
// February on some weekday, and that comes round within this.
const maxCronDays = 366 * 41

// field is the values one cron field allows, as bits.
type field uint64

func (f field) has(v int) bool { return f&(1<<v) != 0 }

// values is what a field allows, lowest first.
func (f field) values() []int {
	out := make([]int, 0, bits.OnesCount64(uint64(f)))
	for v := range 64 {
		if f.has(v) {
			out = append(out, v)
		}
	}
	return out
}

// Cron is a five-field cron expression. A day of the month and a day of the week,
// when both are set, are either/or, as in every cron.
type Cron struct {
	minute, hour, day, month, weekday field
	anyDay, anyWeekday                bool
}

var monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

var dayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// ParseCron reads an expression: minute, hour, day of month, month, day of week. Each
// is *, a number, a range, a step or a list of those, and months and days can be named.
func ParseCron(expr string) (Cron, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return Cron{}, fmt.Errorf("cron %q has %d fields: it needs five, minute hour day month weekday", expr, len(fields))
	}
	var c Cron
	parts := []struct {
		name     string
		into     *field
		low, top int
		names    []string
		first    int
	}{
		{"minute", &c.minute, 0, 59, nil, 0},
		{"hour", &c.hour, 0, 23, nil, 0},
		{"day", &c.day, 1, 31, nil, 0},
		{"month", &c.month, 1, 12, monthNames, 1},
		{"weekday", &c.weekday, 0, 7, dayNames, 0},
	}
	for i, p := range parts {
		got, err := parseField(fields[i], p.low, p.top, p.names, p.first)
		if err != nil {
			return Cron{}, fmt.Errorf("cron %q: %s: %w", expr, p.name, err)
		}
		*p.into = got
	}
	if c.weekday.has(7) { // both 0 and 7 are Sunday
		c.weekday = c.weekday&^(1<<7) | 1
	}
	c.anyDay, c.anyWeekday = strings.HasPrefix(fields[2], "*"), strings.HasPrefix(fields[4], "*")
	return c, nil
}

func parseField(text string, low, top int, names []string, first int) (field, error) {
	var out field
	for term := range strings.SplitSeq(text, ",") {
		span, step := term, 1
		if s, after, ok := strings.Cut(term, "/"); ok {
			n, err := strconv.Atoi(after)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("%q isn't a step", after)
			}
			span, step = s, n
		}
		from, to := low, top
		if span != "*" {
			a, b, isRange := strings.Cut(span, "-")
			var err error
			if from, err = fieldValue(a, names, first); err != nil {
				return 0, err
			}
			to = from
			if isRange {
				if to, err = fieldValue(b, names, first); err != nil {
					return 0, err
				}
			} else if step > 1 {
				to = top
			}
		}
		if from < low || to > top || from > to {
			return 0, fmt.Errorf("%q isn't between %d and %d", span, low, top)
		}
		for v := from; v <= to; v += step {
			out |= 1 << v
		}
	}
	return out, nil
}

func fieldValue(text string, names []string, first int) (int, error) {
	if i := slices.Index(names, strings.ToLower(text)); i >= 0 {
		return i + first, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("%q isn't a number", text)
	}
	return n, nil
}

// onDay reports whether a date is one the expression runs on.
func (c Cron) onDay(day time.Time) bool {
	if !c.month.has(int(day.Month())) {
		return false
	}
	date, weekday := c.day.has(day.Day()), c.weekday.has(int(day.Weekday()))
	if c.anyDay || c.anyWeekday {
		return date && weekday
	}
	return date || weekday
}

// Next is the first time after a moment, in a zone. A wall-clock time the clocks skip
// that day runs at the first moment after the skip, and one they repeat runs the
// first time round. So a schedule is never lost or doubled by a change of clocks,
// and several times inside the same skip are one. It is the zero time if the
// expression never comes round, as for the 31st of February.
func (c Cron) Next(after time.Time, loc *time.Location) time.Time {
	y, m, d := after.In(loc).Date()
	hours, minutes := c.hour.values(), c.minute.values()
	for i := range maxCronDays {
		// Noon in UTC is only somewhere to do calendar arithmetic.
		day := time.Date(y, m, d+i, 12, 0, 0, 0, time.UTC)
		if !c.onDay(day) {
			continue
		}
		for _, hour := range hours {
			for _, minute := range minutes {
				if at := onClock(day, hour, minute, loc); at.After(after) {
					return at
				}
			}
		}
	}
	return time.Time{}
}

// onClock is the moment a day's clock first shows a time, or goes past it.
func onClock(day time.Time, hour, minute int, loc *time.Location) time.Time {
	y, m, d := day.Date()
	at := time.Date(y, m, d, hour, minute, 0, 0, loc)
	if at.Hour() != hour || at.Minute() != minute {
		// That time doesn't exist. Which side of the skip Date lands on isn't
		// promised, so go from well before it.
		if _, skip := at.Add(-48 * time.Hour).ZoneBounds(); !skip.IsZero() {
			return skip
		}
		return at
	}
	start, _ := at.ZoneBounds()
	if start.IsZero() {
		return at
	}
	_, before := start.Add(-time.Second).Zone()
	_, now := at.Zone()
	// The clocks went back at start, and an earlier moment may have shown this time too.
	if back := time.Duration(before-now) * time.Second; back > 0 {
		if early := at.Add(-back); early.Before(start) {
			return early
		}
	}
	return at
}

// Gap is the shortest time an expression leaves between two runs on one day, or
// across midnight. It goes by the clock, and a run that follows a skip can come sooner.
func (c Cron) Gap() time.Duration {
	var times []int
	for _, h := range c.hour.values() {
		for _, m := range c.minute.values() {
			times = append(times, h*60+m)
		}
	}
	const day = 24 * 60
	shortest := times[0] + day - times[len(times)-1]
	for i := 1; i < len(times); i++ {
		shortest = min(shortest, times[i]-times[i-1])
	}
	return time.Duration(shortest) * time.Minute
}
