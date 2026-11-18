package org

import (
	"slices"
	"strings"
	"testing"
)

// The data controls are checked as strictly as the rest of a policy: anything omni
// can't hold makes the whole policy untrusted.
func TestDataControlsAreValidated(t *testing.T) {
	for name, c := range map[string]struct{ text, want string }{
		"unknown provider":             {"[allow]\nproviders = [\"bedrok\"]\n", "not a provider omni knows"},
		"a provider glob":              {"[allow]\nproviders = [\"*\"]\n", "not a provider omni knows"},
		"a provider in upper case":     {"[allow]\nproviders = [\"Bedrock\"]\n", "not a provider omni knows"},
		"unknown key in redact":        {"[redact]\npaths = [\"secrets/**\"]\nfiles = [\"x\"]\n", "redact.files"},
		"redact as a list":             {"redact = [\"secrets/**\"]\n", "redact"},
		"a bad glob":                   {"[redact]\npaths = [\"secrets/[a\"]\n", "syntax error"},
		"a bad glob in a folder":       {"[redact]\npaths = [\"/srv/[/**\"]\n", "redact.paths"},
		"a path out of its folder":     {"[redact]\npaths = [\"../secrets/**\"]\n", "no .."},
		"an unclean path":              {"[redact]\npaths = [\"/srv/../etc/**\"]\n", "clean"},
		"an unclean relative path":     {"[redact]\npaths = [\"a//b\"]\n", "clean"},
		"an empty path":                {"[redact]\npaths = [\"\"]\n", "empty"},
		"a padded path":                {"[redact]\npaths = [\" secrets/**\"]\n", "padded"},
		"a home":                       {"[redact]\npaths = [\"~/secrets/**\"]\n", "nobody's home"},
		"the root":                     {"[redact]\npaths = [\"/\"]\n", "clean path pattern"},
		"a path that isn't text":       {"[redact]\npaths = [3]\n", "redact"},
		"negative retention":           {"[caps]\n\"sessions.retention_days\" = -1\n", "below 0"},
		"fractional retention":         {"[caps]\n\"sessions.retention_days\" = 1.5\n", "whole number"},
		"zero retention":               {"[caps]\n\"sessions.retention_days\" = 0\n", "above 0"},
		"retention too long":           {"[caps]\n\"sessions.retention_days\" = 36501\n", "above 36500"},
		"retention inf":                {"[caps]\n\"sessions.retention_days\" = inf\n", "a number"},
		"capture nan":                  {"[caps]\n\"sessions.capture_retention_days\" = nan\n", "a number"},
		"a huge count":                 {"[caps]\n\"native.max_steps\" = 1e30\n", "above"},
		"a dollar inf":                 {"[caps]\n\"budget.day_max_dollars\" = inf\n", "a number"},
		"retention as text":            {"[caps]\n\"sessions.retention_days\" = \"30\"\n", "caps"},
		"negative capture":             {"[caps]\n\"sessions.capture_retention_days\" = -2\n", "below 0"},
		"fractional capture":           {"[caps]\n\"sessions.capture_retention_days\" = 0.5\n", "whole number"},
		"an unknown retention":         {"[caps]\n\"sessions.audit_retention_days\" = 3\n", "not something"},
		"a retention table":            {"[retention]\nsessions = 30\n", "retention"},
		"providers in the wrong table": {"[require]\nproviders = [\"bedrock\"]\n", "require.providers"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.mdm("org = \"acme\"\nversion = 1\n" + c.text)
			wantErr(t, Load(f.src), c.want)
		})
	}

	f := newFixture(t)
	f.mdm(`org = "acme"
version = 1
[allow]
providers = ["bedrock", "local"]
[redact]
paths = ["secrets/**", "/srv/keys/**", "**/*.pem"]
[caps]
"sessions.retention_days" = 30
"sessions.capture_retention_days" = 0
`)
	p := wantPolicy(t, Load(f.src), ViaMDM, 1)
	if !slices.Equal(p.Allow["providers"], []string{"bedrock", "local"}) || len(p.RedactPaths) != 3 ||
		p.Caps["sessions.retention_days"] != 30 || p.Caps["sessions.capture_retention_days"] != 0 {
		t.Fatalf("policy %+v", p)
	}
}

func TestProviderOf(t *testing.T) {
	for base, want := range map[string]string{
		"https://api.anthropic.com":                               ProviderAnthropic,
		"https://API.Anthropic.com.":                              ProviderAnthropic,
		"https://api.openai.com/v1":                               ProviderOpenAI,
		"https://chatgpt.com/backend-api/codex":                   ProviderOpenAI,
		"https://bedrock-runtime.us-east-1.amazonaws.com":         ProviderBedrock,
		"https://bedrock-mantle.eu-west-1.api.aws/v1":             ProviderBedrock,
		"https://s3.amazonaws.com":                                ProviderOther,
		"https://aiplatform.googleapis.com":                       ProviderVertex,
		"https://us-east5-aiplatform.googleapis.com":              ProviderVertex,
		"https://aiplatform.eu.rep.googleapis.com":                ProviderVertex,
		"https://generativelanguage.googleapis.com":               ProviderGemini,
		"https://acme.openai.azure.com/openai":                    ProviderAzure,
		"https://acme.services.ai.azure.com":                      ProviderAzure,
		"https://openrouter.ai/api":                               ProviderOpenRouter,
		"http://localhost:11434":                                  ProviderLocal,
		"http://127.0.0.2:8080":                                   ProviderLocal,
		"http://[::1]:8080":                                       ProviderLocal,
		"https://llm.acme.internal":                               ProviderOther,
		"https://api.anthropic.com.evil.example":                  ProviderOther,
		"https://bedrock-runtime.us-east-1.amazonaws.com.evil.io": ProviderOther,
		"":          ProviderOther,
		"not a url": ProviderOther,
	} {
		if got := ProviderOf(base); got != want {
			t.Errorf("%q: %s, want %s", base, got, want)
		}
	}
	p := &Policy{Allow: map[string][]string{"providers": {"bedrock"}}}
	why := p.ProviderRefusal("https://api.anthropic.com")
	if !strings.Contains(why, "organization's policy") || !strings.Contains(why, "bedrock") || !strings.Contains(why, "anthropic") {
		t.Fatalf("refusal %q doesn't say it's the org's rule, what it allows and what this is", why)
	}
	if why := p.ProviderRefusal("https://bedrock-runtime.us-east-1.amazonaws.com"); why != "" {
		t.Fatalf("an allowed provider: %q", why)
	}
	var none *Policy
	if none.ProviderRefusal("https://anywhere.example") != "" || (&Policy{}).ProviderRefusal("https://x") != "" {
		t.Fatal("no list refused something")
	}
}

func TestRedacted(t *testing.T) {
	p := &Policy{RedactPaths: []string{"secrets/**", "/srv/keys/**", "**/*.pem", "config/prod.env"}}
	for path, want := range map[string]bool{
		"secrets/a":                 true,
		"secrets":                   true,
		"app/secrets/db.yaml":       true,
		"/work/app/secrets/db.yaml": true,
		"/work/app/Secrets/db.yaml": true, // case doesn't spell around it
		"/work/app/a/../secrets/x":  true, // .. doesn't either
		"../secrets/x":              true,
		"/work/app/secretsx/a":      false,
		"/srv/keys":                 true,
		"/srv/keys/a/b":             true,
		"/SRV/Keys/a":               true,
		"srv/keys/a":                false, // absolute patterns hold absolute paths
		"/srv/keysx":                false,
		"/x/server.pem":             true,
		"server.PEM":                true,
		"/x/server.pem.txt":         false,
		"/work/config/prod.env":     true,
		"/work/config/prod.env.bak": false,
		"/work/app/README.md":       false,
		"":                          false,
	} {
		if got := p.Redacted(path); got != want {
			t.Errorf("%q: got %v, want %v", path, got, want)
		}
	}
	// A name in NFD (as a Mac's file system can give it) matches one written in NFC.
	accents := &Policy{RedactPaths: []string{"/work/caf\u00e9/**"}}
	if !accents.Redacted("/work/cafe\u0301/x") {
		t.Error("an NFD spelling got round an NFC pattern")
	}
	accents = &Policy{RedactPaths: []string{"/work/cafe\u0301/**"}}
	if !accents.Redacted("/work/caf\u00e9/x") {
		t.Error("an NFC spelling got round an NFD pattern")
	}
	var none *Policy
	if none.Redacted("/secrets/x") || (&Policy{}).Redacted("secrets/x") {
		t.Fatal("no patterns redacted something")
	}
}

func TestRedactText(t *testing.T) {
	p := &Policy{RedactPaths: []string{"secrets/**", "**/*.pem"}}
	for in, want := range map[string]string{
		"see secrets/db.yaml for it":         "see " + RedactedMarker + " for it",
		"at /work/app/secrets/db.yaml:12.":   "at " + RedactedMarker + ":12.",
		`{"path":"secrets/x"}`:               `{"path":"` + RedactedMarker + `"}`,
		"the server.pem file":                "the " + RedactedMarker + " file",
		"keep your secrets safe.":            "keep your secrets safe.", // a bare word is left alone
		"nothing here, src/main.go is fine.": "nothing here, src/main.go is fine.",
	} {
		got, n := p.RedactText(in)
		if got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
		if (n > 0) != (got != in) {
			t.Errorf("%q: counted %d", in, n)
		}
	}
	// What it leaves in is never taken out again.
	once, _ := p.RedactText("secrets/a")
	if twice, n := p.RedactText(once); twice != once || n != 0 {
		t.Fatalf("again: %q, %d", twice, n)
	}
}
