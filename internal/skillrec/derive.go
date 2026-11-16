package skillrec

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// ---------------------------------------------------------------- templates --

var hexID = regexp.MustCompile(`^[0-9a-fA-F-]{16,}$`)

// idSegment reports whether a path segment is an identifier rather than a name of the
// site's: one with a digit in it and at least three characters, or a long hex or UUID.
func idSegment(seg string) bool {
	if hexID.MatchString(seg) {
		return true
	}
	if len(seg) < 3 {
		return false
	}
	return strings.ContainsFunc(seg, unicode.IsDigit)
}

// varName is a variable's name for an identifier segment, from the segment before it:
// accounts gives account. Anything else is id.
func varName(prev string) string {
	p := strings.ToLower(prev)
	if p == "" || idSegment(p) || !regexp.MustCompile(`^[a-z][a-z_-]{1,30}$`).MatchString(p) {
		return "id"
	}
	p = strings.ReplaceAll(p, "-", "_")
	switch {
	case strings.HasSuffix(p, "ies"):
		return p[:len(p)-3] + "y"
	case strings.HasSuffix(p, "ses"):
		return p[:len(p)-2]
	case strings.HasSuffix(p, "s") && !strings.HasSuffix(p, "ss"):
		return p[:len(p)-1]
	}
	return p
}

// template is a path with each identifier segment replaced by a variable, and the
// identifiers in order. The query never reaches here: the driver sends paths only.
func template(path string) (string, []string, []string) {
	if path == "" {
		return "", nil, nil
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	segs := strings.Split(path, "/")
	var names, ids []string
	for i, seg := range segs {
		// A segment that is personal data or credential-shaped goes the way an
		// identifier does: a variable in the trace, the segment itself a capture.
		plain := seg
		if u, err := url.PathUnescape(seg); err == nil {
			plain = u
		}
		if seg == "" || !(idSegment(seg) || pii(plain) || secretShaped(plain) || piiEmail.MatchString(plain)) {
			continue
		}
		prev := ""
		if i > 0 {
			prev = segs[i-1]
		}
		name := varName(prev)
		for n := 2; slices.Contains(names, name); n++ {
			name = fmt.Sprintf("%s%d", varName(prev), n)
		}
		names = append(names, name)
		ids = append(ids, seg)
		segs[i] = "{" + name + "}"
	}
	return strings.Join(segs, "/"), names, ids
}

// ---------------------------------------------------------------- derivation --

// derive adds what code can tell about a demonstration to its trace: where it
// started, the write steps, a click undone by back and a typed value superseded in
// its field (each a pre-ticked mistake mark for the person to confirm), and the
// identity source. It changes no step.
func derive(t *Trace) {
	t.WriteSteps = nil
	for i := range t.Events {
		e := &t.Events[i]
		e.UndoneBy, e.SupersededBy = 0, 0
		if e.Write {
			t.WriteSteps = append(t.WriteSteps, e.Seq)
		}
	}
	for _, e := range t.Events {
		if e.Kind == KindNavigate {
			t.Start.URL = e.URLAfter
			break
		}
	}
	marks := slices.DeleteFunc(slices.Clone(t.Marks), func(m Mark) bool { return m.By == "code" && !m.Confirmed })
	steps := stepIndexes(t.Events)
	undone(t, steps, &marks)
	superseded(t, steps, &marks)
	t.Marks = marks
	if t.Identity == nil || t.Identity.ConfirmedBy == "" {
		t.Identity = identitySource(t)
	}
}

func stepIndexes(events []Event) []int {
	var out []int
	for i, e := range events {
		switch e.Kind {
		case KindNavigate, KindClick, KindType, KindSelect, KindCheck, KindSubmit:
			out = append(out, i)
		}
	}
	return out
}

func addMark(marks *[]Mark, seq int, reason string) {
	for _, m := range *marks {
		if m.Seq == seq && m.Kind == "mistake" {
			return
		}
	}
	*marks = append(*marks, Mark{Seq: seq, Kind: "mistake", By: "code", Reason: reason})
}

// undone marks a step that went somewhere, and the back that came straight after it
// to where the step started.
func undone(t *Trace, steps []int, marks *[]Mark) {
	for k := 1; k < len(steps); k++ {
		b := &t.Events[steps[k]]
		if b.Kind != KindNavigate || b.How != "back" {
			continue
		}
		a := &t.Events[steps[k-1]]
		if a.Kind == KindNavigate && a.How == "back" {
			continue
		}
		before := ""
		if k >= 2 {
			before = t.Events[steps[k-2]].URLAfter
		}
		if before == "" || a.URLAfter == before || b.URLAfter != before {
			continue
		}
		a.UndoneBy = b.Seq
		addMark(marks, a.Seq, "undone_by_back")
		addMark(marks, b.Seq, "back")
	}
}

func sameTarget(a, b *Target) bool {
	if a == nil || b == nil || a.Role != b.Role || a.Name != b.Name || a.Name == Withheld || len(a.Ancestors) != len(b.Ancestors) {
		return false
	}
	for i := range a.Ancestors {
		if a.Ancestors[i].Role != b.Ancestors[i].Role || a.Ancestors[i].Name != b.Ancestors[i].Name {
			return false
		}
	}
	return true
}

// superseded marks a value typed into a field that was typed into again later on the
// same page, and the click that sent the first one, which the same click after the
// second re-sent.
func superseded(t *Trace, steps []int, marks *[]Mark) {
	for x, i := range steps {
		a := &t.Events[i]
		if a.Kind != KindType || a.Target == nil {
			continue
		}
		page := t.Events[i].URLAfter
		for y := x + 1; y < len(steps); y++ {
			c := &t.Events[steps[y]]
			if c.Kind == KindNavigate && c.How != "reload" {
				break
			}
			if c.Kind != KindType || !sameTarget(a.Target, c.Target) {
				if c.URLAfter != page {
					break
				}
				continue
			}
			a.SupersededBy = c.Seq
			addMark(marks, a.Seq, "superseded")
			// The click between the two that a matching click after the second repeats.
			for z := x + 1; z < y; z++ {
				b := &t.Events[steps[z]]
				if b.Kind != KindClick && b.Kind != KindSubmit {
					continue
				}
				for w := y + 1; w < len(steps); w++ {
					d := &t.Events[steps[w]]
					if (d.Kind == KindClick || d.Kind == KindSubmit) && sameTarget(b.Target, d.Target) {
						b.SupersededBy = d.Seq
						addMark(marks, b.Seq, "superseded")
						break
					}
				}
			}
			break
		}
	}
}

// identitySource is code's proposal for where the account is read: the first step
// whose path template has an identifier, or else a data attribute the page carried, or
// else only the label of the account that was chosen. The person confirms it.
func identitySource(t *Trace) *Identity {
	for i, e := range t.Events {
		names, _ := templateVars(e.URLAfter)
		if len(names) == 0 {
			continue
		}
		return &Identity{Source: Source{Seq: e.Seq, Kind: "path", Template: e.URLAfter, Var: names[0]}, ShownAs: shownAs(t.Events, i), IDRef: e.URLTemplateVars[names[0]]}
	}
	for i, e := range t.Events {
		for _, name := range sortedKeys(e.Attrs) {
			return &Identity{Source: Source{Seq: e.Seq, Kind: "attr", Attr: name}, ShownAs: shownAs(t.Events, i), IDRef: e.Attrs[name]}
		}
	}
	for i, e := range t.Events {
		if e.Kind == KindClick && e.Target != nil && e.Target.Name != "" && e.Target.Name != Withheld && strings.ContainsAny(e.Target.Name, "•*") {
			return &Identity{Source: Source{Seq: e.Seq, Kind: "label"}, ShownAs: shownAs(t.Events, i)}
		}
	}
	return nil
}

// shownAs is the label an account was shown by, for display: the name of the element
// clicked to get there, or the heading after, with its digits shown as {n}.
func shownAs(events []Event, i int) string {
	shown, _ := shownLabel(events, i)
	return shown
}

// shownLabel is shownAs and the capture of the whole label, when it held a number.
func shownLabel(events []Event, i int) (string, string) {
	e := events[i]
	if (e.Kind == KindClick || e.Kind == KindSelect) && e.Target != nil && e.Target.Name != Withheld && e.Target.Name != "" {
		return e.Target.Name, e.Target.NameRef
	}
	return e.HeadingAfter, e.HeadingRef
}

func templateVars(tmpl string) ([]string, error) {
	var names []string
	for _, seg := range strings.Split(tmpl, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			names = append(names, seg[1:len(seg)-1])
		}
	}
	return names, nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// ---------------------------------------------------------------- derivations --

var (
	isoDate = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})$`)
	usDate  = regexp.MustCompile(`^(\d{1,2})/(\d{1,2})/(\d{4})$`)
)

// derivations are the fixed list a typed date is checked against, in the person's
// time zone: proposals, never silent.
func derivations(value string, now time.Time) []string {
	v := strings.TrimSpace(value)
	var d time.Time
	if m := isoDate.FindStringSubmatch(v); m != nil {
		t, err := time.ParseInLocation("2006-01-02", v, now.Location())
		if err != nil {
			return nil
		}
		d = t
	} else if m := usDate.FindStringSubmatch(v); m != nil {
		t, err := time.ParseInLocation("1/2/2006", v, now.Location())
		if err != nil {
			return nil
		}
		d = t
	} else {
		return nil
	}
	day := func(t time.Time) time.Time {
		y, m, dd := t.Date()
		return time.Date(y, m, dd, 0, 0, 0, 0, now.Location())
	}
	today := day(now)
	first := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, now.Location())
	var tags []string
	for _, c := range []struct {
		tag string
		at  time.Time
	}{
		{"today", today},
		{"yesterday", today.AddDate(0, 0, -1)},
		{"start_of_month", first},
		{"end_of_month", first.AddDate(0, 1, -1)},
		{"start_of_last_month", first.AddDate(0, -1, 0)},
		{"end_of_last_month", first.AddDate(0, 0, -1)},
	} {
		if d.Equal(c.at) {
			tags = append(tags, c.tag)
		}
	}
	return tags
}
