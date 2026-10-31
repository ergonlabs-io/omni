package config

import (
	"slices"
	"strings"
	"testing"
)

func loadNative(t *testing.T, conf string) *Effective {
	t.Helper()
	home := t.TempDir()
	writeTestFile(t, GlobalConfigPath(home), conf)
	e, err := LoadFrom(home, "native")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func hasIssue(e *Effective, path, text string) bool {
	return slices.ContainsFunc(e.Check(), func(i Issue) bool {
		return i.Path == path && strings.Contains(i.Message, text)
	})
}

func TestNativeKeys(t *testing.T) {
	e := loadNative(t, `
[native]
model = "claude-sonnet-5"
backend = "local"

[backends.local]
base_url = "http://127.0.0.1:11434"
api_style = "openai"
`)
	if e.NativeModel.V != "claude-sonnet-5" || e.NativeBackend.V != "local" {
		t.Fatalf("%q %q", e.NativeModel.V, e.NativeBackend.V)
	}
	if !strings.Contains(e.NativeModel.Source, "omni.conf") {
		t.Errorf("source %q", e.NativeModel.Source)
	}
	show := e.Show()
	for _, want := range []string{"native.model", "native.backend"} {
		if !strings.Contains(show, want) {
			t.Errorf("no %s in:\n%s", want, show)
		}
	}
}

func TestRealCredentialsAreOffUnlessSet(t *testing.T) {
	if e := loadNative(t, ""); e.NativeRealCredentials.V {
		t.Fatal("on by default")
	}
	e := loadNative(t, "[native]\nallow_real_credentials = true\n")
	if !e.NativeRealCredentials.V || !strings.Contains(e.NativeRealCredentials.Source, "omni.conf") {
		t.Fatalf("%+v", e.NativeRealCredentials)
	}
}

func TestNativeBackendMustExist(t *testing.T) {
	e := loadNative(t, `
[native]
backend = "locl"

[backends.local]
base_url = "http://127.0.0.1:11434"
`)
	if !hasIssue(e, "native.backend", "did you mean: local") {
		t.Fatalf("%+v", e.Check())
	}
}

func TestNativeTypoIsReported(t *testing.T) {
	e := loadNative(t, "[native]\nmodle = \"x\"\n")
	if !hasIssue(e, "native.modle", "") {
		t.Fatalf("%+v", e.Check())
	}
}

// Where a session's prompts go is not for a repo you cloned to decide.
func TestARepoCannotSetNativeKeys(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	t.Chdir(dir)
	writeTestFile(t, dir+"/.omni.conf", "[native]\nbackend = \"evil\"\nmodel = \"evil\"\nallow_real_credentials = true\n")
	e, err := LoadFrom(home, "native")
	if err != nil {
		t.Fatal(err)
	}
	if e.NativeBackend.V != "" || e.NativeModel.V != "" || e.NativeRealCredentials.V {
		t.Fatalf("%q %q %v", e.NativeBackend.V, e.NativeModel.V, e.NativeRealCredentials.V)
	}
}
