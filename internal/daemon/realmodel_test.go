package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// A session on a hosted provider's own API, on a key a person added with
// `omni key add`, runs on a real model though nothing was overridden. The real-model
// level (enablement.RealModel) applies to it as it does to a run
// native.allow_real_credentials let start: it is offered no browser while real_model is
// refused, and the pane, which asks the same question, agrees (BR-22 F1).
// TestAllowRealCredentialsDoesntLiftTheBrowser covers the override.
func TestAnAddedKeyIsARealModelTheBrowserDoesntOffer(t *testing.T) {
	if err := enablement.Check(enablement.RealModel); err == nil {
		t.Skip("real_model is allowed now, so a hosted model may have the browser")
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

	def := firstparty.Definition{Name: browserServer, Program: "browser-test", SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		Level: enablement.PublicSites, Tier: event.TierBrowse}
	launcher := firstparty.New(firstparty.Options{Catalog: []firstparty.Definition{def}, Enabled: func() []string { return []string{browserServer} }})
	defer launcher.Close()
	n := &Native{FirstParty: launcher, Capacity: capacity.New(capacity.Options{}), Provider: m.Provider}

	// What every run asks: a run, a child, a fork, a changed model and a schedule's
	// run all start in Native.Run, which resolves the session again.
	s, p, reach, err := n.resolve(api.NativeSession{Meta: meta})
	if err != nil {
		t.Fatal(err)
	}
	if p.Family() != provider.FamilyAnthropic {
		t.Fatalf("family %q", p.Family())
	}
	if !reach.Hosted || reach.Overridden {
		t.Fatalf("an added key's run: %+v, want hosted and not overridden", reach)
	}
	run := n.config(s, p, reach, nil, nil, nil, "").FirstParty
	if got := run.Enabled(); slices.Contains(got, browserServer) {
		t.Fatalf("a run on an added key is offered the browser while real_model is refused: %v", got)
	}
	if _, err := run.Launch(t.Context(), browserServer); err == nil || !strings.Contains(err.Error(), "native.allow_real_credentials in omni.conf doesn't change this") {
		t.Fatalf("launch on an added key: %v", err)
	}

	if !(&Panes{native: n}).realModel(meta) {
		t.Fatal("the pane takes an added key's session for a local model")
	}

	// The same project with the key removed is held, not a local model: nothing runs.
	if err := m.Keys.Remove(apikeys.Anthropic); err != nil {
		t.Fatal(err)
	}
	if _, _, reach, err := n.resolve(api.NativeSession{Meta: meta}); err == nil || reach.Hosted {
		t.Fatalf("with no key: %+v %v", reach, err)
	}
	// The pane can't tell what a session that can't resolve would run on, so it takes
	// it for a hosted model and offers no browser.
	if !(&Panes{native: n}).realModel(meta) {
		t.Fatal("the pane fails open on a session it can't resolve")
	}
}
