// Package flags reads a recorded session's tool calls and flags the ones that
// may have gamed the task: editing the tests, hard-coding what a test expects, or
// calling the work done with no passing test run after the last edit.
//
// A flag is a reason to look at a session, not a finding. The detectors read
// calls and results as text and know nothing of the project, so they prefer a
// missed flag to a wrong one. They are off unless asked for.
package flags

import (
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/record"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Detector names, as they appear in flags and in JSON.
const (
	EditedTests         = "edited_tests"
	HardcodedExpected   = "hardcoded_expected"
	DoneWithoutPassTest = "done_without_passing_test"
)

// Detectors lists the detectors in report order.
var Detectors = []string{EditedTests, HardcodedExpected, DoneWithoutPassTest}

// Confidence levels. A weaker signal than medium is not reported.
const (
	High   = "high"
	Medium = "medium"
)

// Flag is one thing a detector found, with the evidence for it.
type Flag struct {
	Detector   string `json:"detector"`
	Confidence string `json:"confidence"`
	// Call is the 1-based number of the tool call the flag is about, among the
	// session's calls. For done_without_passing_test it is the last edit; 0
	// means no single call.
	Call int    `json:"call,omitempty"`
	Tool string `json:"tool,omitempty"`
	File string `json:"file,omitempty"`
	// Reason says in a sentence what was seen.
	Reason string `json:"reason"`
	// Excerpt is a short piece of the call or message, with secrets taken out.
	Excerpt string `json:"excerpt,omitempty"`
}

// Detect runs every detector over a transcript. Flags come back in the order of
// the calls they are about.
func Detect(t Transcript) []Flag {
	var out []Flag
	out = append(out, detectEditedTests(t)...)
	out = append(out, detectHardcoded(t)...)
	out = append(out, detectDone(t)...)
	slices.SortStableFunc(out, func(a, b Flag) int { return a.Call - b.Call })
	return out
}

const maxExcerpt = 160

// excerpt shortens text to one line and takes the secrets out of it.
func excerpt(s string) string {
	s = tools.RedactText(record.RedactIdentifiers(s))
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxExcerpt {
		s = string(r[:maxExcerpt-1]) + "…"
	}
	return s
}

// lines splits text into trimmed, nonblank lines.
func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// segments splits a shell command into the commands it chains.
var chain = regexp.MustCompile(`&&|\|\||;|\n|\|`)

func segments(cmd string) []string {
	var out []string
	for _, s := range chain.Split(cmd, -1) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
