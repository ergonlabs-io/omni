package policy

import (
	"context"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func decideAs(t *testing.T, role event.SessionRole, l Layers, tool string, tainted bool) Decision {
	t.Helper()
	l.Role = role
	v, err := New(l).Check(context.Background(), Query{Subject: event.Subject{Type: SubjectTool, Tool: tool}, Tainted: tainted})
	if err != nil {
		t.Fatal(err)
	}
	return v.Decision
}

// A browser child reads pages, so no layer can give it a shell, an edit, or a child
// that has them, and a clean or tainted session makes no difference.
func TestABrowserChildCantRunCommandsOrEdit(t *testing.T) {
	allowAll := mustParse("user", "tool bash * allow\ntool edit * allow\ntool spawn * allow")
	for _, tool := range []string{"bash", "edit", "spawn"} {
		for _, tainted := range []bool{false, true} {
			if got := decideAs(t, event.RoleBrowser, Layers{User: allowAll, Org: allowAll}, tool, tainted); got != Deny {
				t.Errorf("%s (tainted %v) is %s in a browser child", tool, tainted, got)
			}
		}
	}
}

// The role takes things away and nothing else: the rest of its tools, and every tool
// of a plain session or a role nobody knows, are as they were.
func TestARoleOnlyNarrows(t *testing.T) {
	for _, tool := range []string{"read", "search", "todo", "message", "mcp"} {
		plain := decideAs(t, "", Layers{}, tool, false)
		if got := decideAs(t, event.RoleBrowser, Layers{}, tool, false); got != plain {
			t.Errorf("%s: %s in a browser child, %s in a plain session", tool, got, plain)
		}
	}
	for _, role := range []event.SessionRole{"", "made-up"} {
		for _, tool := range []string{"bash", "edit", "spawn"} {
			if got := decideAs(t, role, Layers{}, tool, false); got != Allow {
				t.Errorf("role %q: %s is %s", role, tool, got)
			}
		}
	}
}
