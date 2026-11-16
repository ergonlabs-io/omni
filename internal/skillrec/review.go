package skillrec

import (
	"errors"
	"fmt"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Review is what the person confirmed of what code proposed, before a skill is made
// from a recording. Nothing here is a literal: each entry names a step by its seq.
// Code never fills it in on its own: a generator treats what is missing as not
// confirmed, and refuses a plan that rests on it.
type Review struct {
	// Marks are the steps code offered as mistakes (undone by back, typed again) that
	// the person agreed were mistakes. The person's own marks need no entry.
	Marks []int `json:"marks,omitempty"`
	// StartAt is the step whose page the skill starts on, instead of where the
	// recording began: a page before the account is chosen, with no identifier in its
	// path. 0 is where the recording began.
	StartAt int `json:"start_at,omitempty"`
	// Links are the typed steps whose value the person agreed is a text the page
	// showed earlier, by the link code proposed for them.
	Links []int `json:"links,omitempty"`
	// Constants are the typed steps whose value is the same every run.
	Constants []int `json:"constants,omitempty"`
	// Derivations are the typed steps whose value is worked out each run, by the tag
	// code proposed for each (today, for instance).
	Derivations map[int]string `json:"derivations,omitempty"`
}

// SetReview records the person's confirmations for a recording, replacing any
// earlier ones, and returns the trace with them applied. Each entry has to name
// something code proposed for that step: a confirmation of nothing is refused.
func (s *Store) SetReview(project event.ProjectID, id string, rv Review) (*Trace, error) {
	t, err := s.Trace(project, id)
	if err != nil {
		return nil, err
	}
	if t.State == StateRecording {
		return nil, errors.New("this recording is still going: stop it first")
	}
	events := map[int]Event{}
	for _, e := range t.Events {
		events[e.Seq] = e
	}
	proposed := func(seq int, kind, tag string) bool {
		return slices.ContainsFunc(t.Proposals, func(p Proposal) bool {
			return p.Seq == seq && p.Kind == kind && (tag == "" || p.Tag == tag)
		})
	}
	for _, seq := range rv.Marks {
		if !slices.ContainsFunc(t.Marks, func(m Mark) bool { return m.Seq == seq && m.Kind == "mistake" }) {
			return nil, fmt.Errorf("step %d isn't offered as a mistake", seq)
		}
	}
	if rv.StartAt != 0 {
		if _, ok := events[rv.StartAt]; !ok {
			return nil, fmt.Errorf("there is no step %d", rv.StartAt)
		}
	}
	for _, seq := range rv.Links {
		if !proposed(seq, "link", "") {
			return nil, fmt.Errorf("step %d has no link to confirm", seq)
		}
	}
	for _, seq := range rv.Constants {
		if e, ok := events[seq]; !ok || !(e.Kind == KindType && e.ValueRef != "" || e.Kind == KindSelect && e.OptionRef != "") {
			return nil, fmt.Errorf("step %d has no typed value or choice omni kept", seq)
		}
	}
	for seq, tag := range rv.Derivations {
		if !proposed(seq, "derivation", tag) {
			return nil, fmt.Errorf("step %d has no derivation %q to confirm", seq, tag)
		}
	}
	for _, seq := range rv.Constants {
		if _, ok := rv.Derivations[seq]; ok || slices.Contains(rv.Links, seq) {
			return nil, fmt.Errorf("step %d's value is either a constant, a link or a derivation, not two", seq)
		}
	}
	for _, seq := range rv.Links {
		if _, ok := rv.Derivations[seq]; ok {
			return nil, fmt.Errorf("step %d's value is either a link or a derivation, not both", seq)
		}
	}
	dir, _ := s.path(project, id)
	j, err := openJournal(dir)
	if err != nil {
		return nil, err
	}
	defer j.Close()
	r := &Recording{s: s, dir: dir, j: j}
	if err := r.append(entry{Op: "review", Review: &rv}); err != nil {
		return nil, err
	}
	return s.recompile(project, id)
}

// applyReview marks confirmed the code's mistake marks the person agreed with. Code
// derives its marks again at every compile, so this runs after derive.
func applyReview(t *Trace) {
	if t.Review == nil {
		return
	}
	for i := range t.Marks {
		if t.Marks[i].By == "code" {
			t.Marks[i].Confirmed = slices.Contains(t.Review.Marks, t.Marks[i].Seq)
		}
	}
}

// WithReview is the trace as one review has it, whatever review the journal holds
// now: a generation works from the confirmations it was given, never from ones
// another wrote since.
func (t *Trace) WithReview(rv Review) *Trace {
	c := *t
	c.Marks = slices.Clone(t.Marks)
	c.Review = &rv
	applyReview(&c)
	return &c
}
