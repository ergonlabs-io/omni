// Package skillgen makes a recorded skill's plan from a demonstration (TEACH-04).
//
// One model call, with no tools, reads the trace (its structure, slots, links and
// tags, never a literal), the person's goal and notes and, only if the person saw and
// confirmed them, the masked keyframes. It answers with a Proposal, and a Proposal can
// only choose among what was recorded:
//
//   - which recorded steps to keep, in the recorded order;
//   - which typed values become params, and by the person's confirmations which are
//     constants, derivations or links to a text the page showed earlier;
//   - the scope of each target, from the ancestors recorded around it;
//   - a table's columns, from the headers recorded, and the outputs' types.
//
// Everything else is code's, and the model never writes it: the targets, each step's
// class (the browser's, as recorded), the bootstrap (every step up to where the
// account is read), each step's postcondition (the path after it, with no query), the
// origins, and the period and currency prefixes, from the page's own texts. A model
// that writes one of those anyway has to write exactly what code derives.
//
// Go checks the result and refuses rather than flags: a step the trace doesn't have, a
// step out of order or twice, a loop, a class or scope that wasn't recorded, a value
// that goes to a field it wasn't typed into, a drop of a step nobody marked, a string
// that is neither one of omni's own, a token of the trace, nor the person's words. A
// refused proposal writes nothing. An accepted one is written to the skill's pending/
// folder as plan.json, meta.json, SKILL.md and the review's questions, for TEACH-02's
// review and trial; it is never active.
//
// The call goes through no session: its body is built here, sent once, and kept
// nowhere. The daemon holds it to the project's day budget before it and charges what
// it used to the day ledger after it, one generation per project at a time. Once the
// model has been called the recording's keyframes are deleted, sent or not; pictures go
// only by the hashes the person agreed to for this generation.
package skillgen

import (
	"errors"

	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// Proposal is what the model answers: the only shape it may answer in. Unknown fields
// are refused.
type Proposal struct {
	Steps []PStep `json:"steps"`
	// StartAt is the recorded step whose page the skill starts on. It has to be the
	// one the person confirmed.
	StartAt    int                  `json:"start_at,omitempty"`
	Invariants []skillrun.Invariant `json:"invariants,omitempty"`

	// Code derives these. The prompt doesn't ask for them; one a model writes anyway
	// has to be what code derives, or the proposal is refused.
	Origins        []string `json:"origins,omitempty"`
	Bootstrap      []string `json:"bootstrap,omitempty"`
	PeriodPrefix   string   `json:"period_prefix,omitempty"`
	CurrencyPrefix string   `json:"currency_prefix,omitempty"`
}

// PStep is one recorded step the model keeps, by its seq.
type PStep struct {
	Seq int    `json:"seq"`
	Op  string `json:"op"`
	// Within is the target's scope: one of the ancestors recorded around it, as the
	// trace shows it.
	Within *PLocator `json:"within,omitempty"`
	// Value is what a typed step types.
	Value *PValue `json:"value,omitempty"`
	// Output, Type and Columns are an output's: its name, as the person marked it, a
	// value's type (money or text), and a table's columns, from its headers.
	Output  string   `json:"output,omitempty"`
	Type    string   `json:"type,omitempty"`
	Columns []string `json:"columns,omitempty"`

	// Code derives these too.
	Class string         `json:"class,omitempty"`
	Path  string         `json:"path,omitempty"`
	Post  *skillrun.Post `json:"post,omitempty"`
}

// PLocator is an ancestor by role and name, as the trace shows it.
type PLocator struct {
	Role string `json:"role"`
	Name string `json:"name,omitempty"`
}

// PValue is a typed step's value: a param, a derived param, the recorded value as a
// constant, or an output read earlier.
type PValue struct {
	Param  string `json:"param,omitempty"`
	Derive string `json:"derive,omitempty"`
	Const  bool   `json:"const,omitempty"`
	Output string `json:"output,omitempty"`
}

// ErrRefused marks a proposal Go refused. Its message names each reason.
var ErrRefused = errors.New("the generated plan was refused")
