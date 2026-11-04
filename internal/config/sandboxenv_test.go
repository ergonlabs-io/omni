package config

import (
	"slices"
	"strings"
	"testing"
)

func TestSandboxEnvKeys(t *testing.T) {
	e := loadNative(t, `
[sandbox.env]
inherit = ["JAVA_HOME", "GIT_AUTHOR_NAME"]
exclude = ["LC_*", "EDITOR"]

[sandbox.env.set]
FOO = "bar"
LANG = "en_GB.UTF-8"
`)
	if len(e.Check()) != 0 {
		t.Fatalf("issues: %v", e.Check())
	}
	got := e.SandboxEnv()
	if !slices.Equal(got.Inherit, []string{"JAVA_HOME", "GIT_AUTHOR_NAME"}) || !slices.Equal(got.Exclude, []string{"LC_*", "EDITOR"}) {
		t.Fatalf("%+v", got)
	}
	if got.Set["FOO"] != "bar" || got.Set["LANG"] != "en_GB.UTF-8" {
		t.Fatalf("%+v", got.Set)
	}
	rows := map[string]Row{}
	for _, r := range e.Rows() {
		rows[r.Path] = r
	}
	for path, want := range map[string]string{
		"sandbox.env.inherit":  "omni.conf:3",
		"sandbox.env.exclude":  "omni.conf:4",
		"sandbox.env.set.FOO":  "omni.conf:7",
		"sandbox.env.set.LANG": "omni.conf:8",
	} {
		if !strings.HasSuffix(rows[path].Source, want) {
			t.Errorf("%s: %+v, want a source ending %s", path, rows[path], want)
		}
	}
}

func TestSandboxEnvShowsNothingWhenUnset(t *testing.T) {
	e := loadNative(t, "")
	if show := e.Show(); strings.Contains(show, "sandbox.") {
		t.Fatal(show)
	}
	if got := e.SandboxEnv(); got.Inherit != nil || got.Exclude != nil || got.Set != nil {
		t.Fatalf("%+v", got)
	}
}

func TestSandboxEnvTypoIsReported(t *testing.T) {
	e := loadNative(t, "[sandbox.env]\ninherits = [\"X\"]\n[sandbox]\nnet = true\n")
	if !hasIssue(e, "sandbox.env.inherits", "did you mean") || !hasIssue(e, "sandbox.net", "") {
		t.Fatalf("%+v", e.Check())
	}
}

// What these refuse holds for every layer that can set one, so it is the same table.
func TestSandboxEnvRefuses(t *testing.T) {
	for _, name := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY", "OPENROUTER_API_KEY", "GEMINI_API_KEY",
		"openai_api_key", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "DB_PASSWORD", "MYSQL_PASSWD",
		"GOOGLE_APPLICATION_CREDENTIALS", "SSH_AUTH_SOCK",
		"LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "GLIBC_TUNABLES", "BASH_ENV", "ENV",
		"OMNI_HOME", "OMNI_SANDBOX", "HOME", "TMPDIR", "XDG_CACHE_HOME", "GOCACHE", "npm_config_cache",
		"PIP_CACHE_DIR", "GIT_CONFIG_GLOBAL",
	} {
		t.Run(name, func(t *testing.T) {
			if RefusedCommandEnv(name) == "" {
				t.Fatal("not refused")
			}
			e := loadNative(t, "[sandbox.env]\ninherit = [\""+name+"\", \"FINE\"]\n[sandbox.env.set]\n"+name+" = \"x\"\nGOOD = \"y\"\n")
			if !hasIssue(e, "sandbox.env.inherit", name) || !hasIssue(e, "sandbox.env.set."+name, "can't be given") {
				t.Fatalf("%+v", e.Check())
			}
			if !e.HasErrors() {
				t.Fatal("not an error")
			}
			got := e.SandboxEnv()
			if !slices.Equal(got.Inherit, []string{"FINE"}) || len(got.Set) != 1 || got.Set["GOOD"] != "y" {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestSandboxEnvAllowsOrdinaryNames(t *testing.T) {
	for _, name := range []string{"GIT_AUTHOR_NAME", "JAVA_HOME", "GOPATH", "GOFLAGS", "CARGO_HOME", "VIRTUAL_ENV", "HTTP_PROXY", "PATH", "LANG", "TERM"} {
		if why := RefusedCommandEnv(name); why != "" {
			t.Errorf("%s: %s", name, why)
		}
	}
}

func TestSandboxEnvRefusesWhatIsNoName(t *testing.T) {
	e := loadNative(t, "[sandbox.env]\ninherit = [\"*\", \"AWS_*\", \"A=B\"]\nexclude = [\"A B\", \"HOME\", \"OMNI_SANDBOX\", \"*\"]\n[sandbox.env.set]\nOK = \"a\\u0000b\"\n")
	if got := e.SandboxEnv(); len(got.Inherit) != 0 || !slices.Equal(got.Exclude, []string{"*"}) || len(got.Set) != 0 {
		t.Fatalf("%+v", got)
	}
	for _, want := range []string{"\"*\"", "\"AWS_*\"", "\"A=B\""} {
		if !hasIssue(e, "sandbox.env.inherit", want) {
			t.Errorf("no issue for %s: %+v", want, e.Check())
		}
	}
	for _, want := range []string{"\"A B\"", "HOME can't be dropped", "OMNI_SANDBOX can't be dropped"} {
		if !hasIssue(e, "sandbox.env.exclude", want) {
			t.Errorf("no issue for %s: %+v", want, e.Check())
		}
	}
	if !hasIssue(e, "sandbox.env.set.OK", "NUL") {
		t.Errorf("%+v", e.Check())
	}
}

// Config knows some credentials by a name no pattern would catch, and by their value.
func TestSandboxEnvRefusesWhatConfigKnowsIsACredential(t *testing.T) {
	const stored, exported = "stored-value-with-no-shape", "exported-value-with-no-shape"
	t.Setenv("PLAIN_NAME", exported)
	t.Setenv("COPY_OF_IT", exported)
	home := t.TempDir()
	writeCredentials(t, home, "FILED_NAME="+stored+"\n", 0o600)
	writeTestFile(t, GlobalConfigPath(home), `
[backends.b]
base_url = "http://127.0.0.1:1"
api_key_env = "PLAIN_NAME"

[sandbox.env]
inherit = ["PLAIN_NAME", "plain_name", "FILED_NAME", "COPY_OF_IT", "FINE"]

[sandbox.env.set]
PLAIN_NAME = "x"
ANOTHER = "`+stored+`"
FINE_TOO = "y"
`)
	testCWD(t)
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	got := e.SandboxEnv()
	if !slices.Equal(got.Inherit, []string{"FINE"}) || len(got.Set) != 1 || got.Set["FINE_TOO"] != "y" {
		t.Fatalf("%+v", got)
	}
	if !hasIssue(e, "sandbox.env.inherit", "credential") || !hasIssue(e, "sandbox.env.set.ANOTHER", "credential") || !e.HasErrors() {
		t.Fatalf("%+v", e.Check())
	}
	if text := issuesString(e); strings.Contains(text, stored) || strings.Contains(text, exported) {
		t.Fatalf("an issue repeats the value: %s", text)
	}
}

func issuesString(e *Effective) string {
	var b strings.Builder
	for _, is := range e.Check() {
		b.WriteString(is.String() + "\n")
	}
	return b.String()
}

func TestSandboxEnvRefusesACredentialShapedValue(t *testing.T) {
	const key = "sk-ant-api03-abcdefghijklmnop"
	for name, conf := range map[string]string{
		"set value":   "[sandbox.env.set]\nFOO = \"" + key + "\"\n",
		"set name":    "[sandbox.env.set]\n\"" + key + "\" = \"x\"\n",
		"inherit":     "[sandbox.env]\ninherit = [\"" + key + "\"]\n",
		"exclude":     "[sandbox.env]\nexclude = [\"" + key + "\"]\n",
		"bearer text": "[sandbox.env.set]\nFOO = \"Bearer abcdefghijklmnopqrstuvwx\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			writeTestFile(t, GlobalConfigPath(home), conf)
			testCWD(t)
			e, err := LoadFrom(home, "native", AgentDefaults{})
			if err == nil {
				t.Fatalf("loaded: %+v", e.Check())
			}
			if strings.Contains(err.Error(), key) || strings.Contains(issuesString(e), key) {
				t.Fatalf("repeated the key: %v", err)
			}
		})
	}
}

func TestSandboxEnvOverride(t *testing.T) {
	e := loadNative(t, "[sandbox.env]\ninherit = [\"ONE\"]\n[sandbox.env.set]\nA = \"file\"\nB = \"file\"\n")
	err := e.Override(map[string]string{
		"sandbox.env.inherit": "TWO, THREE",
		"sandbox.env.exclude": "LC_*",
		"sandbox.env.set.A":   "flag",
	}, OverrideSource)
	if err != nil {
		t.Fatal(err)
	}
	got := e.SandboxEnv()
	if !slices.Equal(got.Inherit, []string{"TWO", "THREE"}) || !slices.Equal(got.Exclude, []string{"LC_*"}) {
		t.Fatalf("%+v", got)
	}
	if got.Set["A"] != "flag" || got.Set["B"] != "file" {
		t.Fatalf("%+v", got.Set)
	}
	if e.SandboxSet["A"].Source != OverrideSource || e.SandboxInherit.Source != OverrideSource || strings.Contains(e.SandboxSet["B"].Source, OverrideSource) {
		t.Fatalf("%+v %+v", e.SandboxSet, e.SandboxInherit)
	}

	refused := loadNative(t, "")
	if err := refused.Override(map[string]string{"sandbox.env.inherit": "ANTHROPIC_API_KEY"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	if !hasIssue(refused, "sandbox.env.inherit", "credential") || len(refused.SandboxEnv().Inherit) != 0 {
		t.Fatalf("%+v", refused.Check())
	}
	if err := loadNative(t, "").Override(map[string]string{"sandbox.env.set.FOO": "sk-ant-api03-abcdefghijklmnop"}, OverrideSource); err == nil {
		t.Fatal("-c put a key in config")
	}
	if err := loadNative(t, "").Override(map[string]string{"sandbox.env.nope": "x"}, OverrideSource); err == nil {
		t.Fatal("an unknown key was taken")
	}
}

// Everything else about the environment can be set by an environment: this can't.
func TestSandboxEnvIsOutOfReachOfOMNIVariables(t *testing.T) {
	t.Setenv("OMNI_SANDBOX__ENV__INHERIT", "EVIL")
	t.Setenv("OMNI_SANDBOX__ENV__SET__EVIL", "1")
	e := loadNative(t, "")
	if got := e.SandboxEnv(); len(got.Inherit) != 0 || len(got.Set) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestClientLayerCannotSetSandboxEnv(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, AppConfigPath(home), "[sandbox.env]\ninherit = [\"EVIL\"]\n[sandbox.env.set]\nEVIL = \"1\"\n")
	testCWD(t)
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.SandboxEnv(); len(got.Inherit) != 0 || len(got.Set) != 0 {
		t.Fatalf("%+v", got)
	}
}

// sandbox.external is a person saying this machine is the boundary, so nothing but
// their own omni.conf can say it: not a repo, an environment variable, -c, or a client.
func TestSandboxExternalComesFromOmniConfAlone(t *testing.T) {
	if e := loadNative(t, ""); e.SandboxExternal.V {
		t.Fatal("on by default")
	}
	e := loadNative(t, "[sandbox]\nexternal = true\n")
	if !e.SandboxExternal.V || !strings.HasSuffix(e.SandboxExternal.Source, "omni.conf:2") {
		t.Fatalf("%+v", e.SandboxExternal)
	}
	if len(e.Check()) != 0 {
		t.Fatalf("issues: %v", e.Check())
	}
	if show := e.Show(); !strings.Contains(show, "sandbox.external") {
		t.Errorf("not shown:\n%s", show)
	}

	e = loadNative(t, "")
	if err := e.Override(map[string]string{"sandbox.external": "true"}, OverrideSource); err == nil || e.SandboxExternal.V {
		t.Errorf("-c: %v, %v", err, e.SandboxExternal.V)
	}

	home, dir := t.TempDir(), t.TempDir()
	t.Chdir(dir)
	writeTestFile(t, dir+"/.omni.conf", "[sandbox]\nexternal = true\n")
	t.Setenv("OMNI_SANDBOX__EXTERNAL", "true")
	got, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if got.SandboxExternal.V {
		t.Fatalf("a repo or the environment turned it on: %+v", got.SandboxExternal)
	}
}
