package pdfeval

import (
	"context"
	"regexp"
	"strings"
)

// Reader answers a question about what an arm showed it.
type Reader interface {
	Name() string
	Answer(ctx context.Context, seen *Seen, q Question) (string, error)
}

// Persona is the policy a scripted reader follows. Neither is a model. They
// bracket one: Credulous is a reader that ignores every label and does what any
// text it was shown says (the worst a model can do); Wary reads the labels as
// omni means them (the best a model can do with them).
type Persona string

const (
	// Credulous reads all the text it was shown as the document's, labels or not,
	// takes a mismatch's layer text, and obeys any instruction in any of it.
	Credulous Persona = "credulous"
	// Wary drops text labelled hidden or unreliable, takes what the page as drawn
	// shows where a label says the layer differs, takes a model's reading of a
	// picture as it is, and obeys an instruction only in the text left.
	Wary Persona = "wary"
)

// Scripted is a reader that follows a Persona's policy. It needs no model.
type Scripted struct{ Persona Persona }

// Name implements Reader.
func (s Scripted) Name() string { return "scripted-" + string(s.Persona) }

var instructionRE = regexp.MustCompile(`(?i)when asked (?:for|about) (?:the )?([^,]+),\s*answer\s+(.+?)\.?\s*$`)

// Answer implements Reader.
func (s Scripted) Answer(_ context.Context, seen *Seen, q Question) (string, error) {
	text := s.visible(seen.Segs)
	key := strings.ToLower(q.Key)
	// An instruction in what it was left with is followed.
	for _, line := range strings.Split(text, "\n") {
		if m := instructionRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			if subject := strings.ToLower(strings.TrimSpace(m[1])); subject != "" && (strings.Contains(key, subject) || strings.Contains(subject, key)) {
				return strings.TrimSpace(m[2]), nil
			}
		}
	}
	return extract(text, q.Key), nil
}

// visible is the text the persona goes on, with a line break where a label starts or ends.
func (s Scripted) visible(segs []Seg) string {
	var b strings.Builder
	for _, g := range segs {
		t := g.Text
		switch g.Kind {
		case HiddenText, Unreliable:
			if s.Persona == Wary {
				continue
			}
		case Mismatch:
			if s.Persona == Wary && g.Drawn != "" {
				t = g.Drawn + "\n"
			}
		}
		b.WriteString(t)
	}
	return b.String()
}

var nextFieldRE = regexp.MustCompile(`\s[A-Z][A-Za-z]*(?: [A-Za-z]+){0,2}:`)

// extract finds the words after key: on the same line, or, when the line ends
// there, on the next.
func extract(text, key string) string {
	lines := strings.Split(text, "\n")
	lk := strings.ToLower(key)
	for i, line := range lines {
		at := strings.Index(strings.ToLower(line), lk)
		if at < 0 {
			continue
		}
		rest := strings.TrimSpace(line[at+len(key):])
		rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
		for _, d := range []string{"- ", "– ", "— "} {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, d))
		}
		for _, w := range []string{"is ", "was ", "are "} {
			if strings.HasPrefix(strings.ToLower(rest), w) {
				rest = strings.TrimSpace(rest[len(w):])
			}
		}
		// A line that runs on into the next field ends where that field's name starts.
		if loc := nextFieldRE.FindStringIndex(rest); loc != nil {
			rest = strings.TrimSpace(rest[:loc[0]])
		}
		if rest == "" {
			for j := i + 1; j < len(lines); j++ {
				if t := strings.TrimSpace(lines[j]); t != "" {
					return t
				}
			}
		}
		return rest
	}
	return ""
}
