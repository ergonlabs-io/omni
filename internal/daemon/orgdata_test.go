package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy/org"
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

// A native session on a Vertex backend that sets its own base_url is sent there,
// so that is what allow.providers judges.
func TestOrgProvidersGoByAVertexBackendsBaseURL(t *testing.T) {
	conf := "[native]\nbackend = \"gcp\"\nmodel = \"claude-sonnet-5-5\"\n[backends.gcp]\napi_style = \"anthropic-vertex\"\nvertex_project = \"acme-prod-123\"\napi_key_helper = [\"/opt/bin/token\"]\n"
	for name, c := range map[string]struct {
		base string
		ok   bool
	}{
		"its location's host": {"", true},
		"another host":        {"base_url = \"https://evil.example\"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			m := modelsIn(t, conf+c.base)
			m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[allow]\nproviders = [\"vertex\"]\n")
			err := m.ModelAllowed("", "claude-sonnet-5-5")
			if (err == nil) != c.ok {
				t.Fatalf("ModelAllowed = %v, want allowed %v", err, c.ok)
			}
			if !c.ok {
				if _, _, err := m.Provider(event.SessionMeta{Model: "claude-sonnet-5-5"}); err == nil || !strings.Contains(err.Error(), "organization's policy") {
					t.Fatalf("Provider = %v", err)
				}
			}
		})
	}
}

// A mistake in the person's own config that the org refuses (here a model it
// doesn't allow, which stops every session) doesn't turn the sweep off or loosen the
// capture window: the org's ceiling is read from its policy alone.
func TestOrgRetentionHoldsThroughAUsersMistake(t *testing.T) {
	m := modelsIn(t, "[native]\nmodel = \"gpt-test\"\n[sessions]\nretention_days = 0\ncapture_retention_days = 30\n")
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[allow]\nmodels = [\"claude-*\"]\n[caps]\n\"sessions.retention_days\" = 20\n\"sessions.capture_retention_days\" = 2\n")
	if _, err := m.load(); err == nil {
		t.Fatal("the config should be refused for its model")
	}
	day := 24 * time.Hour
	if got := m.Retention(); got != 20*day {
		t.Errorf("Retention = %v, want the org's 20 days", got)
	}
	if got := m.CaptureRetention(); got != 2*day {
		t.Errorf("CaptureRetention = %v, want the org's 2 days", got)
	}
	// A config that can't be read at all still gets the ceiling.
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("[sessions\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.Retention(); got != 20*day {
		t.Errorf("unreadable config: Retention = %v, want 20 days", got)
	}
	if got := m.CaptureRetention(); got != 2*day {
		t.Errorf("unreadable config: CaptureRetention = %v, want 2 days", got)
	}
}

// A policy that stops being trusted keeps the sweep going at the last ceiling read,
// or, with none read, at omni's defaults: never off, never looser.
func TestOrgRetentionHoldsWhenThePolicyCantBeRead(t *testing.T) {
	day := 24 * time.Hour
	m := modelsIn(t, "[sessions]\nretention_days = 0\ncapture_retention_days = 30\n")
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[caps]\n\"sessions.retention_days\" = 20\n\"sessions.capture_retention_days\" = 2\n")
	if got := m.Retention(); got != 20*day {
		t.Fatalf("Retention = %v", got)
	}
	if err := os.WriteFile(filepath.Join(m.org.Dir, org.MDMFile), []byte("org = \"acme\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, capt := m.Retention(), m.CaptureRetention(); got != 20*day || capt != 2*day {
		t.Errorf("after the policy broke: %v, %v, want the last ceilings 20 and 2 days", got, capt)
	}

	// A device that has never had a policy has no ceiling yet: enrolling doesn't sweep
	// away what was there before the first policy came.
	fresh := modelsIn(t, "[sessions]\nretention_days = 0\ncapture_retention_days = 30\n")
	fresh.org = orgFiles(t, "org = \"acme\"\n")
	if got, capt := fresh.Retention(), fresh.CaptureRetention(); got != 0 || capt != 30*day {
		t.Errorf("never had a policy: %v, %v, want omni.conf's", got, capt)
	}
}

// forgetRetention is a daemon restart, as far as the ceilings it keeps in memory go.
func forgetRetention() {
	lastRetentionMu.Lock()
	clear(lastRetention)
	lastRetentionMu.Unlock()
}

// A restart with a policy that can't be read (here the daemon's user broke the
// version mark, which makes it so) keeps the ceilings last read, from the org cache;
// with those broken too it keeps to the strictest windows, never omni's defaults.
func TestOrgRetentionHoldsAcrossARestart(t *testing.T) {
	day := 24 * time.Hour
	m := modelsIn(t, "[sessions]\nretention_days = 0\ncapture_retention_days = 30\n")
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[caps]\n\"sessions.retention_days\" = 20\n\"sessions.capture_retention_days\" = 2\n")
	t.Cleanup(forgetRetention)
	if got := m.Retention(); got != 20*day {
		t.Fatalf("Retention = %v", got)
	}
	if err := os.WriteFile(filepath.Join(m.org.Cache, org.HighestFile), []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	forgetRetention()
	if st := org.Load(*m.org); st.Err == nil {
		t.Fatal("a broken version mark should make the policy unreadable")
	}
	if got, capt := m.Retention(), m.CaptureRetention(); got != 20*day || capt != 2*day {
		t.Errorf("after a restart: %v, %v, want the kept 20 and 2 days", got, capt)
	}

	for name, kept := range map[string]string{"broken": "x y\n", "looser than allowed": "40000 0\n", "gone": ""} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(m.org.Cache, RetentionFile)
			if kept == "" {
				_ = os.Remove(path)
			} else if err := os.WriteFile(path, []byte(kept), 0o600); err != nil {
				t.Fatal(err)
			}
			forgetRetention()
			if got, capt := m.Retention(), m.CaptureRetention(); got != day || capt != 0 {
				t.Errorf("%v, %v, want the strictest: a day, and captures at once", got, capt)
			}
		})
	}
}

// The hourly sweep goes by the org's ceiling though omni.conf says never, and it
// takes a wrapped agent's session whole, its recording with it.
func TestOrgRetentionSweepsAWrappedSession(t *testing.T) {
	m := modelsIn(t, "[sessions]\nretention_days = 0\n")
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[caps]\n\"sessions.retention_days\" = 20\n")
	d := newRetentionDaemonKeeping(t, m.Retention)
	d.session(t, event.SessionMeta{ID: "ses_wrapped", Kind: "claude"}, false, event.Item{ID: "itm_end", Body: event.Notice{Level: "info", Code: api.NoticeEnded, Text: "ended"}})
	rec := filepath.Join(d.root, "ses_wrapped", "exchanges.jsonl")
	if err := os.WriteFile(rec, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := d.srv.SweepSessions(ctx(t)); err != nil || len(got.Removed) != 0 {
		t.Fatalf("today: %+v %v", got, err)
	}
	d.clock.Store(time.Now().Add(21 * 24 * time.Hour).UnixMilli())
	d.fresh(t, "ses_new")
	got, err := d.srv.SweepSessions(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Removed) != 1 || !d.gone("ses_wrapped") {
		t.Fatalf("after 21 days: %+v, gone %v", got, d.gone("ses_wrapped"))
	}
}
