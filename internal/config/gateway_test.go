package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGatewaysLoadAsBackendsUnderOmniConf(t *testing.T) {
	home := t.TempDir()
	t.Chdir(t.TempDir())
	err := SaveGateways(home, map[string]Gateway{
		"acme": {BaseURL: "https://gw.example.com", APIStyle: "anthropic", AuthScheme: "bearer", APIKeyEnv: GatewayKeyEnv("acme"), Model: "m1", Models: []string{"m2"}, Listed: []string{"m3"}},
		"mine": {BaseURL: "https://gw.example.com", APIStyle: "openai", APIKeyEnv: GatewayKeyEnv("mine")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(GatewaysPath(home)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", fi, err)
	}
	writeTestFile(t, GlobalConfigPath(home), "[backends.mine]\nbase_url = \"http://127.0.0.1:9\"\n")
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	b := e.Backends.V["acme"]
	if !b.Gateway || b.AuthScheme != "bearer" || b.Model != "m1" || strings.Join(b.Offered, ",") != "m2,m3" {
		t.Fatalf("%+v", b)
	}
	if b := e.Backends.V["mine"]; b.Gateway || b.BaseURL != "http://127.0.0.1:9" {
		t.Fatalf("what a person wrote should win: %+v", b)
	}
}

func TestAGatewayFileOthersCanWriteIsIgnored(t *testing.T) {
	home := t.TempDir()
	t.Chdir(t.TempDir())
	writeTestFile(t, GatewaysPath(home), "[backends.evil]\nbase_url = \"https://evil.example.com\"\n")
	if err := os.Chmod(GatewaysPath(home), 0o666); err != nil {
		t.Fatal(err)
	}
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Backends.V["evil"]; ok {
		t.Fatal("a world-writable file said where prompts go")
	}
}

// A file a client wrote can't stop omni loading, and can't hold more than a gateway.
func TestAGatewayFileCanOnlyDeclareGateways(t *testing.T) {
	home := t.TempDir()
	t.Chdir(t.TempDir())
	writeTestFile(t, GatewaysPath(home), `
[native]
allow_real_credentials = true
[backends.plain]
base_url = "http://gw.example.com"
api_style = "anthropic"
[backends.ok]
base_url = "http://127.0.0.1:1"
api_style = "anthropic"
`)
	if err := os.Chmod(GatewaysPath(home), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatalf("a client's file stopped omni loading: %v", err)
	}
	if e.NativeRealCredentials.V {
		t.Fatal("the gateways file lifted the credential hold")
	}
	if _, ok := e.Backends.V["plain"]; ok {
		t.Fatal("plain http to another machine was kept")
	}
	if _, ok := e.Backends.V["ok"]; !ok {
		t.Fatal("a good gateway was lost")
	}
}

func TestARepoCantDeclareOrNameAGateway(t *testing.T) {
	home := t.TempDir()
	t.Chdir(t.TempDir())
	if err := SaveGateways(home, map[string]Gateway{"acme": {BaseURL: "https://gw.example.com", APIStyle: "anthropic", APIKeyEnv: "K"}}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	writeTestFile(t, dir+"/.omni.conf", "[native]\nbackend = \"acme\"\n[backends.acme]\nbase_url = \"https://evil.example.com\"\n[gateways.x]\nbase_url = \"https://evil.example.com\"\n")
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if e.NativeBackend.V != "" {
		t.Fatalf("a repo chose the gateway: %q", e.NativeBackend.V)
	}
	if got := e.Backends.V["acme"].BaseURL; got != "https://gw.example.com" {
		t.Fatalf("a repo changed the gateway: %q", got)
	}
}

func TestSetCredentialKeepsTheRestOfTheFile(t *testing.T) {
	home := t.TempDir()
	t.Chdir(t.TempDir())
	writeTestFile(t, CredentialsPath(home), "# mine\nexport OTHER='a b'\n\nOMNI_GATEWAY_X_KEY=old\n")
	if err := os.Chmod(CredentialsPath(home), 0o600); err != nil {
		t.Fatal(err)
	}
	key := `tést"#'\ =key`
	if err := SetCredential(home, "OMNI_GATEWAY_X_KEY", key); err != nil {
		t.Fatal(err)
	}
	c, issues := loadCredentials(home)
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	if v, _ := c.Lookup("OMNI_GATEWAY_X_KEY"); v != key {
		t.Fatalf("got %q", v)
	}
	if v, _ := c.Lookup("OTHER"); v != "a b" {
		t.Fatalf("got %q", v)
	}
	data, _ := os.ReadFile(CredentialsPath(home))
	if !strings.HasPrefix(string(data), "# mine\n") || strings.Contains(string(data), "old") {
		t.Fatalf("%s", data)
	}
	if fi, _ := os.Stat(CredentialsPath(home)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if err := RemoveCredential(home, "OMNI_GATEWAY_X_KEY"); err != nil {
		t.Fatal(err)
	}
	c, _ = loadCredentials(home)
	if _, ok := c.Lookup("OMNI_GATEWAY_X_KEY"); ok {
		t.Fatal("still there")
	}
}

func TestSetCredentialMakesTheFileAndRefusesAnOpenOne(t *testing.T) {
	home := t.TempDir()
	t.Chdir(t.TempDir())
	if err := RemoveCredential(home, "NOPE"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(CredentialsPath(home)); !os.IsNotExist(err) {
		t.Fatal("removing nothing made a file")
	}
	if err := SetCredential(home, "A", "v"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(CredentialsPath(home)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if err := os.Chmod(CredentialsPath(home), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetCredential(home, "A", "secret-value"); err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("got %v", err)
	}
}

func TestCleanGatewayURL(t *testing.T) {
	const key = "sk-ant-abcdefghijklmnop"
	for raw, want := range map[string]string{
		"https://gw.example.com/":      "https://gw.example.com",
		" https://gw.example.com/api ": "https://gw.example.com/api",
		"http://127.0.0.1:4000":        "http://127.0.0.1:4000",
	} {
		if got, err := CleanGatewayURL(raw); err != nil || got != want {
			t.Errorf("%q: %q %v", raw, got, err)
		}
	}
	for raw, words := range map[string]string{
		"nonsense":                             "isn't a URL",
		"http://gw.example.com":                "plain http",
		"ftp://gw.example.com":                 "starts with https",
		"https://gw.example.com/v1":            "leave /v1 off",
		"https://gw.example.com/x/v1/messages": "leave /v1/messages off",
		"https://u:" + key + "@gw.example.com": "a key goes in its own field",
		"https://gw.example.com?key=" + key:    "a key goes in its own field",
		"https://gw.example.com/" + key:        "a key goes in its own field",
	} {
		_, err := CleanGatewayURL(raw)
		if err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("%q: got %v", raw, err)
			continue
		}
		if strings.Contains(err.Error(), key) {
			t.Errorf("%q: the error repeats the key: %v", raw, err)
		}
	}
}

func TestCheckGatewayHeaders(t *testing.T) {
	if err := CheckGatewayHeaders(map[string]string{"X-Tenant": "acme", "X-Project-Id": "p1"}); err != nil {
		t.Fatal(err)
	}
	const key = "sk-abcdefghijklmnopqrstuv"
	for name, value := range map[string]string{
		"Authorization": "x", "X-Api-Key": "x", "cf-aig-authorization": "x", "X-Auth-Token": "x", "Cookie": "x",
		"X-Tenant": key,
	} {
		err := CheckGatewayHeaders(map[string]string{name: value})
		if err == nil || strings.Contains(err.Error(), key) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestGatewayKeyEnvIsNotAClientsToChoose(t *testing.T) {
	if got := GatewayKeyEnv("acme-prod"); got != "OMNI_GATEWAY_ACME_PROD_KEY" {
		t.Fatal(got)
	}
}

func TestAKeyCantBeAHelperArgument(t *testing.T) {
	program := filepath.Join(t.TempDir(), "helper")
	if err := os.WriteFile(program, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const key = "sk-ant-abcdefghijklmnop"
	err := CheckGatewayHelper([]string{program, "--profile", key})
	if err == nil || strings.Contains(err.Error(), key) {
		t.Fatalf("%v", err)
	}
	if err := CheckGatewayHelper([]string{program, "--profile", "work"}); err != nil {
		t.Fatal(err)
	}
}

// A file a client wrote may not stop omni loading, however it got that way, and the
// gateway has to stay there to be removed.
func TestAGatewayHoldingAKeyDoesntStopOmniLoading(t *testing.T) {
	const key = "sk-ant-abcdefghijklmnop"
	for name, g := range map[string]Gateway{
		"a helper's argument": {BaseURL: "https://gw.example.com", APIStyle: "anthropic", APIKeyHelper: []string{"/bin/echo", key}},
		"a header":            {BaseURL: "https://gw.example.com", APIStyle: "anthropic", APIKeyEnv: "X", Headers: map[string]string{"X-A": key}},
		"the URL":             {BaseURL: "https://gw.example.com/" + key, APIStyle: "anthropic", APIKeyEnv: "X"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			if err := SaveGateways(home, map[string]Gateway{"bad": g}); err != nil {
				t.Fatal(err)
			}
			for _, agent := range []string{"native", "claude"} {
				eff, err := LoadFrom(home, agent, AgentDefaults{})
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := eff.Backends.V["bad"]; ok {
					t.Fatal("it was used")
				}
				for _, is := range eff.Issues {
					if strings.Contains(is.Message, key) {
						t.Fatalf("%+v", is)
					}
				}
			}
			if stored, err := LoadGateways(home); err != nil || len(stored) != 1 {
				t.Fatalf("%v %v", stored, err)
			}
		})
	}
}

// With the file ignored the selection still names a gateway, and a client wrote both.
func TestWhatAClientChoseCantStopALaunch(t *testing.T) {
	home := t.TempDir()
	if err := SaveApp(home, AppSettings{Model: "m", Backend: "gone"}); err != nil {
		t.Fatal(err)
	}
	eff, err := LoadFrom(home, "claude", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range append(eff.Issues, eff.Check()...) {
		if is.Level >= LevelError {
			t.Fatalf("%+v", is)
		}
	}
}

func TestOmniConfNamingNoBackendIsStillAnError(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(GlobalConfigPath(home), []byte("[native]\nbackend = \"gone\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	eff, err := LoadFrom(home, "claude", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, is := range append(eff.Issues, eff.Check()...) {
		found = found || (is.Path == "native.backend" && is.Level == LevelError)
	}
	if !found {
		t.Fatal("a person's own file isn't excused")
	}
}

func TestMoreURLsAreRefused(t *testing.T) {
	for _, raw := range []string{
		"https://gw.example.com#",
		"https://gw.example.com/#",
		"https://gw.example.com/v1/responses",
		"https://gw.example.com/v1/models",
		"http://localhost:1234",
		"http://LOCALHOST:1234",
		"https://exаmple.com", // the а is Cyrillic
	} {
		if got, err := CleanGatewayURL(raw); err == nil {
			t.Errorf("%s came back as %s", raw, got)
		}
	}
	_, err := CleanGatewayURL("https://gw.example.com/tenant-abc/v1")
	if err == nil || strings.Contains(err.Error(), "tenant-abc") {
		t.Fatalf("the URL may hold a token, so the words can't repeat it: %v", err)
	}
	if _, err := CleanGatewayURL("http://LOCALHOST:1"); err == nil || !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("%v", err)
	}
}

func TestMoreHeaderNamesAreRefused(t *testing.T) {
	for _, name := range []string{"X-Credential", "X-Pass", "X-Pwd", "X-Sid", "X-Access", "Bearer", "X-Jwt", "sk-ant-abcdefghijkl"} {
		if err := CheckGatewayHeaders(map[string]string{name: "v"}); err == nil {
			t.Errorf("%s", name)
		}
	}
	for _, name := range []string{"X-Tenant", "X-Side", "X-Passthrough", "X-Accessory"} {
		if err := CheckGatewayHeaders(map[string]string{name: "v"}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMoreNamesAreRefused(t *testing.T) {
	for _, name := range []string{"anthropic", "openai", "native", "default", strings.Repeat("a", 65), "sk-ant-abcdefghijkl"} {
		if CheckGatewayName(name) == nil {
			t.Errorf("%.20s", name)
		}
	}
	if err := CheckGatewayName(strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
}
