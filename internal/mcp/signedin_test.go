package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// An agent's request to hand the browser to a person is refused, before anyone is
// asked and before the browser hears of it, while the browser keeps no sign-ins: a
// person who had it could sign in, and the agent would act with what they left. From
// the level the browser keeps sign-ins at, it reaches the browser as before.
func TestATakeoverIsRefusedWhileTheBrowserKeepsNoSignIns(t *testing.T) {
	for name, c := range map[string]struct {
		signIns enablement.Level
		refused bool
	}{
		"no sign-ins at any level":  {0, true},
		"sign-ins from signed_in":   {enablement.SignedIn, enablement.Check(enablement.SignedIn) != nil},
		"sign-ins at an open level": {enablement.Mock, false},
	} {
		t.Run(name, func(t *testing.T) {
			shop := newShop(t, "site")
			def := shop.def
			def.Tier, def.SignIns = event.TierBrowse, c.signIns
			launcher := firstparty.New(firstparty.Options{Dir: shop.dir, Root: shop.root, Catalog: []firstparty.Definition{def},
				Enabled: func() []string { return []string{shippedName} }})
			t.Cleanup(launcher.Close)
			b := newBench(t, Shipped(launcher)...)
			gate := &tally{answer: event.AllowOnce}
			b.env.Gate = gate
			b.env.Policy = func(context.Context, policy.Query) (policy.Verdict, error) {
				return policy.Verdict{Decision: policy.Allow}, nil
			}
			call := func(tool string, args any) string {
				raw, err := json.Marshal(map[string]any{"server": shippedName, "tool": tool, "arguments": args})
				if err != nil {
					t.Fatal(err)
				}
				return string(b.run(string(raw)).Output)
			}
			call("browser_navigate", map[string]any{"url": firstpartytest.SiteOrigin + "/"})
			out := call("browser_request_takeover", map[string]any{"reason": "Sign in, please."})
			if got := strings.Contains(out, "keeps no sign-ins"); got != c.refused {
				t.Errorf("refused %v: %s", got, out)
			}
			if c.refused {
				if len(gate.asked) != 0 {
					t.Errorf("the person was asked: %+v", gate.asked)
				}
				if !strings.Contains(out, "did not happen") {
					t.Errorf("the agent isn't told it didn't happen: %s", out)
				}
				return
			}
			// The fake browser has nobody to hand over to, and says so: the call reached it.
			if !strings.Contains(out, "Nobody is here to take over") {
				t.Errorf("the takeover didn't reach the browser: %s", out)
			}
		})
	}
}
