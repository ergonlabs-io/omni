package bridge

import (
	"strings"
	"testing"
)

// The agent is the one who tells the person "every Monday" ends, so the tool says so.
func TestTheCreateToolTellsTheAgentToSayWhenItEnds(t *testing.T) {
	for _, tool := range scheduleTools {
		if tool.name != ToolScheduleCreate {
			continue
		}
		for _, want := range []string{"7 days", "720h", "tell the person the end date"} {
			if !strings.Contains(tool.description, want) {
				t.Fatalf("description lacks %q: %s", want, tool.description)
			}
		}
		return
	}
	t.Fatal("no create tool")
}
