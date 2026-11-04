package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/clientcert/certtest"
)

func tlsBackend(ca, cert, key string) string {
	conf := "[backends.corp]\nbase_url = \"https://gw.example.com\"\napi_key_env = \"CORP_KEY\"\n"
	for k, v := range map[string]string{"ca_file": ca, "client_cert_file": cert, "client_key_file": key} {
		if v != "" {
			conf += k + " = \"" + v + "\"\n"
		}
	}
	return conf
}

func TestABackendNamesItsCertificates(t *testing.T) {
	home := t.TempDir()
	ca := certtest.NewCA(t, "ca")
	cert, key := ca.Client(t, "omni")
	caFile := certtest.Write(t, filepath.Join(t.TempDir(), "ca.pem"), ca.PEM, 0o644)
	certFile := certtest.Write(t, filepath.Join(home, "certs", "c.pem"), cert, 0o644)
	keyFile := certtest.Write(t, filepath.Join(home, "certs", "c.key"), key, 0o600)
	writeTestFile(t, GlobalConfigPath(home), tlsBackend(caFile, certFile, keyFile))
	testCWD(t)

	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	b := e.Backends.V["corp"]
	if b.CAFile.V != caFile || b.ClientCertFile.V != certFile || b.ClientKeyFile.V != keyFile || !b.HasClientCert() {
		t.Fatalf("%+v", b)
	}
	if f := b.TLSFiles(e.OmniHome()); f.KeyRoot != home || f.Key != keyFile {
		t.Fatalf("%+v", f)
	}
	for _, iss := range e.Check() {
		if iss.Path == "backends.corp" || strings.Contains(iss.Path, "_file") {
			t.Fatalf("%+v", iss)
		}
	}
}

func TestABackendsCertificatesAreChecked(t *testing.T) {
	ca := certtest.NewCA(t, "ca")
	cert, key := ca.Client(t, "omni")
	cases := []struct {
		name     string
		conf     func(home, elsewhere string) string
		path     string
		contains string
	}{
		{"relative", func(home, _ string) string { return tlsBackend("ca.pem", "", "") }, "backends.corp.ca_file", "absolute"},
		{"half a pair", func(home, _ string) string {
			return tlsBackend("", certtest.Write(t, filepath.Join(home, "c.pem"), cert, 0o644), "")
		}, "backends.corp.client_cert_file", "needs both"},
		{"key outside the home", func(home, elsewhere string) string {
			return tlsBackend("", certtest.Write(t, filepath.Join(home, "c.pem"), cert, 0o644),
				certtest.Write(t, filepath.Join(elsewhere, "c.key"), key, 0o600))
		}, "backends.corp", "omni's home"},
		{"key others can read", func(home, _ string) string {
			return tlsBackend("", certtest.Write(t, filepath.Join(home, "c.pem"), cert, 0o644),
				certtest.Write(t, filepath.Join(home, "c.key"), key, 0o644))
		}, "backends.corp", "chmod 600"},
		{"missing CA", func(home, elsewhere string) string { return tlsBackend(filepath.Join(elsewhere, "nope.pem"), "", "") }, "backends.corp", "can't read the CA bundle"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home, elsewhere := t.TempDir(), t.TempDir()
			writeTestFile(t, GlobalConfigPath(home), c.conf(home, elsewhere))
			testCWD(t)
			e, err := LoadFrom(home, "native", AgentDefaults{})
			if err != nil {
				t.Fatal(err)
			}
			if !hasIssue(e, c.path, c.contains) {
				t.Fatalf("%+v", e.Check())
			}
			for _, iss := range e.Check() {
				if strings.Contains(iss.Message, string(key)) {
					t.Fatal("an issue holds the key")
				}
			}
		})
	}
}

// A key pasted where its path goes stops omni loading, as any credential does.
func TestAPrivateKeyInConfigIsACredential(t *testing.T) {
	home := t.TempDir()
	_, key := certtest.NewCA(t, "ca").Client(t, "omni")
	writeTestFile(t, GlobalConfigPath(home), "[backends.corp]\nbase_url = \"https://gw.example.com\"\napi_key_env = \"K\"\n"+
		"[backends.corp.headers]\nX-Note = '''"+string(key)+"'''\n")
	testCWD(t)
	_, err := LoadFrom(home, "native", AgentDefaults{})
	if err == nil || strings.Contains(err.Error(), string(key)) {
		t.Fatalf("%v", err)
	}
}

// A launch's proxy doesn't present them, so a route there says so.
func TestARouteToABackendWithCertificatesIsWarnedAbout(t *testing.T) {
	home := t.TempDir()
	ca := certtest.NewCA(t, "ca")
	caFile := certtest.Write(t, filepath.Join(t.TempDir(), "ca.pem"), ca.PEM, 0o644)
	writeTestFile(t, GlobalConfigPath(home), tlsBackend(caFile, "", "")+"api_style = \"anthropic\"\n\n[[agents.claude.route]]\nmatch = \"*\"\nbackend = \"corp\"\n")
	testCWD(t)
	e, err := LoadFrom(home, "claude", AgentDefaults{APIStyle: "anthropic", Upstream: "https://api.anthropic.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasIssue(e, "route[0]", "only omni's own sessions use") {
		t.Fatalf("%+v", e.Check())
	}
}

// A gateway's files are named after it, in the omni home.
func TestAGatewaysCertificatesAreItsOwnFiles(t *testing.T) {
	home := t.TempDir()
	ca := certtest.NewCA(t, "ca")
	cert, key := ca.Client(t, "omni")
	for file, data := range map[string][]byte{GatewayCAFile: ca.PEM, GatewayCertFile: cert, GatewayKeyFile: key} {
		if err := SaveGatewayCert(home, "acme", file, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := SaveGateways(home, map[string]Gateway{"acme": {BaseURL: "https://gw.example.com", APIStyle: "anthropic", CA: true, ClientCert: true}}); err != nil {
		t.Fatal(err)
	}
	testCWD(t)
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	b := e.Backends.V["acme"]
	if b.CAFile.V != GatewayCertPath(home, "acme", GatewayCAFile) || b.ClientKeyFile.V != GatewayCertPath(home, "acme", GatewayKeyFile) {
		t.Fatalf("%+v", b)
	}
	for _, iss := range e.Check() {
		if strings.HasPrefix(iss.Path, "backends.acme") {
			t.Fatalf("%+v", iss)
		}
	}
	if err := SaveGatewayCert(home, "../evil", GatewayKeyFile, key); err == nil {
		t.Fatal("a name that leaves the folder")
	}
}
