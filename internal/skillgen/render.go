package skillgen

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// page is a text a page showed, as SKILL.md and a review say it: a code span, which
// markdown renders as it is (no link, emphasis or heading in it does anything), and
// marked as the page's, never as omni's own words.
func page(s string) string {
	return codeSpan(s) + " (text from the page)"
}

// codeSpan is s on one line as a markdown code span: fenced by one more backtick than
// the longest run in it, with spaces inside the fence so a backtick at either end
// stays text. Control characters are quoted.
func codeSpan(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return '\uFFFD'
		}
		return r
	}, s)
	run, longest := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	if s == "" {
		return fence + " " + fence
	}
	return fence + " " + s + " " + fence
}

// person is the person's words, quoted and marked as theirs.
func person(s string) string {
	return strconv.Quote(strings.Join(strings.Fields(s), " ")) + " (your words)"
}

func locatorText(l *skillrun.Locator) string {
	if l == nil {
		return "the page"
	}
	out := l.Role
	if l.Name != "" {
		out += " " + page(l.Name)
	}
	if l.Within != nil {
		out += " in " + locatorText(l.Within)
	}
	return out
}

func valueText(v *skillrun.Value, p *skillrun.Plan) string {
	switch {
	case v == nil:
		return "nothing"
	case v.Param != "":
		if p.Params[v.Param].Derive != "" {
			return fmt.Sprintf("%s (worked out each run: %s)", v.Param, p.Params[v.Param].Derive)
		}
		return fmt.Sprintf("%s (asked each run)", v.Param)
	case v.Output != "":
		return fmt.Sprintf("the value read as %s", v.Output)
	}
	return "the value you typed when you recorded it (the same every run)"
}

// stepLine is a step's line, from a template per op: never a sentence the model wrote.
func stepLine(s skillrun.Step, p *skillrun.Plan) string {
	switch s.Op {
	case skillrun.OpNavigate:
		return "Open " + page(s.Path) + "."
	case skillrun.OpClick:
		return "Click " + locatorText(s.Target) + "."
	case skillrun.OpType:
		return "Type " + valueText(s.Value, p) + " into " + locatorText(s.Target) + "."
	case skillrun.OpSelect:
		return "Choose " + page(s.Option) + " in " + locatorText(s.Target) + "."
	case skillrun.OpCheck:
		if s.On != nil && *s.On {
			return "Tick " + locatorText(s.Target) + "."
		}
		return "Untick " + locatorText(s.Target) + "."
	case skillrun.OpExtractValue:
		return fmt.Sprintf("Read the value labelled %s in %s, as %s.", page(s.Label), locatorText(s.Target), s.Output)
	case skillrun.OpExtractTable:
		cols := make([]string, len(s.Columns))
		for i, c := range s.Columns {
			cols[i] = codeSpan(c)
		}
		return fmt.Sprintf("Read the %s, columns %s (text from the page), as %s.", locatorText(s.Target), strings.Join(cols, ", "), s.Output)
	}
	return s.Op + "."
}

// classLines are the approvals, one sentence per class the plan's steps have, from
// the class and never written as prose.
var classLines = map[string]string{
	"navigate": "Steps classed navigate only open recorded pages of the plan's origins.",
	"type":     "Steps classed type fill in a field. On the practice browser they run, and anything they would send that isn't a GET is blocked before it goes.",
	"submit":   "Steps classed submit press a button. On the practice browser they run, and anything they would send that isn't a GET is blocked before it goes; elsewhere they ask you first.",
}

// SkillMD renders the plan for a person to read, from fixed templates. The description
// is the person's goal, in their words.
func SkillMD(p *skillrun.Plan, t *skillrec.Trace) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", p.Name)
	b.WriteString("This skill is pending: generated from a recording, and not active until you have reviewed, tried and accepted it.\n\n")
	b.WriteString("## When to use\n\n")
	if t.Goal != "" {
		fmt.Fprintf(&b, "%s\n\n", person(t.Goal))
	} else {
		b.WriteString("(You gave no goal when you recorded it.)\n\n")
	}
	b.WriteString("## Inputs and access\n\n")
	names := make([]string, 0, len(p.Params))
	for n := range p.Params {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		prm := p.Params[n]
		if prm.Derive != "" {
			fmt.Fprintf(&b, "- %s: a %s, worked out each run as %s in your time zone.\n", n, prm.Type, prm.Derive)
		} else {
			fmt.Fprintf(&b, "- %s: a %s, asked each run.\n", n, prm.Type)
		}
	}
	fmt.Fprintf(&b, "- Sites: %s only.\n", strings.Join(p.Origins, ", "))
	if a := p.Identity.Account; a != nil {
		fmt.Fprintf(&b, "- The account: %s, checked by its identifier before step %s and after every page change from then on.\n", page(a.ShownAs), strings.TrimPrefix(a.Source.StepID, "s"))
	}
	for _, e := range t.Events {
		if e.Kind == skillrec.KindSignin {
			b.WriteString("- Signing in is yours: the recording had a sign-in, and the skill never types one.\n")
			break
		}
	}
	b.WriteString("\n## Steps\n\n")
	for i, s := range p.Steps {
		fmt.Fprintf(&b, "%d. (step %s) %s\n", i+1, strings.TrimPrefix(s.StepID, "s"), stepLine(s, p))
	}
	b.WriteString("\n## Validation\n\n")
	for _, s := range p.Steps {
		if s.Post == nil {
			continue
		}
		line := fmt.Sprintf("- After step %s the page is at %s", strings.TrimPrefix(s.StepID, "s"), page(s.Post.Path))
		if s.Post.Heading != "" {
			line += " and shows the heading " + page(s.Post.Heading)
		}
		b.WriteString(line + ".\n")
	}
	if c := p.Identity.Period; c != nil {
		fmt.Fprintf(&b, "- The page's period, after %s, is %s.\n", page(c.Prefix), c.Param)
	}
	if c := p.Identity.Currency; c != nil {
		fmt.Fprintf(&b, "- Values are in %s, after %s.\n", c.Expect, page(c.Prefix))
	}
	for _, inv := range p.Invariants {
		fmt.Fprintf(&b, "- %s's column %s adds up to %s.\n", inv.Sum, codeSpan(inv.Column), inv.Equals)
	}
	b.WriteString("\n## Output\n\n")
	for _, s := range p.Steps {
		switch s.Op {
		case skillrun.OpExtractValue:
			typ := s.Type
			if typ == "" {
				typ = "text"
			}
			fmt.Fprintf(&b, "- %s: %s.\n", s.Output, typ)
		case skillrun.OpExtractTable:
			fmt.Fprintf(&b, "- %s: a table.\n", s.Output)
		}
	}
	b.WriteString("\n## Approvals\n\n")
	var classes []string
	for _, s := range p.Steps {
		if s.Class != "" && !slices.Contains(classes, s.Class) {
			classes = append(classes, s.Class)
		}
	}
	slices.Sort(classes)
	for _, c := range classes {
		fmt.Fprintf(&b, "- %s\n", classLines[c])
	}
	if len(p.Notes) > 0 {
		b.WriteString("\n## Your notes\n\n")
		for _, n := range p.Notes {
			fmt.Fprintf(&b, "- Step %s: %s\n", strings.TrimPrefix(n.StepID, "s"), person(n.Text))
		}
	}
	return b.String()
}

// Question is one of the review's questions, from a template, about what a
// demonstration can't show. The answer is the person's, at review.
type Question struct {
	Kind   string `json:"kind"` // empty, partial, why_row or worked
	StepID string `json:"step_id"`
	Text   string `json:"text"`
}

// MaxQuestions is how many questions a review asks at most.
const MaxQuestions = 3

// Questions are the review's questions, from templates, at most MaxQuestions. A
// table's "none" and "more than one page" come first, so that empty and partial
// results rest on what the person said rather than on guesses from the page's words.
func Questions(p *skillrun.Plan, t *skillrec.Trace) []Question {
	var empty, partial, rows, worked []Question
	for _, s := range p.Steps {
		switch s.Op {
		case skillrun.OpExtractTable:
			empty = append(empty, Question{Kind: "empty", StepID: s.StepID,
				Text: fmt.Sprintf("How do you know there are none? When %s has no rows, what does the page show?", s.Output)})
			partial = append(partial, Question{Kind: "partial", StepID: s.StepID,
				Text: fmt.Sprintf("Is there more than one page of %s? If so, how do you get to the next one?", s.Output)})
		case skillrun.OpClick:
			seq, _ := strconv.Atoi(strings.TrimPrefix(s.StepID, "s"))
			for _, e := range t.Events {
				if e.Seq == seq && e.Target != nil && e.Target.Row != nil {
					rows = append(rows, Question{Kind: "why_row", StepID: s.StepID,
						Text: fmt.Sprintf("Why this row? Step %d clicked one row of a table: what makes it the right one?", seq)})
				}
			}
		case skillrun.OpExtractValue:
			worked = append(worked, Question{Kind: "worked", StepID: s.StepID,
				Text: fmt.Sprintf("How do you know it worked? What should %s look like?", s.Output)})
		}
	}
	var out []Question
	for _, q := range slices.Concat(empty, partial, rows, worked) {
		if len(out) == MaxQuestions {
			break
		}
		out = append(out, q)
	}
	return out
}
