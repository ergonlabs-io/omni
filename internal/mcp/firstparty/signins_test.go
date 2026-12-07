package firstparty_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// omni's browser keeps a person's sign-ins only from the signed-in level, so whether
// it does is enablement's answer and nothing else's. The practice browser never does.
func TestTheShippedBrowserKeepsSignInsOnlyAtTheSignedInLevel(t *testing.T) {
	found := false
	for _, def := range firstparty.Catalog() {
		if def.Tier == "" {
			continue
		}
		found = true
		if def.SignIns != enablement.SignedIn {
			t.Errorf("%s keeps sign-ins from %s", def.Name, def.SignIns)
		}
		if got, want := def.KeepsSignIns(), enablement.Check(enablement.SignedIn); (got == nil) != (want == nil) {
			t.Errorf("%s keeps sign-ins: %v; the signed-in level: %v", def.Name, got, want)
		}
	}
	if !found {
		t.Fatal("the catalog has no browser")
	}
	if firstparty.Practice().KeepsSignIns() == nil {
		t.Error("the practice browser keeps sign-ins")
	}
	if (firstparty.Definition{Name: "omni.x", SignIns: enablement.Mock}).KeepsSignIns() == nil {
		t.Error("a server that isn't a browser keeps sign-ins")
	}
}

// A browser that keeps no sign-ins can't be taken over by a person, whether or not
// it's running: the refusal is the launcher's own, before the browser hears of it.
// Handing back is never refused. One whose sign-ins level is allowed goes on to the
// browser as before.
func TestATakeoverIsRefusedForABrowserThatKeepsNoSignIns(t *testing.T) {
	for name, c := range map[string]struct {
		signIns enablement.Level
		kept    bool
	}{
		"none":      {0, false},
		"signed in": {enablement.SignedIn, enablement.Check(enablement.SignedIn) == nil},
		"mock":      {enablement.Mock, true},
	} {
		t.Run(name, func(t *testing.T) {
			def := firstparty.Definition{Name: "omni.browser", Tier: event.TierBrowse, SignIns: c.signIns}
			l := firstparty.New(firstparty.Options{Dir: t.TempDir(), Catalog: []firstparty.Definition{def}}).ForSession("prj_A", "ses_1")
			if got := l.SignIns(def.Name); (got == nil) != c.kept {
				t.Fatalf("kept %v: %v", c.kept, got)
			}
			v, err := l.View(def.Name)
			if err != nil {
				t.Fatal(err)
			}
			defer v.Close()
			_, err = v.Do(context.Background(), map[string]any{"op": "hold", "on": true})
			var no firstparty.Refusal
			if refused := errors.As(err, &no); refused == c.kept {
				t.Errorf("a takeover: %v", err)
			}
			// Not running, so a takeover that's allowed, and any hand-back, reach the
			// browser and are told it isn't there.
			if _, err := v.Do(context.Background(), map[string]any{"op": "hold", "on": false}); !errors.Is(err, firstparty.ErrNotRunning) {
				t.Errorf("a hand-back: %v", err)
			}
			if c.kept && !errors.Is(err, firstparty.ErrNotRunning) {
				t.Errorf("an allowed takeover: %v", err)
			}
		})
	}
}
