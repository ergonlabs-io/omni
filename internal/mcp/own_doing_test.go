package mcp

import "testing"

// A call of one of the daemon's own servers has a row in plain words, not "mcp
// omni.schedule schedule_create"; a server with none keeps its call's name.
func TestAnOwnServersCallHasPlainWords(t *testing.T) {
	t.Parallel()
	doing := func(tool string) string {
		if tool == "schedule_create" {
			return "Setting up a schedule"
		}
		return ""
	}
	m := New(Options{Load: func() ([]Server, error) {
		return []Server{OwnServer("omni.schedule", &Own{Doing: doing}), OwnServer("omni.other", &Own{})}, nil
	}})
	for _, c := range []struct{ server, tool, want string }{
		{"omni.schedule", "schedule_create", "Setting up a schedule"},
		{"omni.schedule", "nothing_like_it", ""},
		{"omni.other", "x", ""},
		{"unknown", "x", ""},
	} {
		if got := m.ownDoing(c.server, c.tool); got != c.want {
			t.Errorf("%s %s: got %q, want %q", c.server, c.tool, got, c.want)
		}
	}
}
