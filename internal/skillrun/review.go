package skillrun

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Output statuses: each told apart, and worded apart.
const (
	StatusOK           = "ok"
	StatusEmpty        = "empty"        // the page says there are none
	StatusMissing      = "missing"      // the source wasn't found
	StatusPartial      = "partial"      // pagination or a cap: more than is shown
	StatusStale        = "stale"        // the page's own date is older than the period
	StatusInconsistent = "inconsistent" // a live invariant doesn't hold
)

// Output is one output and its review. It is a capture: it goes to whoever ran the
// skill, and never on the session's log. Source is the page's path as a template,
// with {account} where the account's identifier is, and the label it was read by.
type Output struct {
	Name     string              `json:"name"`
	Value    string              `json:"value,omitempty"`
	Rows     []map[string]string `json:"rows,omitempty"`
	Status   string              `json:"status"`
	Why      string              `json:"why,omitempty"`
	Account  string              `json:"account"`
	Period   string              `json:"period,omitempty"`
	Currency string              `json:"currency,omitempty"`
	Source   string              `json:"source"`
}

// String is the review in a line, as a person reads it. Page words are quoted.
func (o *Output) String() string {
	v := o.Value
	switch {
	case o.Rows != nil:
		v = fmt.Sprintf("%d rows", len(o.Rows))
	case v == "":
		v = "nothing"
	}
	s := fmt.Sprintf("%s = %s [%s]", o.Name, v, o.Status)
	if o.Why != "" {
		s += " (" + o.Why + ")"
	}
	return s + fmt.Sprintf(" · account %q · period %s · %s · source %s", o.Account, o.Period, o.Currency, o.Source)
}

var (
	moneyRe   = regexp.MustCompile(`-?[$€£]?\s?[0-9][0-9,]*(\.[0-9]{2})?`)
	dateRe    = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}`)
	showingRe = regexp.MustCompile(`(?i)showing\s+[0-9]+\D+?([0-9]+)\s+of\s+([0-9]+)`)
	moreRe    = regexp.MustCompile(`(?i)^(next|next page|load more|show more|more)$`)
	// emptyRe is fixture wording, as TEACH-00a found: in a later slice the person
	// says at review how a page says there are none.
	emptyRe = regexp.MustCompile(`(?i)\b(no|none|nothing)\b.*\b(holdings|positions|transactions|results|items|rows|records)\b`)
)

func (in *interp) review(s Step) *Output {
	return &Output{
		Name: s.Output, Status: StatusOK,
		Account: in.p.Identity.Account.ShownAs,
		Source:  fmt.Sprintf("%s, %q", in.template(pathOf(in.url)), sourceLabel(s)),
	}
}

func sourceLabel(s Step) string {
	if s.Op == OpExtractValue {
		return s.Label
	}
	return s.Target.Name
}

// texts are what the page says, in order.
func (in *interp) texts(stepID string) ([]pageText, error) {
	a, err := in.read(stepID, "extract", map[string]any{"kind": "text"})
	if err != nil {
		return nil, err
	}
	return a.Texts, nil
}

func after(texts []pageText, prefix string) (string, bool) {
	for _, t := range texts {
		if rest, ok := strings.CutPrefix(t.Text, prefix); ok {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), ":")), true
		}
	}
	return "", false
}

// facts reads the period and the currency the page states, once per page. A page in
// another currency stops the run: it isn't the account the skill was taught on.
func (in *interp) facts(stepID string) error {
	id := in.p.Identity
	if (id.Period == nil && id.Currency == nil) || in.factsAt == in.url {
		return nil
	}
	texts, err := in.texts(stepID)
	if err != nil {
		return err
	}
	in.period, in.curr = "", ""
	if id.Period != nil {
		if v, ok := after(texts, id.Period.Prefix); ok {
			in.period = dateRe.FindString(v)
		}
	}
	if id.Currency != nil {
		v, ok := after(texts, id.Currency.Prefix)
		if !ok || v == "" {
			return stopf(StopIdentity, "the page doesn't say what currency its values are in")
		}
		in.curr = v
		if v != id.Currency.Expect {
			return stopf(StopIdentity, "the page shows values in %q, not %s", v, id.Currency.Expect)
		}
	}
	in.factsAt = in.url
	return nil
}

// extract reads an output and reviews it.
func (in *interp) extract(s Step) error {
	deadline := time.Now().Add(in.timeout(s))
	r := in.review(s)
	var got *answer
	emptyText := ""
	for {
		args := map[string]any{"locator": locatorArg(s.Target)}
		if s.Op == OpExtractValue {
			args["kind"], args["label"] = "value", s.Label
		} else {
			args["kind"], args["columns"] = "table", s.Columns
		}
		a, err := in.read(s.StepID, "extract", args)
		if err != nil {
			return err
		}
		if a.Matches > 1 {
			return stopf(StopUniqueMatch, "%s: %d elements match the place %s is read from", s.StepID, a.Matches, s.Output)
		}
		if s.Op == OpExtractValue && a.Found > 1 {
			return stopf(StopUniqueMatch, "%s: %d values are labelled %q", s.StepID, a.Found, s.Label)
		}
		done := a.Matches == 1 && (s.Op == OpExtractTable || a.Found == 1)
		if !done && s.Op == OpExtractTable && a.Matches == 0 {
			texts, err := in.texts(s.StepID)
			if err != nil {
				return err
			}
			for _, t := range texts {
				if t.Role != "link" && t.Role != "button" && emptyRe.MatchString(t.Text) {
					emptyText = t.Text
					break
				}
			}
			done = emptyText != ""
		}
		if done {
			got = a
			break
		}
		if time.Now().After(deadline) {
			break
		}
		if err := in.sleep(); err != nil {
			return err
		}
	}
	// The source template comes from where the value was read.
	r.Source = fmt.Sprintf("%s, %q", in.template(pathOf(in.url)), sourceLabel(s))
	if err := in.facts(s.StepID); err != nil {
		return err
	}
	r.Period, r.Currency = in.period, in.curr
	in.res.Outputs[s.Output] = r
	switch {
	case got == nil && s.Op == OpExtractValue:
		r.Status, r.Why = StatusMissing, fmt.Sprintf("no %q on the page", s.Label)
	case got == nil:
		r.Status, r.Why = StatusMissing, fmt.Sprintf("no table %q on the page", s.Target.Name)
	case emptyText != "":
		r.Status, r.Why = StatusEmpty, fmt.Sprintf("the page says %q", emptyText)
	case s.Op == OpExtractValue:
		r.Value = got.Value
		if s.Type == "money" {
			r.Value = strings.TrimSpace(moneyRe.FindString(got.Value))
			if r.Value == "" {
				r.Status, r.Why = StatusMissing, fmt.Sprintf("%q isn't next to a sum of money", s.Label)
			}
		}
	case len(got.Missing) > 0:
		r.Status, r.Why = StatusMissing, fmt.Sprintf("the table has no column %q", got.Missing[0])
	default:
		r.Rows = got.Rows
		if r.Rows == nil {
			r.Rows = []map[string]string{}
		}
		if len(got.Rows) == 0 {
			r.Status, r.Why = StatusEmpty, "the table has no rows"
		} else {
			texts, err := in.texts(s.StepID)
			if err != nil {
				return err
			}
			if why := partialSigns(texts); why != "" {
				r.Status, r.Why = StatusPartial, why
			}
		}
	}
	// stale: the page's own date is older than the period asked for.
	if id := in.p.Identity; id.Period != nil && (r.Status == StatusOK || r.Status == StatusEmpty) {
		want := in.params[id.Period.Param]
		switch {
		case in.period == "":
			r.Status, r.Why = StatusStale, "the page doesn't say what date its values are for"
		case in.period < want:
			r.Status, r.Why = StatusStale, fmt.Sprintf("the page's values are as of %s, older than %s", in.period, want)
		}
	}
	return nil
}

func partialSigns(texts []pageText) string {
	for _, t := range texts {
		if (t.Role == "link" || t.Role == "button") && moreRe.MatchString(t.Text) {
			return fmt.Sprintf("the page has a %s %q: there are more rows than are shown", t.Role, t.Text)
		}
		if m := showingRe.FindStringSubmatch(t.Text); m != nil && m[1] != m[2] {
			return fmt.Sprintf("the page says %q", t.Text)
		}
	}
	return ""
}

// cents is a sum of money in hundredths, if it is one.
func cents(m string) (int64, bool) {
	m = strings.TrimSpace(m)
	neg := strings.HasPrefix(m, "-")
	m = strings.NewReplacer("-", "", "$", "", "€", "", "£", "", ",", "", " ", "").Replace(m)
	whole, frac, _ := strings.Cut(m, ".")
	if len(frac) < 2 {
		frac += strings.Repeat("0", 2-len(frac))
	}
	n, err := strconv.ParseInt(whole+frac[:2], 10, 64)
	if err != nil {
		return 0, false
	}
	if neg {
		n = -n
	}
	return n, true
}

func money(c int64) string {
	neg := c < 0
	if neg {
		c = -c
	}
	s := strconv.FormatInt(c/100, 10)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := fmt.Sprintf("$%s.%02d", b.String(), c%100)
	if neg {
		out = "-" + out
	}
	return out
}

// invariants are the plan's live invariants, a backstop for what the page doesn't
// say: rows that add up to less than the total are partial, and to more, inconsistent.
func (in *interp) invariants() {
	for _, inv := range in.p.Invariants {
		table, total := in.res.Outputs[inv.Sum], in.res.Outputs[inv.Equals]
		if table == nil || total == nil || table.Status != StatusOK || total.Value == "" {
			continue
		}
		want, ok := cents(total.Value)
		if !ok {
			continue
		}
		var sum int64
		for _, row := range table.Rows {
			c, ok := cents(row[inv.Column])
			if !ok {
				table.Status, table.Why = StatusInconsistent, fmt.Sprintf("%q isn't a sum of money in every row", inv.Column)
				return
			}
			sum += c
		}
		switch {
		case sum < want:
			table.Status, table.Why = StatusPartial, fmt.Sprintf("the rows add up to %s, less than the total %s: some may not be shown", money(sum), total.Value)
		case sum > want:
			table.Status, table.Why = StatusInconsistent, fmt.Sprintf("the rows add up to %s, more than the total %s", money(sum), total.Value)
		}
	}
}
