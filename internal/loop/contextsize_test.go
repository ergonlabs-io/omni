package loop

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A model call's usage says how big the window is when [models] gives one, whatever the
// model is called, and leaves it unknown when only the loop's default guesses at it.
func TestUsageSaysTheContextWindowItKnows(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		window int64
		want   string
	}{
		"known":   {window: 1_000_000, want: "context 5/1000000"},
		"unknown": {want: "context 5/?"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, serve(anthropicStream(text("hi"))))
			b.model = "anthropic/claude-opus-4.6"
			b.limits.ContextWindow = c.window
			b.say("go")
			b.complete(1)
			var lines []string
			for _, e := range b.entries() {
				if u, ok := e.Item.Body.(event.Usage); ok && u.Scope == ModelCallScope {
					lines = append(lines, e.Item.Text())
				}
			}
			if len(lines) != 1 || !strings.Contains(lines[0], c.want) {
				t.Fatalf("usage %q, want %q", lines, c.want)
			}
		})
	}
}
