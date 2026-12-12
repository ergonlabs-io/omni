//go:build unix

package testenv

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/relay"
)

// relayCAEnv names the CA file an omni built as a test binary trusts relays by. It is
// cmd/omni's relayCAEnv, and has to stay the same. omni itself never reads it.
const relayCAEnv = "OMNI_TEST_RELAY_CA_PEM"

// Relay is a test's own omni-relay, serving wss on loopback.
type Relay struct {
	Origin string         // as omni.conf's relay.urls lists it
	Roots  *x509.CertPool // the test's CA alone, for a client in this process
	CAFile string         // the CA, PEM
}

// Env is the environment entry that makes an omni process trust the relay.
func (r Relay) Env() string { return relayCAEnv + "=" + r.CAFile }

// RelayTLS runs omni-relay until the test ends, with a CA made for this call and a
// certificate for 127.0.0.1 and localhost.
func RelayTLS(t testing.TB) Relay {
	t.Helper()
	dir := t.TempDir()
	// ECDSA: macOS's own verifier refuses an Ed25519 certificate as a broken key.
	key := func() *ecdsa.PrivateKey {
		t.Helper()
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	writePEM := func(name, kind string, der []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	now := time.Now()
	caKey := key()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "omni test relay CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPath := writePEM("ca.pem", "CERTIFICATE", caDER)
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	priv := key()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, ca, &priv.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := relay.DefaultConfig()
	cfg.TLSCert = writePEM("server.pem", "CERTIFICATE", der)
	cfg.TLSKey = writePEM("server-key.pem", "PRIVATE KEY", keyDER)
	cfg.DataDir = filepath.Join(dir, "queue")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	cfg.Listen = ln.Addr().String()
	cfg.Origin = "wss://" + cfg.Listen
	srv, err := relay.New(cfg, relay.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("stop test relay: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("test relay did not stop")
		}
	})
	return Relay{Origin: cfg.Origin, Roots: roots, CAFile: caPath}
}
