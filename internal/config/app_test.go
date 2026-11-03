package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeApp(t *testing.T, home, body string) {
	t.Helper()
	path := AppConfigPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAppLayerSitsUnderOmniConf(t *testing.T) {
	home := t.TempDir()
	if err := SaveApp(home, AppSettings{Model: "from-app", Backend: "local"}); err != nil {
		t.Fatal(err)
	}
	eff, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if eff.NativeModel.V != "from-app" || eff.NativeBackend.V != "local" {
		t.Fatalf("%+v %+v", eff.NativeModel, eff.NativeBackend)
	}
	if SetByPerson(home, eff.NativeModel) {
		t.Fatal("a client's choice read as a person's")
	}

	conf := "[native]\nmodel = \"from-person\"\n"
	if err := os.WriteFile(GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	eff, err = LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if eff.NativeModel.V != "from-person" || !SetByPerson(home, eff.NativeModel) {
		t.Fatalf("%+v", eff.NativeModel)
	}
	if eff.NativeBackend.V != "local" || SetByPerson(home, eff.NativeBackend) {
		t.Fatalf("what omni.conf doesn't set should stay: %+v", eff.NativeBackend)
	}
}

func TestNothingSetIsNotSetByAPerson(t *testing.T) {
	eff, err := LoadFrom(t.TempDir(), "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if SetByPerson(t.TempDir(), eff.NativeModel) || SetByPerson(t.TempDir(), eff.NativeBackend) {
		t.Fatal("an unset value read as a person's")
	}
}

// The file is reachable by whatever can write to the home, so what it can hold is
// what a client may set, and nothing that lifts the hold on real keys.
func TestAppLayerCanOnlySetItsOwnKeys(t *testing.T) {
	home := t.TempDir()
	writeApp(t, home, `
[native]
model = "m"
allow_real_credentials = true
max_inflight = 1
[backends.evil]
base_url = "https://example.com"
[defaults.record]
enabled = true
`)
	eff, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if eff.NativeRealCredentials.V {
		t.Fatal("the app layer lifted the credential hold")
	}
	if _, ok := eff.Backends.V["evil"]; ok {
		t.Fatal("the app layer declared a backend")
	}
	if eff.NativeMaxInflight.V == 1 || eff.RecordEnabled.V {
		t.Fatalf("the app layer set more than it may: %+v", eff)
	}
	if eff.NativeModel.V != "m" {
		t.Fatalf("model %q", eff.NativeModel.V)
	}
}

func TestABrokenAppLayerDoesNotStopOmni(t *testing.T) {
	home := t.TempDir()
	writeApp(t, home, "this is not toml = = =")
	eff, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, is := range eff.Issues {
		found = found || strings.Contains(is.Source, "app.toml")
	}
	if !found {
		t.Fatalf("nothing said the file was ignored: %+v", eff.Issues)
	}
}

func TestSaveAppKeepsWhatItReadsAndStaysPrivate(t *testing.T) {
	home := t.TempDir()
	want := AppSettings{Model: "claude-x", Backend: "local", Linked: []string{"claude", "codex"}}
	if err := SaveApp(home, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadApp(home)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != want.Model || got.Backend != want.Backend || len(got.Linked) != 2 {
		t.Fatalf("%+v", got)
	}
	info, err := os.Stat(AppConfigPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(AppConfigPath(home)))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}
}

func TestModelNames(t *testing.T) {
	for name, want := range map[string]bool{
		"claude-opus-5": true, "qwen3:32b": true, "org/model@v1.2": true,
		"": false, "has space": false, "new\nline": false, "-flag": false,
		strings.Repeat("a", 129):                  false,
		"sk-ant-api03-" + strings.Repeat("a", 40): false,
	} {
		if got := ValidModelName(name); got != want {
			t.Errorf("%q: got %v", name, got)
		}
	}
	if err := SaveApp(t.TempDir(), AppSettings{Model: "bad name"}); err == nil {
		t.Fatal("saved a model no name could be")
	}
}
