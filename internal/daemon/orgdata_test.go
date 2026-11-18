package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// allow.providers holds for the API a native session is given, wherever its model
// came from: Provider runs for every run, and ModelAllowed is what session.create,
// session.fork and daemon.setModel ask.
func TestOrgBindsTheProviderASessionGets(t *testing.T) {
	newModels := func(t *testing.T, conf, policy string) Models {
		m := modelsIn(t, conf)
		withKeys(t, &m)
		if _, _, err := m.Keys.Add(apikeys.Anthropic, addedKey, apikeys.Scope{Projects: []event.ProjectID{"prj_on"}}); err != nil {
			t.Fatal(err)
		}
		m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n"+policy)
		return m
	}
	session := event.SessionMeta{Model: "claude-test", ProjectID: "prj_on"}

	m := newModels(t, "", "[allow]\nproviders = [\"anthropic\"]\n")
	if p, _, err := m.Provider(session); err != nil || p == nil {
		t.Fatalf("an allowed provider: %v", err)
	}
	if err := m.ModelAllowed("prj_on", "claude-test"); err != nil {
		t.Fatalf("an allowed provider: %v", err)
	}

	for name, c := range map[string]struct{ conf, policy, model, want string }{
		"family's own API": {"", "[allow]\nproviders = [\"bedrock\"]\n", "claude-test", "api.anthropic.com is anthropic"},
		"another family":   {"", "[allow]\nproviders = [\"anthropic\"]\n", "gpt-test", "api.openai.com is openai"},
		"a local backend":  {"[native]\nbackend = \"local\"\n" + localBackend, "[allow]\nproviders = [\"bedrock\"]\n", "from-backend", "is local"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newModels(t, c.conf, c.policy)
			_, _, err := m.Provider(event.SessionMeta{Model: c.model, ProjectID: "prj_on"})
			if err == nil || !strings.Contains(err.Error(), "organization's policy") {
				t.Fatalf("Provider: %v, want the org's refusal", err)
			}
			err = m.ModelAllowed("prj_on", c.model)
			if err == nil || !strings.Contains(err.Error(), "organization's policy") {
				t.Fatalf("ModelAllowed: %v, want the org's refusal", err)
			}
			if c.want != "" && !strings.Contains(err.Error(), c.want) && !strings.Contains(err.Error(), "native.backend") {
				t.Fatalf("ModelAllowed: %v, want it to say %q", err, c.want)
			}
		})
	}
}

// Listing a provider's models sends a key to it, so a provider the org doesn't allow
// isn't asked.
func TestOrgProvidersBindAModelListing(t *testing.T) {
	for name, c := range map[string]struct {
		policy   string
		wantSent bool
	}{
		"allowed":     {"[allow]\nproviders = [\"local\"]\n", true},
		"not allowed": {"[allow]\nproviders = [\"bedrock\"]\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			ant := newLister(t, "claude-a")
			s := settingsIn(t, "")
			withKeys(t, &s.Readiness.Models)
			if _, _, err := s.Readiness.Models.Keys.Add(apikeys.Anthropic, addedKey, apikeys.Scope{}); err != nil {
				t.Fatal(err)
			}
			s.catalog.base = map[string]string{provider.FamilyAnthropic: ant.URL}
			s.Readiness.Models.org = orgFiles(t, "org = \"acme\"\nversion = 1\n"+c.policy)
			refresh(t, s, provider.FamilyAnthropic, false)
			if sent := ant.sent() > 0; sent != c.wantSent {
				t.Fatalf("asked the provider: %v, want %v", sent, c.wantSent)
			}
		})
	}
}

// The daemon's own deleting goes by the org's ceiling over a looser omni.conf: the
// sweep, checkpoints and captures (and with them stored requests) all read these.
func TestOrgRetentionBindsTheSweep(t *testing.T) {
	m := modelsIn(t, "[sessions]\nretention_days = 0\ncapture_retention_days = 30\n")
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[caps]\n\"sessions.retention_days\" = 20\n\"sessions.capture_retention_days\" = 2\n")
	day := 24 * time.Hour
	if got := m.Retention(); got != 20*day {
		t.Errorf("Retention = %v, want the org's 20 days over never", got)
	}
	if got := m.CheckpointRetention(); got != 20*day {
		t.Errorf("CheckpointRetention = %v, want 20 days", got)
	}
	if got := m.CaptureRetention(); got != 2*day {
		t.Errorf("CaptureRetention = %v, want the org's 2 days over 30", got)
	}
	if days, err := m.RetentionDays(); err != nil || days != 20 {
		t.Errorf("RetentionDays = %d, %v", days, err)
	}
}
