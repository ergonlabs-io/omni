// Package clientcert is one backend's own TLS trust and identity: a CA bundle that
// adds to the system's roots, and a client certificate with its private key.
//
// Nothing here is global. A Config is built for one backend and handed to that
// backend's transport only, because a CA can vouch for any host: a company's CA
// trusted by every connection the daemon makes would let whoever holds it read the
// rest of omni's traffic too.
//
// What this package says in an error is written to be shown, and never holds what a
// file holds. A private key is read, parsed and handed to crypto/tls, and nothing
// else here keeps or prints it.
//
// A key encrypted with a passphrase is refused. Go's standard library can't decrypt
// a PKCS #8 one, the older PEM encryption it can read is broken by design, and a
// passphrase the daemon could read from somewhere would sit next to the key anyway.
// The key's protection is where it lives: a file in omni's home, which only its owner
// can read and which every sandbox hides.
package clientcert

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// maxFile bounds what is read of any one file. A CA bundle of a few hundred roots is
// well under this.
const maxFile = 1 << 20

// Files names a backend's certificate files. Each is an absolute path, and any may be
// empty: CA alone adds trust, Cert and Key together are an identity.
type Files struct {
	CA   string // PEM CA certificates, added to the system's roots for this backend
	Cert string // a PEM client certificate, then any intermediates
	Key  string // its PEM private key, unencrypted
	// KeyRoot is the folder Key has to be in: omni's home, which every sandbox hides.
	// Empty refuses any key.
	KeyRoot string
}

// Set reports whether f names anything.
func (f Files) Set() bool { return f.CA != "" || f.Cert != "" || f.Key != "" }

// ClientCert reports whether f presents a client certificate, which is a credential.
func (f Files) ClientCert() bool { return f.Cert != "" || f.Key != "" }

// Error is why a certificate file can't be used, in words to show. It never holds
// what the file holds.
type Error struct {
	Path    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func fail(path, format string, args ...any) *Error {
	return &Error{Path: path, Message: fmt.Sprintf(format, args...)}
}

// Config builds the TLS settings for one backend. The CA bundle is read now, so a
// rotated bundle takes effect from the next Config. The client certificate and key
// are read now, to say at once if they can't be used, and again at each handshake,
// so a rotated pair is presented on the next connection with nothing restarted.
// Verification is never turned off: a CA only adds roots.
func Config(f Files) (*tls.Config, error) {
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	if f.CA != "" {
		data, err := readPublic(f.CA, "CA bundle")
		if err != nil {
			return nil, err
		}
		pool, err := Roots(data)
		if err != nil {
			return nil, fail(f.CA, "the CA bundle %s %s", f.CA, err.Error())
		}
		c.RootCAs = pool
	}
	if f.ClientCert() {
		if f.Cert == "" || f.Key == "" {
			return nil, fail(f.Cert+f.Key, "a client certificate needs both its certificate file and its key file")
		}
		p := &pair{files: f}
		if _, err := p.load(); err != nil {
			return nil, err
		}
		c.GetClientCertificate = p.get
	}
	return c, nil
}

// Fingerprint is a hash of what Config would read of the CA bundle now, for a caller
// that keeps a transport and has to know when the bundle changed. It's empty if f
// names none, and an error's text if it can't be read, so a bundle that goes missing
// changes it too.
func Fingerprint(f Files) string {
	if f.CA == "" {
		return ""
	}
	data, err := readPublic(f.CA, "CA bundle")
	if err != nil {
		return "error: " + err.Error()
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum)
}

// Roots is the system's roots and the CA certificates in data. On macOS the system
// verifier is asked first and these after, and on Linux they join the system bundle,
// which SSL_CERT_FILE and SSL_CERT_DIR choose. An error is words to follow "the CA
// bundle".
func Roots(data []byte) (*x509.CertPool, error) {
	certs, err := CACerts(data)
	if err != nil {
		return nil, err
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	for _, c := range certs {
		pool.AddCert(c)
	}
	return pool, nil
}

// CACerts reads a PEM bundle of CA certificates. An error is words to follow "the CA
// bundle", and never repeats what it read.
func CACerts(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	for rest := data; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		switch {
		case strings.Contains(block.Type, "PRIVATE KEY"):
			return nil, errors.New("holds a private key. A CA bundle is certificates only: take the key out, and keep it somewhere else")
		case block.Type != "CERTIFICATE":
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errors.New("has a certificate omni can't read")
		}
		if !c.IsCA {
			return nil, errors.New("has a certificate that isn't a certificate authority's. Give it the CA that signed the gateway's certificate, not the gateway's own")
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, errors.New("has no PEM certificates in it. It should have one or more blocks starting -----BEGIN CERTIFICATE-----")
	}
	return certs, nil
}

// CheckPair says why a certificate and key can't be presented together, in words to
// show that never repeat either. It returns when the certificate expires.
func CheckPair(certPEM, keyPEM []byte) (time.Time, error) {
	if err := checkKeyPEM(keyPEM); err != nil {
		return time.Time{}, err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return time.Time{}, pairError(certPEM)
	}
	if cert.Leaf == nil {
		if cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return time.Time{}, errors.New("omni can't read the client certificate")
		}
	}
	return cert.Leaf.NotAfter, nil
}

// pairError names which half X509KeyPair refused. Its own errors don't repeat what
// they read, but they aren't words for a person either.
func pairError(certPEM []byte) error {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return errors.New("the client certificate isn't a PEM certificate. It should start -----BEGIN CERTIFICATE-----")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return errors.New("omni can't read the client certificate")
	}
	return errors.New("the key doesn't go with the client certificate, or omni can't read it. Check you have the key that was made with this certificate")
}

// checkKeyPEM refuses a key omni can't use before crypto/tls is asked: one with a
// passphrase, or no key at all.
func checkKeyPEM(data []byte) error {
	block, _ := pem.Decode(data)
	switch {
	case block == nil:
		return errors.New("the key isn't a PEM private key. It should start -----BEGIN PRIVATE KEY----- or similar")
	case block.Type == "ENCRYPTED PRIVATE KEY" || block.Headers["Proc-Type"] != "":
		return errors.New("the key has a passphrase, which omni doesn't take. Save a copy without one, such as with openssl pkey -in key.pem -out plain.pem, into omni's home")
	case !strings.HasSuffix(block.Type, "PRIVATE KEY"):
		return errors.New("the key file holds something other than a private key")
	}
	return nil
}

// pair is a client certificate and key read at each handshake.
type pair struct {
	files Files
	mu    sync.Mutex
	sum   [sha256.Size]byte
	cert  *tls.Certificate
}

// get is tls.Config.GetClientCertificate. It reads both files every time, which is a
// handshake's worth of work at most, and parses them again only if they changed. An
// error ends the handshake, and is the words a person sees.
func (p *pair) get(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return p.load()
}

func (p *pair) load() (*tls.Certificate, error) {
	certPEM, err := readPublic(p.files.Cert, "client certificate")
	if err != nil {
		return nil, err
	}
	keyPEM, err := readKey(p.files.Key, p.files.KeyRoot)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	h.Write(certPEM)
	h.Write([]byte{0})
	h.Write(keyPEM)
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cert != nil && sum == p.sum {
		return p.cert, nil
	}
	if _, err := CheckPair(certPEM, keyPEM); err != nil {
		return nil, fail(p.files.Key, "%s (%s, %s)", err.Error(), p.files.Cert, p.files.Key)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fail(p.files.Key, "the key doesn't go with the client certificate (%s, %s)", p.files.Cert, p.files.Key)
	}
	p.sum, p.cert = sum, &cert
	return p.cert, nil
}

// readPublic reads a certificate or a CA bundle. Neither is secret, but a file others
// can change could make this backend trust anyone, so it's refused.
func readPublic(path, what string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, fail(path, "the %s's path has to be absolute: the daemon's folder isn't your shell's", what)
	}
	f, fi, err := open(path)
	if err != nil {
		return nil, fail(path, "omni can't read the %s at %s", what, path)
	}
	defer f.Close()
	if !fi.Mode().IsRegular() {
		return nil, fail(path, "the %s at %s isn't a file", what, path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return nil, fail(path, "others can change the %s at %s, and it says who this backend trusts: fix with chmod go-w %s", what, path, path)
	}
	return readAll(f, path, what)
}

// readKey reads a private key. It has to be in root, which every sandbox hides, after
// any link is followed, and only its owner can read it.
func readKey(path, root string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, fail(path, "the client key's path has to be absolute: the daemon's folder isn't your shell's")
	}
	if !Within(path, root) {
		return nil, fail(path, "the client key %s has to be in omni's home, such as %s, which no session can read: move it there", path, filepath.Join(root, "certs"))
	}
	f, fi, err := open(path)
	if err != nil {
		return nil, fail(path, "omni can't read the client key at %s", path)
	}
	defer f.Close()
	if !fi.Mode().IsRegular() {
		return nil, fail(path, "the client key at %s isn't a file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fail(path, "others can read the client key at %s: fix with chmod 600 %s", path, path)
	}
	return readAll(f, path, "client key")
}

// Within reports whether path is in root once both have their links followed, so a
// link in root to a key somewhere a session can read doesn't count.
func Within(path, root string) bool {
	if root == "" {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(base, real)
	return err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".."
}

func open(path string) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

func readAll(f *os.File, path, what string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, fail(path, "omni can't read the %s at %s", what, path)
	}
	if len(data) > maxFile {
		return nil, fail(path, "the %s at %s is too big to be one", what, path)
	}
	return data, nil
}
