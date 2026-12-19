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
