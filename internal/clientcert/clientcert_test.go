package clientcert_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/clientcert"
	"github.com/ergonlabs-io/omni/internal/clientcert/certtest"
)

func ok(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }

func get(t *testing.T, tc *tls.Config, url string) error {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: tc}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr}).Get(url)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// files lays out a CA bundle and a client pair, with the key in a made-up omni home.
func files(t *testing.T, ca *certtest.CA, client *certtest.CA) clientcert.Files {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "omni-home")
	f := clientcert.Files{KeyRoot: home}
	if ca != nil {
		f.CA = certtest.Write(t, filepath.Join(dir, "ca.pem"), ca.PEM, 0o644)
	}
	if client != nil {
		cert, key := client.Client(t, "me")
		f.Cert = certtest.Write(t, filepath.Join(home, "certs", "me.pem"), cert, 0o644)
		f.Key = certtest.Write(t, filepath.Join(home, "certs", "me.key"), key, 0o600)
	}
	return f
}

func TestACABundleAddsToTheSystemsRootsForOneConfigOnly(t *testing.T) {
	ca := certtest.NewCA(t, "private ca")
	srv := certtest.Serve(t, ca, nil, http.HandlerFunc(ok))

	if err := get(t, &tls.Config{}, srv.URL); err == nil {
		t.Fatal("the system trusts a made-up CA")
	}
	tc, err := clientcert.Config(files(t, ca, nil))
	if err != nil {
		t.Fatal(err)
	}
	if tc.InsecureSkipVerify {
		t.Fatal("verification is off")
	}
	if err := get(t, tc, srv.URL); err != nil {
		t.Fatal(err)
	}
	// Building one changes nothing anyone else uses.
	if err := get(t, &tls.Config{}, srv.URL); err == nil {
		t.Fatal("the CA leaked into the default trust")
	}
	if sys, err := x509.SystemCertPool(); err == nil {
		if _, err := ca.Cert.Verify(x509.VerifyOptions{Roots: sys}); err == nil {
			t.Fatal("the system pool trusts it now")
		}
	}
	if tr := http.DefaultTransport.(*http.Transport); tr.TLSClientConfig != nil && tr.TLSClientConfig.RootCAs != nil {
		t.Fatal("the default transport was changed")
	}
}

func TestAClientCertificateIsPresentedAndReadAgainAtEachHandshake(t *testing.T) {
	ca := certtest.NewCA(t, "server ca")
	first, second := certtest.NewCA(t, "client ca 1"), certtest.NewCA(t, "client ca 2")
	accept := first
	srv := certtest.Serve(t, ca, func() *x509.CertPool { return accept.Pool() }, http.HandlerFunc(ok))

	if err := get(t, &tls.Config{RootCAs: ca.Pool()}, srv.URL); err == nil {
		t.Fatal("the server took no certificate")
	}
	f := files(t, ca, first)
	tc, err := clientcert.Config(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := get(t, tc, srv.URL); err != nil {
		t.Fatal(err)
	}

	// Rotate the pair on disk, and the server with it. The same config presents the
	// new one on its next connection.
	cert, key := second.Client(t, "me")
	certtest.Write(t, f.Key, key, 0o600)
	certtest.Write(t, f.Cert, cert, 0o644)
	accept = second
	if err := get(t, tc, srv.URL); err != nil {
		t.Fatalf("the rotated certificate wasn't used: %v", err)
	}
}

func TestAKeyHasToBeInOmnisHomeAndPrivate(t *testing.T) {
	ca := certtest.NewCA(t, "ca")
	f := files(t, nil, ca)

	outside := f
	outside.Key = certtest.Write(t, filepath.Join(t.TempDir(), "key.pem"), mustRead(t, f.Key), 0o600)
	link := filepath.Join(f.KeyRoot, "certs", "link.key")
	if err := os.Symlink(outside.Key, link); err != nil {
		t.Fatal(err)
	}
	linked := f
	linked.Key = link
	noRoot := f
	noRoot.KeyRoot = ""

	for name, files := range map[string]clientcert.Files{"outside": outside, "linked out": linked, "no root": noRoot} {
		if _, err := clientcert.Config(files); err == nil || !strings.Contains(err.Error(), "omni's home") {
			t.Errorf("%s: %v", name, err)
		}
	}

	os.Chmod(f.Key, 0o640)
	if _, err := clientcert.Config(f); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("%v", err)
	}
	os.Chmod(f.Key, 0o600)
	if _, err := clientcert.Config(f); err != nil {
		t.Fatal(err)
	}
	half := f
	half.Cert = ""
	if _, err := clientcert.Config(half); err == nil {
		t.Fatal("a key with no certificate")
	}
}

func TestACABundleOthersCanChangeIsRefused(t *testing.T) {
	ca := certtest.NewCA(t, "ca")
	f := files(t, ca, nil)
	os.Chmod(f.CA, 0o666)
	if _, err := clientcert.Config(f); err == nil || !strings.Contains(err.Error(), "chmod go-w") {
		t.Fatalf("%v", err)
	}
}

func TestWhatsWrongIsSaidWithoutWhatsInTheFile(t *testing.T) {
	ca := certtest.NewCA(t, "ca")
	cert, key := ca.Client(t, "me")
	_, otherKey := ca.Client(t, "other")
	block, _ := pem.Decode(key)
	encrypted := pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: block.Bytes})
	legacy := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: block.Bytes})
	keyBody := string(block.Bytes)

	cases := []struct {
		name       string
		cert, key  []byte
		wantInWord string
	}{
		{"mismatched", cert, otherKey, "doesn't go with"},
		{"passphrase", cert, encrypted, "passphrase"},
		{"legacy passphrase", cert, legacy, "passphrase"},
		{"key as cert", key, key, "isn't a PEM certificate"},
		{"no key", cert, []byte("nothing"), "isn't a PEM private key"},
		{"cert as key", cert, cert, "something other than a private key"},
	}
	for _, c := range cases {
		_, err := clientcert.CheckPair(c.cert, c.key)
		if err == nil || !strings.Contains(err.Error(), c.wantInWord) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		for _, secret := range []string{string(key), string(otherKey), keyBody, "PRIVATE KEY-----\n"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error repeats the key", c.name)
			}
		}
	}

	if _, err := clientcert.CACerts(append(ca.PEM, key...)); err == nil || strings.Contains(err.Error(), keyBody) || !strings.Contains(err.Error(), "private key") {
		t.Fatalf("%v", err)
	}
	if _, err := clientcert.CACerts(cert); err == nil || !strings.Contains(err.Error(), "isn't a certificate authority") {
		t.Fatalf("a leaf isn't a CA: %v", err)
	}
	if _, err := clientcert.CACerts([]byte("junk")); err == nil {
		t.Fatal("junk")
	}
}

// A handshake's failure to read the pair is an error a caller can tell apart.
func TestAnUnreadablePairEndsTheHandshakeWithWords(t *testing.T) {
	ca := certtest.NewCA(t, "ca")
	srv := certtest.Serve(t, ca, func() *x509.CertPool { return ca.Pool() }, http.HandlerFunc(ok))
	f := files(t, ca, ca)
	tc, err := clientcert.Config(f)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(f.Key)
	err = get(t, tc, srv.URL)
	var ce *clientcert.Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Message, "client key") {
		t.Fatalf("%v", err)
	}
}

func TestFingerprintFollowsTheBundle(t *testing.T) {
	a, b := certtest.NewCA(t, "a"), certtest.NewCA(t, "b")
	f := files(t, a, nil)
	before := clientcert.Fingerprint(f)
	certtest.Write(t, f.CA, b.PEM, 0o644)
	if before == "" || clientcert.Fingerprint(f) == before {
		t.Fatal("same fingerprint")
	}
	if clientcert.Fingerprint(clientcert.Files{}) != "" {
		t.Fatal("no bundle")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
