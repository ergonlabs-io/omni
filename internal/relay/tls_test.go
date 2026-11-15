package relay

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestOverTLS runs the relay as it runs in production, over wss://, with a
// certificate made for the test.
func TestOverTLS(t *testing.T) {
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "relay test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)
	cert, _ := x509.ParseCertificate(der)
	roots := x509.NewCertPool()
	roots.AddCert(cert)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Listen = ln.Addr().String()
	cfg.Origin = "wss://" + ln.Addr().String()
	cfg.TLSCert, cfg.TLSKey = certPath, keyPath
	cfg.DataDir = dataDir(t)
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	defer func() { cancel(); <-done }()

	opts := DialOptions{TLSConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	alice, bob := newDevice(t), newDevice(t)
	a, err := Dial(ctx5(t), cfg.Origin, alice, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Dial(ctx5(t), cfg.Origin, bob, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	// The relay requires allow-lists by default: bob takes envelopes from alice.
	list, err := SignAllowList(bob, cfg.Origin, []ID{alice.id}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PublishAllowList(ctx5(t), list); err != nil {
		t.Fatal(err)
	}
	env, _ := seal(t, bob, []byte("over tls"), time.Now().Add(time.Hour))
	if err := a.Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}
	if pt := open(t, bob, receive(t, b)); string(pt) != "over tls" {
		t.Fatalf("opened %q", pt)
	}
	// A device that doesn't trust the certificate doesn't connect.
	if _, err := Dial(ctx5(t), cfg.Origin, alice, DialOptions{}); err == nil {
		t.Fatal("dialed a relay with an untrusted certificate")
	}
}
