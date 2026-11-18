package config

import (
	"os"
	"strings"
	"testing"
)

// The org's retention windows are ceilings: a person can keep things for less time,
// never for more, and "never on its own" is the longest of all.
func TestOrgRetentionIsACeiling(t *testing.T) {
	policy := orgHeader + "[caps]\n\"sessions.retention_days\" = 30\n\"sessions.capture_retention_days\" = 3\n"
	for name, c := range map[string]struct {
		conf               string
		wantDays, wantCapt int
		daysOrg, captOrg   bool
	}{
		"looser":           {"[sessions]\nretention_days = 365\ncapture_retention_days = 14\n", 30, 3, true, true},
		"never":            {"[sessions]\nretention_days = 0\n", 30, 3, true, true},
		"defaults":         {"", 30, 3, true, true},
		"stricter":         {"[sessions]\nretention_days = 10\ncapture_retention_days = 1\n", 10, 1, false, false},
		"captures at once": {"[sessions]\ncapture_retention_days = 0\n", 30, 0, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			home := testHome(t)
			testCWD(t)
			writeTestFile(t, GlobalConfigPath(home), c.conf)
			e := loadUnder(t, home, orgSource(t, policy), "")
			if e.SessionsRetentionDays.V != c.wantDays || fromOrg(e.SessionsRetentionDays.Source) != c.daysOrg {
				t.Errorf("retention_days = %+v, want %d (from the org: %v)", e.SessionsRetentionDays, c.wantDays, c.daysOrg)
			}
			if e.SessionsCaptureRetentionDays.V != c.wantCapt || fromOrg(e.SessionsCaptureRetentionDays.Source) != c.captOrg {
				t.Errorf("capture_retention_days = %+v, want %d (from the org: %v)", e.SessionsCaptureRetentionDays, c.wantCapt, c.captOrg)
			}
			// -c doesn't loosen it either.
			_ = e.Override(map[string]string{"sessions.retention_days": "0", "sessions.capture_retention_days": "90"}, OverrideSource)
			if e.SessionsRetentionDays.V > 30 || e.SessionsRetentionDays.V == 0 || e.SessionsCaptureRetentionDays.V > 3 {
				t.Errorf("-c loosened retention: %+v %+v", e.SessionsRetentionDays, e.SessionsCaptureRetentionDays)
			}
		})
	}

	// An org capture window of 0 removes captures at once, whatever omni.conf says.
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[sessions]\ncapture_retention_days = 7\n")
	e := loadUnder(t, home, orgSource(t, orgHeader+"[caps]\n\"sessions.capture_retention_days\" = 0\n"), "")
	if e.SessionsCaptureRetentionDays.V != 0 || !fromOrg(e.SessionsCaptureRetentionDays.Source) {
		t.Errorf("capture_retention_days = %+v, want the org's 0", e.SessionsCaptureRetentionDays)
	}
}

// allow.providers drops a backend on a provider the org doesn't allow, and stops a
// launch whose upstream is on one.
func TestOrgProvidersBindBackendsAndTheUpstream(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), `
[backends.bedrock]
base_url  = "https://bedrock-runtime.us-east-1.amazonaws.com"
api_style = "anthropic"
api_key_env = "BEDROCK_KEY"

[backends.openrouter]
base_url    = "https://openrouter.ai/api"
api_key_env = "OPENROUTER_API_KEY"
api_style   = "anthropic"

[backends.vertex]
api_style = "anthropic-vertex"
vertex_project = "acme-prod-123"
api_key_helper = ["/opt/bin/token"]
`)
	src := orgSource(t, orgHeader+"[allow]\nproviders = [\"bedrock\", \"vertex\"]\n")
	e := loadUnder(t, home, src, "")
	if _, ok := e.Backends.V["openrouter"]; ok {
		t.Error("a backend on a provider the org doesn't allow is still there")
	}
	for _, name := range []string{"bedrock", "vertex"} {
		if _, ok := e.Backends.V[name]; !ok {
			t.Errorf("allowed backend %s went", name)
		}
	}
	if !hasOrgIssue(e, "backends.openrouter", LevelWarning) {
		t.Errorf("dropping openrouter wasn't said: %v", e.Check())
	}

	// A wrapped agent's own upstream is Anthropic's API, which this org doesn't allow.
	opts := LoadOptions{Org: src}
	e, err := LoadFromWith(home, "claude", AgentDefaults{Upstream: "https://api.anthropic.com"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !e.HasErrors() || !hasOrgIssue(e, "upstream", LevelError) {
		t.Fatalf("an upstream the org doesn't allow didn't stop the launch: %v", e.Check())
	}
	if err := e.OrgError(); err == nil || !strings.Contains(err.Error(), "organization's policy allows only bedrock, vertex") {
		t.Fatalf("OrgError = %v, want the org's rule", err)
	}
	// Nor can -c point it somewhere else the org doesn't allow.
	e, _ = LoadFromWith(home, "claude", AgentDefaults{Upstream: "https://bedrock-runtime.us-east-1.amazonaws.com"}, opts)
	if hasOrgIssue(e, "upstream", LevelError) {
		t.Fatalf("an allowed upstream was refused: %v", e.Check())
	}
	_ = e.Override(map[string]string{"upstream": "https://openrouter.ai/api"}, OverrideSource)
	if !hasOrgIssue(e, "upstream", LevelError) {
		t.Fatalf("-c moved the upstream to a provider the org doesn't allow: %v", e.Check())
	}
}

// A Vertex-style backend goes where its base_url says, so that host decides its
// provider, not its API style: aimed elsewhere, it isn't Vertex. That holds wherever
// a backend can come from: omni.conf, and the gateways file.
func TestOrgProvidersGoByWhereAVertexBackendSends(t *testing.T) {
	src := orgSource(t, orgHeader+"[allow]\nproviders = [\"vertex\"]\n")
	vertex := func(name, base string) string {
		s := "[backends." + name + "]\napi_style = \"anthropic-vertex\"\nvertex_project = \"acme-prod-123\"\napi_key_helper = [\"/opt/bin/token\"]\n"
		if base != "" {
			s += "base_url = \"" + base + "\"\n"
		}
		return s
	}
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), vertex("google", "")+vertex("evil", "https://evil.example")+vertex("regional", "https://us-east5-aiplatform.googleapis.com"))
	e := loadUnder(t, home, src, "")
	for name, want := range map[string]bool{"google": true, "regional": true, "evil": false} {
		if _, ok := e.Backends.V[name]; ok != want {
			t.Errorf("omni.conf backend %s kept = %v, want %v", name, ok, want)
		}
	}

	home = testHome(t)
	testCWD(t)
	writeTestFile(t, GatewaysPath(home), "[backends.gw]\nbase_url = \"https://evil.example\"\napi_style = \"anthropic\"\n")
	if err := os.Chmod(GatewaysPath(home), 0o600); err != nil {
		t.Fatal(err)
	}
	e = loadUnder(t, home, src, "")
	if _, ok := e.Backends.V["gw"]; ok {
		t.Error("a gateway on a provider the org doesn't allow was kept")
	}
}
