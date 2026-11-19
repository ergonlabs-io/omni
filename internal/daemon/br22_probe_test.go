package daemon

import (
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// Probes from the independent browser boundary review (BR-22). Each pins what the
// code does today. Where that is a gap the review found, the test says so and fails
// once the gap is closed, so whoever closes it turns the probe into the regression
// test by flipping the one assertion it names.

// BR-22 F1. The real-model level (enablement.RealModel) waits for the browser review,
// and the daemon applies it only to a run that native.allow_real_credentials let
// start (Native.config's realModel is Models.Provider's overridden). A session on a
// hosted provider's own API with a key a person added with `omni key add` is not
// overridden: it runs on a real model, and is offered the browser, which public_sites
// allows. So a hosted model drives omni's browser in a native session while
// daemon.status says real_model is refused.
func TestBR22AnAddedKeyIsARealModelTheBrowserDoesntSee(t *testing.T) {
	if err := enablement.Check(enablement.RealModel); err == nil {
		t.Skip("real_model is allowed now, so this gap no longer matters")
	}
	if err := enablement.Check(enablement.PublicSites); err != nil {
		t.Skip("public_sites is refused, so no browser is offered at all")
	}
	m := modelsIn(t, "[native]\nmodel = \"claude-test\"\n")
	withKeys(t, &m)
	if _, _, err := m.Keys.Add(apikeys.Anthropic, addedKey, apikeys.Scope{Projects: []event.ProjectID{"prj_on"}}); err != nil {
		t.Fatal(err)
	}
	meta := event.SessionMeta{ID: "ses_1", ProjectID: "prj_on", Kind: event.SessionKind("native"), Model: "claude-test"}
	p, overridden, err := m.Provider(meta)
	if err != nil {
		t.Fatal(err)
	}
	// It is a hosted provider's API, on a real (here fake) key.
	if p.Family() != provider.FamilyAnthropic {
		t.Fatalf("family %q", p.Family())
	}

	def := firstparty.Definition{Name: browserServer, Program: "browser-test", SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		Level: enablement.PublicSites, Tier: event.TierBrowse}
	launcher := firstparty.New(firstparty.Options{Catalog: []firstparty.Definition{def}, Enabled: func() []string { return []string{browserServer} }})
	defer launcher.Close()
	n := &Native{FirstParty: launcher, Capacity: capacity.New(capacity.Options{}), Provider: m.Provider}
	offered := n.config(api.NativeSession{Meta: meta}, p, overridden, nil, nil, nil, "").FirstParty.Enabled()

	// The pane asks the same question, the same way.
	pane := (&Panes{native: n}).realModel(meta)

	// GAP: flip to `!overridden && slices.Contains(...)` being a failure once fixed.
	if overridden || pane || !slices.Contains(offered, browserServer) {
		t.Fatalf("BR-22 F1 looks closed (overridden=%v pane=%v offered=%v): make this the regression test, "+
			"asserting a run on an added key is offered no browser while real_model is refused", overridden, pane, offered)
	}
	t.Logf("BR-22 F1 (open): a native run on an added %s key is offered %v although real_model is refused", p.Family(), offered)
}
