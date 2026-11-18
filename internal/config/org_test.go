package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/policy/org"
)

// orgSource is an org directory for a test, with policy.toml holding text if it
// isn't empty.
func orgSource(t *testing.T, text string) *org.Source {
	t.Helper()
	root := t.TempDir()
	src := org.ForTests(filepath.Join(root, "org"), filepath.Join(root, "cache"), root)
	if err := os.Mkdir(src.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if text != "" {
		if err := os.WriteFile(filepath.Join(src.Dir, org.MDMFile), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &src
}

const orgHeader = "org = \"acme\"\nversion = 7\n"

// loadUnder loads home's config for native sessions, with a project's settings and
// cwd's .omni.conf, under src.
func loadUnder(t *testing.T, home string, src *org.Source, project string) *Effective {
	t.Helper()
	opts := LoadOptions{Org: src}
	if project != "" {
		opts.Project = &ProjectLayer{ID: "prj_1", Name: "app", Settings: project}
	}
	e, err := LoadFromWith(home, NativeAgentName, AgentDefaults{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func fromOrg(v string) bool { return strings.HasPrefix(v, OrgSourcePrefix) }

// A switch the org sets is its value, whatever omni.conf, a project, the environment
// or -c say.
func TestOrgSwitchesBeatEveryLayer(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[sandbox]\nnetwork = true\n[native]\nmcp_script = true\nallow_real_credentials = true\n")
	t.Setenv("OMNI_REDACT", "false")
	src := orgSource(t, orgHeader+`[set]
bridge = false
"sandbox.network" = false
redact = true
"native.mcp_script" = false
"native.real_credentials" = false
`)
	e := loadUnder(t, home, src, "bridge = true\n[sandbox]\nnetwork = true\n")
	check := func(when string) {
		t.Helper()
		for name, v := range map[string]Value[bool]{
			"bridge": e.Bridge, "sandbox.network": e.SandboxNetwork, "native.mcp_script": e.NativeMCPScript,
			"native.real_credentials": e.NativeRealCredentials,
		} {
			if v.V || !fromOrg(v.Source) {
				t.Errorf("%s: %s = %+v, want false from the org", when, name, v)
			}
		}
		if !e.Redact.V || !fromOrg(e.Redact.Source) {
			t.Errorf("%s: redact = %+v, want true from the org", when, e.Redact)
		}
	}
	check("load")
	if err := e.Override(map[string]string{"sandbox.network": "true"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	check("-c")
}

// A cap is an upper limit: a layer above it is brought down, none set gets it, and a
// lower one stays, as tightening is anyone's to do.
func TestOrgCapsBeatEveryLayer(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[budget]\nday_max_dollars = 500\nsession_max_tokens = 1000\n[native]\nmax_depth = 9\nmax_steps = 400\n")
	src := orgSource(t, orgHeader+`[caps]
"budget.day_max_dollars" = 50
"budget.session_max_tokens" = 20000
"budget.wake_day_max_wakes" = 10
"native.max_depth" = 0
"native.max_steps" = 100
"native.tree_max_tasks" = 4
`)
	e := loadUnder(t, home, src, "[native]\nmax_steps = 1000\ntree_max_tasks = 2\n")
	if e.BudgetDayDollars.V != 50 || !fromOrg(e.BudgetDayDollars.Source) {
		t.Errorf("day_max_dollars = %+v, want 50 from the org", e.BudgetDayDollars)
	}
	if e.BudgetSessionTokens.V != 1000 || fromOrg(e.BudgetSessionTokens.Source) {
		t.Errorf("session_max_tokens = %+v, want omni.conf's lower 1000", e.BudgetSessionTokens)
	}
	if e.BudgetWakeDayWakes.V != 10 {
		t.Errorf("wake_day_max_wakes = %+v, want the org's 10 where nobody set one", e.BudgetWakeDayWakes)
	}
	if e.NativeMaxDepth.V != 0 || !fromOrg(e.NativeMaxDepth.Source) {
		t.Errorf("max_depth = %+v, want the org's 0", e.NativeMaxDepth)
	}
	if e.NativeMaxSteps.V != 100 {
		t.Errorf("max_steps = %+v, want 100 over the project's 1000", e.NativeMaxSteps)
	}
	if e.NativeTreeMaxTasks.V != 2 {
		t.Errorf("tree_max_tasks = %+v, want the project's lower 2", e.NativeTreeMaxTasks)
	}
	if err := e.Override(map[string]string{"budget.day_max_dollars": "0", "native.max_steps": "5000", "native.max_depth": "3"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	if e.BudgetDayDollars.V != 50 || e.NativeMaxSteps.V != 100 || e.NativeMaxDepth.V != 0 {
		t.Errorf("-c loosened a cap: %v %v %v", e.BudgetDayDollars, e.NativeMaxSteps, e.NativeMaxDepth)
	}
}

// An allow-list keeps only what it matches, so no layer can widen it.
func TestOrgAllowListsCantBeWidened(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), `
[sandbox.env]
inherit = ["PATH", "LANG", "AWS_PROFILE"]

[backends.bedrock]
base_url  = "https://bedrock-runtime.us-east-1.amazonaws.com"
api_style = "anthropic"
api_key_env = "BEDROCK_KEY"

[backends.openrouter]
base_url    = "https://openrouter.ai/api"
api_key_env = "OPENROUTER_API_KEY"
api_style   = "anthropic"

[native]
model = "claude-opus-5"
`)
	src := orgSource(t, orgHeader+`[allow]
"sandbox.env.inherit" = ["PATH", "LANG"]
"sandbox.writable" = ["/work/build/**"]
hosts = ["*.amazonaws.com"]
models = ["claude-*"]
`)
	e := loadUnder(t, home, src, "[sandbox]\nwritable = [\"/work/build/out\", \"/\"]\n[sandbox.env]\ninherit = [\"PATH\", \"GITHUB_SHA\"]\n")
	if got := e.SandboxInherit.V; !slices.Equal(got, []string{"PATH"}) || !fromOrg(e.SandboxInherit.Source) {
		t.Errorf("inherit = %+v, want only PATH", e.SandboxInherit)
	}
	if got := e.SandboxWritable.V; !slices.Equal(got, []string{"/work/build/out"}) {
		t.Errorf("writable = %v, want only /work/build/out", got)
	}
	if _, ok := e.Backends.V["openrouter"]; ok {
		t.Error("a backend on a host the org doesn't allow is still there")
	}
	if _, ok := e.Backends.V["bedrock"]; !ok {
		t.Error("an allowed backend went")
	}
	if e.HasErrors() {
		t.Fatalf("an allowed model is an error: %v", e.Check())
	}

	// A project that names a model the org doesn't allow can't run it.
	e = loadUnder(t, home, src, "[native]\nmodel = \"gpt-6\"\n")
	if !hasOrgIssue(e, "native.model", LevelError) {
		t.Fatalf("no error for a model the org doesn't allow: %v", e.Check())
	}
	// Nor can -c.
	e = loadUnder(t, home, src, "")
	_ = e.Override(map[string]string{"native.subagent_model": "gpt-6"}, OverrideSource)
	if !hasOrgIssue(e, "native.subagent_model", LevelError) {
		t.Fatalf("no error for -c naming a model the org doesn't allow: %v", e.Check())
	}
	// Nor -c's own list.
	e = loadUnder(t, home, src, "")
	if err := e.Override(map[string]string{"sandbox.env.inherit": "PATH,EDITOR"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(e.SandboxInherit.V, "EDITOR") {
		t.Errorf("-c widened inherit: %v", e.SandboxInherit.V)
	}
}

// A required entry is there whatever a layer leaves out.
func TestOrgRequiredEntriesCantBeDropped(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[sandbox.env]\nexclude = [\"*_SECRET\"]\n")
	src := orgSource(t, orgHeader+"[require]\n\"sandbox.env.exclude\" = [\"*_TOKEN\"]\nread_only = [\"secrets/**\"]\n")
	e := loadUnder(t, home, src, "read_only = []\n[sandbox.env]\nexclude = []\n")
	if !slices.Contains(e.SandboxExclude.V, "*_TOKEN") {
		t.Errorf("exclude = %v", e.SandboxExclude.V)
	}
	if !slices.Contains(e.ProjectReadOnly.V, "secrets/**") {
		t.Errorf("read_only = %v", e.ProjectReadOnly.V)
	}
}

func TestOrgPolicyVersionIsShown(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	e := loadUnder(t, home, orgSource(t, orgHeader), "")
	out := e.Show()
	if !strings.Contains(out, "org.policy") || !strings.Contains(out, "acme v7 (mdm)") {
		t.Fatalf("show doesn't give the org policy's version:\n%s", out)
	}

	// Signed and delivered, it says so, with when it expires.
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	src := orgSource(t, "")
	if err := os.WriteFile(filepath.Join(src.Dir, org.KeysFile), []byte(org.FormatKey(key.Public().(ed25519.PublicKey))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := org.Install(*src, org.Sign(key, []byte("org = \"acme\"\nversion = 12\nexpires = 2099-01-01T00:00:00Z\naudience = [\"*\"]\n"))); err != nil {
		t.Fatal(err)
	}
	out = loadUnder(t, home, src, "").Show()
	if !strings.Contains(out, "acme v12 (relay), expires 2099-01-01T00:00:00Z") {
		t.Fatalf("show:\n%s", out)
	}

	// No org, no row.
	if out := loadUnder(t, home, &org.Source{}, "").Show(); strings.Contains(out, "org.policy") {
		t.Fatalf("an org row with no org:\n%s", out)
	}
}

// An enrolled device whose policy can't be trusted can't launch anything, and says why.
func TestOrgPolicyThatCantBeTrustedStopsALaunch(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	for name, text := range map[string]string{
		"none":      "",
		"malformed": "org = \"acme\"\n",
		"unknown":   orgHeader + "[set]\n\"sandbox.off\" = true\n",
	} {
		t.Run(name, func(t *testing.T) {
			e := loadUnder(t, home, orgSource(t, text), "")
			if !e.HasErrors() || !hasOrgIssue(e, "org", LevelError) {
				t.Fatalf("no error: %v", e.Check())
			}
			if e.OrgPolicy().Policy != nil {
				t.Fatal("a policy came back")
			}
			if out := e.Show(); !strings.Contains(out, "none it can trust") {
				t.Fatalf("show:\n%s", out)
			}
		})
	}
}

func hasOrgIssue(e *Effective, path string, level Level) bool {
	return slices.ContainsFunc(e.allIssues(), func(is Issue) bool { return is.Path == path && is.Level == level })
}
