package event

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The app leaves what omni tells the agent after a no out of what it shows the
// person, by matching these texts exactly (desktop/src/renderer/src/toolDetail.ts):
// a change to one here must be made there too, or the person reads it back.
func TestTheAppKnowsWhatTheAgentIsToldAfterANo(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "desktop", "src", "renderer", "src", "toolDetail.ts"))
	if err != nil {
		t.Fatal(err)
	}
	// Its strings may be split over lines with +.
	joined := regexp.MustCompile(`"\s*\+\s*"`).ReplaceAllString(string(data), "")
	for _, said := range []string{RefusedText, StoppedText} {
		if !strings.Contains(joined, `"`+said+`"`) {
			t.Errorf("toolDetail.ts doesn't have %q", said)
		}
	}
}

// Several nos to one step tell the agent each thing the person said, and what a no
// means once: the stop's meaning if any of them asked it to stop.
func TestSeveralNosAreSaidOnce(t *testing.T) {
	t.Parallel()
	no := func(msg string, stop bool) ApprovalDecision {
		return ApprovalDecision{Decision: RejectOnce, By: "7:omni-app:ab12", Message: msg, Stop: stop}
	}
	got := SaidOnce([]ApprovalDecision{no("not that site", false), no("", false), no("not that site", false), no("nor this", false)})
	if strings.Count(got, RefusedText) != 1 || strings.Count(got, "not that site") != 1 || !strings.Contains(got, "nor this") {
		t.Fatalf("%q", got)
	}
	got = SaidOnce([]ApprovalDecision{no("", false), no("stop now", true), no("", false)})
	if strings.Contains(got, RefusedText) || strings.Count(got, StoppedText) != 1 || !strings.Contains(got, "stop now") {
		t.Fatalf("%q", got)
	}
	if got := SaidOnce([]ApprovalDecision{{Decision: RejectOnce, IsAutomatic: true}, {Decision: AllowOnce}}); got != "" {
		t.Fatalf("%q", got)
	}
	if d := no("why", true); d.Said() != SaidOnce([]ApprovalDecision{d}) {
		t.Fatal(d.Said())
	}
}
