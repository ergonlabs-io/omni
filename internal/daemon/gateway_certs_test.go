package daemon

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/clientcert/certtest"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// gatewayHandler answers as an Anthropic-style gateway, and counts what reached it.
func gatewayHandler(calls *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"gw-small"}]}`)
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{}}}\n\n")
		default:
			http.NotFound(w, r)
		}
	})
}

// clientCAs is who a mock gateway takes client certificates from, which a test changes.
type clientCAs struct {
	mu sync.Mutex
	ca *certtest.CA
}

func (c *clientCAs) set(ca *certtest.CA) { c.mu.Lock(); c.ca = ca; c.mu.Unlock() }
func (c *clientCAs) pool() *x509.CertPool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ca.Pool()
}

func testOf(t *testing.T, s *Settings, name string) api.GatewayTestResult {
	t.Helper()
	got, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAGatewayReachesAPrivateCAWithItsOwnBundleAndNothingElseTrustsIt(t *testing.T) {
	s := settingsIn(t, lifted)
	ca := certtest.NewCA(t, "acme private ca")
	var calls atomic.Int32
	srv := certtest.Serve(t, ca, nil, gatewayHandler(&calls))
	saveKeyed(t, s, "acme", srv.URL)
	saveKeyed(t, s, "other", srv.URL)

	got := testOf(t, s, "acme")
	if got.OK || got.ReasonCode != "untrusted_cert" || !strings.Contains(got.Problem, "omni gateway certs acme --ca") {
		t.Fatalf("%+v", got)
	}
	g, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", CA: string(ca.PEM)})
	if err != nil || !g.CA || g.ClientCert {
		t.Fatalf("%+v %v", g, err)
	}
	if got := testOf(t, s, "acme"); !got.OK {
		t.Fatalf("%+v", got)
	}
	// The same server, from a backend that wasn't given the bundle.
	if got := testOf(t, s, "other"); got.OK || got.ReasonCode != "untrusted_cert" {
		t.Fatalf("another gateway trusts acme's CA: %+v", got)
	}

	// A bundle that doesn't vouch for the server says so.
	if _, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", CA: string(certtest.NewCA(t, "wrong").PEM)}); err != nil {
		t.Fatal(err)
	}
	if got := testOf(t, s, "acme"); got.OK || got.ReasonCode != "untrusted_cert" || !strings.Contains(got.Problem, "CA bundle given for acme") {
		t.Fatalf("%+v", got)
	}
}

func TestAGatewayPresentsAClientCertificateAndARotatedOneIsUsed(t *testing.T) {
	s := settingsIn(t, lifted)
	ca := certtest.NewCA(t, "server ca")
	first, second := certtest.NewCA(t, "client ca 1"), certtest.NewCA(t, "client ca 2")
	accept := &clientCAs{ca: first}
	var calls atomic.Int32
	srv := certtest.Serve(t, ca, accept.pool, gatewayHandler(&calls))
	saveKeyed(t, s, "acme", srv.URL)
	if _, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", CA: string(ca.PEM)}); err != nil {
		t.Fatal(err)
	}

	got := testOf(t, s, "acme")
	if got.OK || got.ReasonCode != "client_cert" || !strings.Contains(got.Problem, "omni gateway certs acme --cert") {
		t.Fatalf("%+v", got)
	}
	cert, key := first.Client(t, "omni")
	g, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", ClientCert: string(cert), ClientKey: string(key)})
	if err != nil || !g.CA || !g.ClientCert {
		t.Fatalf("%+v %v", g, err)
	}
	if got := testOf(t, s, "acme"); !got.OK {
		t.Fatalf("%+v", got)
	}

	// The gateway moves to a new client CA, and the person gives omni the new pair. The
	// same daemon presents it on its next connection.
	accept.set(second)
	srv.CloseClientConnections()
	if got := testOf(t, s, "acme"); got.OK || got.ReasonCode != "client_cert" || !strings.Contains(got.Problem, "refused the client certificate") {
		t.Fatalf("the old certificate was taken: %+v", got)
	}
	cert, key = second.Client(t, "omni")
	if _, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", ClientCert: string(cert), ClientKey: string(key)}); err != nil {
		t.Fatal(err)
	}
	if got := testOf(t, s, "acme"); !got.OK {
		t.Fatalf("the rotated certificate wasn't used: %+v", got)
	}

	// A pair that can't be read when it's needed is said in plain words.
	os.Remove(config.GatewayCertPath(s.Home, "acme", config.GatewayKeyFile))
	srv.CloseClientConnections()
	got = testOf(t, s, "acme")
	if got.OK || (got.ReasonCode != "client_cert_unreadable" && got.ReasonCode != api.GatewayUnusable) || !strings.Contains(got.Problem, "client key") {
		t.Fatalf("%+v", got)
	}
}

// A backend in omni.conf names its files, and a person rotates them in place.
func TestAnOmniConfBackendsFilesAreReadAgainWithNoRestart(t *testing.T) {
	ca := certtest.NewCA(t, "server ca")
	first, second := certtest.NewCA(t, "client ca 1"), certtest.NewCA(t, "client ca 2")
	accept := &clientCAs{ca: first}
	var calls atomic.Int32
	srv := certtest.Serve(t, ca, accept.pool, gatewayHandler(&calls))

	s := settingsIn(t, lifted)
	dir := filepath.Join(s.Home, "certs")
	caFile := certtest.Write(t, filepath.Join(t.TempDir(), "corp-ca.pem"), ca.PEM, 0o644)
	cert, key := first.Client(t, "omni")
	certFile := certtest.Write(t, filepath.Join(dir, "corp.pem"), cert, 0o644)
	keyFile := certtest.Write(t, filepath.Join(dir, "corp.key"), key, 0o600)
	conf := lifted + "[backends.corp]\nbase_url = \"" + srv.URL + "\"\nmodel = \"gw-small\"\n" +
		"ca_file = \"" + caFile + "\"\nclient_cert_file = \"" + certFile + "\"\nclient_key_file = \"" + keyFile + "\"\n"
	certtest.Write(t, config.GlobalConfigPath(s.Home), []byte(conf), 0o600)

	if got := testOf(t, s, "corp"); !got.OK {
		t.Fatalf("%+v", got)
	}
	list := s.Gateways()
	if len(list.Gateways) != 1 || !list.Gateways[0].CA || !list.Gateways[0].ClientCert || list.Gateways[0].Editable {
		t.Fatalf("%+v", list.Gateways)
	}

	cert, key = second.Client(t, "omni")
	certtest.Write(t, keyFile, key, 0o600)
	certtest.Write(t, certFile, cert, 0o644)
	accept.set(second)
	srv.CloseClientConnections()
	if got := testOf(t, s, "corp"); !got.OK {
		t.Fatalf("the rotated certificate wasn't used: %+v", got)
	}

	// A new CA bundle in place counts too.
	other := certtest.NewCA(t, "new server ca")
	srv2 := certtest.Serve(t, other, accept.pool, gatewayHandler(&calls))
	conf = strings.ReplaceAll(conf, srv.URL, srv2.URL)
	certtest.Write(t, config.GlobalConfigPath(s.Home), []byte(conf), 0o600)
	if got := testOf(t, s, "corp"); got.OK || got.ReasonCode != "untrusted_cert" {
		t.Fatalf("%+v", got)
	}
	certtest.Write(t, caFile, other.PEM, 0o644)
	if got := testOf(t, s, "corp"); !got.OK {
		t.Fatalf("the rotated bundle wasn't used: %+v", got)
	}
}

func TestTheHoldStopsAClientCertificateAndTheTestSaysSo(t *testing.T) {
	s := settingsIn(t, "")
	ca := certtest.NewCA(t, "ca")
	var calls atomic.Int32
	srv := certtest.Serve(t, ca, func() *x509.CertPool { return ca.Pool() }, gatewayHandler(&calls))
	// On this machine and with no key, which the hold lets through, until it presents
	// a certificate.
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "local", URL: srv.URL, APIStyle: "anthropic", Credential: api.CredentialNone}); err != nil {
		t.Fatal(err)
	}
	cert, key := ca.Client(t, "omni")
	if _, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "local", CA: string(ca.PEM), ClientCert: string(cert), ClientKey: string(key)}); err != nil {
		t.Fatal(err)
	}
	got := testOf(t, s, "local")
	if got.Ran || got.ReasonCode != api.GatewayHeld || !strings.Contains(got.Problem, "client certificate") || !strings.Contains(got.Problem, "allow_real_credentials") {
		t.Fatalf("%+v", got)
	}
	if calls.Load() != 0 {
		t.Fatal("the gateway was called")
	}
	if st := s.Gateways().Gateways[0]; st.State != api.ProviderHeld {
		t.Fatalf("%+v", st)
	}

	// The same from omni.conf, for a native session.
	certFile := certtest.Write(t, filepath.Join(s.Home, "certs", "c.pem"), cert, 0o644)
	keyFile := certtest.Write(t, filepath.Join(s.Home, "certs", "c.key"), key, 0o600)
	m := Models{Home: s.Home}
	certtest.Write(t, config.GlobalConfigPath(s.Home), []byte("[native]\nbackend = \"corp\"\n[backends.corp]\nbase_url = \"http://127.0.0.1:1\"\n"+
		"client_cert_file = \""+certFile+"\"\nclient_key_file = \""+keyFile+"\"\n"), 0o600)
	refused(t, m, "corp-model")
}

func TestAPrivateKeyGoesNowhereButItsFile(t *testing.T) {
	s := settingsIn(t, lifted)
	var logged strings.Builder
	s.Logf = func(format string, args ...any) { logged.WriteString(format) }
	ca := certtest.NewCA(t, "ca")
	var calls atomic.Int32
	srv := certtest.Serve(t, ca, func() *x509.CertPool { return ca.Pool() }, gatewayHandler(&calls))
	saveKeyed(t, s, "acme", srv.URL)
	cert, key := ca.Client(t, "omni")
	_, otherKey := ca.Client(t, "other")
	secrets := []string{string(key), pemBody(key), string(otherKey), pemBody(otherKey)}

	var answers []any
	for _, p := range []api.GatewayCertsParams{
		{Name: "acme", ClientCert: string(cert), ClientKey: string(otherKey)}, // mismatched
		{Name: "acme", ClientCert: string(key), ClientKey: string(key)},       // a key for a certificate
		{Name: "acme", CA: string(otherKey)},                                  // a key for a CA
		{Name: "acme", ClientKey: string(key)},                                // half a pair
		{Name: "nobody", ClientCert: string(cert), ClientKey: string(key)},
	} {
		_, err := s.SetGatewayCerts(p)
		if !errors.Is(err, api.ErrBadSetting) {
			t.Fatalf("%v", err)
		}
		answers = append(answers, err.Error())
	}
	g, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", CA: string(ca.PEM), ClientCert: string(cert), ClientKey: string(key)})
	if err != nil {
		t.Fatal(err)
	}
	answers = append(answers, g, s.Gateways(), s.Models(), s.Readiness.Status(), testOf(t, s, "acme"))
	for _, a := range answers {
		data, _ := json.Marshal(a)
		for _, secret := range secrets {
			if strings.Contains(string(data), secret) {
				t.Fatalf("an answer holds the key: %s", data)
			}
		}
	}

	keyFile := config.GatewayCertPath(s.Home, "acme", config.GatewayKeyFile)
	if fi, err := os.Stat(keyFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	filepath.Walk(s.Home, func(p string, fi os.FileInfo, err error) error {
		if err != nil || !fi.Mode().IsRegular() || p == keyFile {
			return nil
		}
		data, _ := os.ReadFile(p)
		for _, secret := range secrets {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s holds the key", p)
			}
		}
		return nil
	})
	for _, secret := range secrets {
		if strings.Contains(logged.String(), secret) {
			t.Fatal("the log holds the key")
		}
	}
	if data, _ := os.ReadFile(config.GatewaysPath(s.Home)); strings.Contains(string(data), "PRIVATE") {
		t.Fatalf("%s", data)
	}
}

func pemBody(data []byte) string {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return strings.Join(lines[1:len(lines)-1], "\n")
}

func TestCertificatesDontFollowAGatewayAndGoWithIt(t *testing.T) {
	s := settingsIn(t, lifted)
	ca := certtest.NewCA(t, "ca")
	cert, key := ca.Client(t, "omni")
	saveKeyed(t, s, "acme", "https://gw.example.com")
	if _, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", CA: string(ca.PEM), ClientCert: string(cert), ClientKey: string(key)}); err != nil {
		t.Fatal(err)
	}
	dir := config.GatewayCertDir(s.Home, "acme")

	// The same server keeps them.
	g, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: "https://gw.example.com/", APIStyle: "anthropic", Replace: true})
	if err != nil || !g.CA || !g.ClientCert {
		t.Fatalf("%+v %v", g, err)
	}
	// Taking one away leaves the other.
	if g, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", RemoveCA: true}); err != nil || g.CA || !g.ClientCert {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := os.Stat(filepath.Join(dir, config.GatewayCAFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%v", err)
	}
	// Another server doesn't.
	g, err = s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: "https://elsewhere.example.com", APIStyle: "anthropic", Replace: true})
	if err != nil || g.CA || g.ClientCert {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the certificates stayed: %v", err)
	}

	if _, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "acme", ClientCert: string(cert), ClientKey: string(key)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveGateway(api.GatewayRef{Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the certificates outlived the gateway: %v", err)
	}
}

// A gateway that takes only a client certificate can be set up from a client.
func TestAGatewayCanTakeOnlyAClientCertificate(t *testing.T) {
	s := settingsIn(t, lifted)
	ca := certtest.NewCA(t, "ca")
	var calls atomic.Int32
	srv := certtest.Serve(t, ca, func() *x509.CertPool { return ca.Pool() }, gatewayHandler(&calls))
	// 127.0.0.1 is loopback, so pretend it isn't by asking for none on a remote URL first.
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "far", URL: "https://gw.example.com", APIStyle: "anthropic", Credential: api.CredentialNone}); err == nil ||
		!strings.Contains(err.Error(), "client certificate") {
		t.Fatalf("%v", err)
	}
	saveKeyed(t, s, "mtls", srv.URL)
	cert, key := ca.Client(t, "omni")
	if _, err := s.SetGatewayCerts(api.GatewayCertsParams{Name: "mtls", CA: string(ca.PEM), ClientCert: string(cert), ClientKey: string(key)}); err != nil {
		t.Fatal(err)
	}
	g, err := s.SaveGateway(api.GatewaySaveParams{Name: "mtls", URL: srv.URL, APIStyle: "anthropic", Credential: api.CredentialNone, Replace: true})
	if err != nil || g.Credential != api.CredentialNone || !g.ClientCert {
		t.Fatalf("%+v %v", g, err)
	}
	if got := testOf(t, s, "mtls"); !got.OK {
		t.Fatalf("%+v", got)
	}
}
