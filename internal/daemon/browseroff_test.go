package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// BR-33 narrows BR-11: a wrapped session has omni's browser when its own launch
// offered it, which only a person's --browser does, and nothing else does. A wake
// fork, and a wrapped session anything but a person at a terminal started, stays
// without, whatever its launch says.
func TestOnlyAPersonsLaunchGivesAWrappedSessionTheBrowser(t *testing.T) {
	launcher := firstparty.New(firstparty.Options{Dir: t.TempDir(), Catalog: browserCatalog(),
		Enabled: func() []string { return []string{browserServer} }})
	defer launcher.Close()
	open := wrappedBrowser(launcher)
	parent := &event.ParentRef{Session: "ses_P"}
	for _, c := range []struct {
		name     string
		meta     event.SessionMeta
		launched bool
		want     string // "" is allowed
	}{
		{"claude, launched with it", event.SessionMeta{Kind: "wrapped:claude"}, true, ""},
		{"codex, launched with it", event.SessionMeta{Kind: "wrapped:codex"}, true, ""},
		{"claude, launched without it", event.SessionMeta{Kind: "wrapped:claude"}, false, "omni --browser"},
		{"started headless by a client", event.SessionMeta{Kind: "wrapped:claude", Headless: true}, true, "a person launched"},
		{"a child", event.SessionMeta{Kind: "wrapped:codex", Parent: parent}, true, "a person launched"},
		{"a fork", event.SessionMeta{Kind: "wrapped:claude", ForkOf: "ses_1"}, true, "a person launched"},
		{"a wake", event.SessionMeta{Kind: "wrapped:claude", Role: event.RoleWake}, true, "wake"},
		{"a browser child", event.SessionMeta{Kind: "wrapped:claude", Role: event.RoleBrowser}, true, "a person launched"},
		{"native, said to be launched", event.SessionMeta{Kind: "native"}, true, "isn't available"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.meta.ID, c.meta.ProjectID = "ses_1", "prj_A"
			l, err := open(c.meta, c.launched)
			if c.want == "" {
				if err != nil || len(l.Enabled()) != 1 {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if !errors.Is(err, firstparty.ErrBrowserOff) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want a refusal saying %q", err, c.want)
			}
		})
	}
	// A native session's own runs never go by a launch's word.
	if why := browserOff(event.SessionMeta{Kind: "native"}, false); why != "" {
		t.Fatalf("a plain native session lost its browser: %s", why)
	}
	if why := browserOff(event.SessionMeta{Kind: "native", Role: event.RoleWake}, true); why == "" {
		t.Fatal("a wake fork got a browser")
	}
}
