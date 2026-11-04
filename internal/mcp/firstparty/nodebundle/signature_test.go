package nodebundle_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

// The registry's signature over playwright-core 1.64.1, as its packument had it when
// it was pinned. It checks the pinned key against a real signature, offline.
const pinnedSig = "MEUCIEy7ciU53V1ZZJIkZvHIGATvtyEPLUleM1JWQxeFRlu4AiEArrd3bWuynItY0FVNEtlpIlAYVToI3blY/GyCM9kQI9s="

func pinnedPackage(t *testing.T) driver.Locked {
	t.Helper()
	locked, err := driver.CheckLockfile(driver.Lockfile, driver.Package, driver.Pinned())
	if err != nil {
		t.Fatal(err)
	}
	return locked[0]
}

func TestPinnedKeyVerifiesTheRegistrysSignature(t *testing.T) {
	p := driver.Pinned()
	l := pinnedPackage(t)
	if l.Version != "1.64.1" {
		t.Skipf("the fixture is for 1.64.1, and %s is pinned", l.Version)
	}
	if err := nodebundle.VerifySignature(p.NPM.Keys, l, p.NPM.Packages[l.Name].Published, []nodebundle.Signature{{KeyID: p.NPM.Keys[1].KeyID, Sig: pinnedSig}}); err != nil {
		t.Fatal(err)
	}
	changed := l
	changed.Integrity = strings.Replace(l.Integrity, "B", "C", 1)
	if err := nodebundle.VerifySignature(p.NPM.Keys, changed, p.NPM.Packages[l.Name].Published, []nodebundle.Signature{{KeyID: p.NPM.Keys[1].KeyID, Sig: pinnedSig}}); err == nil {
		t.Error("a signature verified for a different integrity")
	}
}

func TestSignatureByAnotherKeyDoesntCount(t *testing.T) {
	p := driver.Pinned()
	l := pinnedPackage(t)
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(l.Name + "@" + l.Version + ":" + l.Integrity))
	sig, err := ecdsa.SignASN1(rand.Reader, other, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	forged := []nodebundle.Signature{{KeyID: p.NPM.Keys[1].KeyID, Sig: base64.StdEncoding.EncodeToString(sig)}}
	if err := nodebundle.VerifySignature(p.NPM.Keys, l, p.NPM.Packages[l.Name].Published, forged); err == nil {
		t.Error("a signature by another key, under the pinned key's ID, verified")
	}
	// The same signature is good against its own key, so the check above failed for
	// the right reason.
	der, err := x509.MarshalPKIXPublicKey(&other.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := nodebundle.VerifySignature([]nodebundle.Key{{KeyID: p.NPM.Keys[1].KeyID, Key: base64.StdEncoding.EncodeToString(der), KeyType: "ecdsa-sha2-nistp256", Scheme: "ecdsa-sha2-nistp256"}}, l, p.NPM.Packages[l.Name].Published, forged); err != nil {
		t.Errorf("own key: %v", err)
	}
	if err := nodebundle.VerifySignature(p.NPM.Keys, l, p.NPM.Packages[l.Name].Published, nil); err == nil {
		t.Error("no signature verified")
	}
}

// accepts was published while npm's retired key was still current. The signature
// signs the package identity/integrity; the separate pinned publish time gates expiry.
func TestKeyExpiryAtPublication(t *testing.T) {
	p := driver.Pinned()
	l := nodebundle.Locked{Name: "accepts", Version: "2.0.0", Integrity: "sha512-5cvg6CtKwfgdmVqY1WIiXKc3Q1bkRqGLi+2W/6ao+6Y7gu/RCwRuAhGEzh5B4KlszSuTLgZYuqFqo5bImjNKng=="}
	old := nodebundle.Signature{KeyID: "SHA256:jl3bwswu80PjjokCgh0o2w5c2U4LhQAE57gj9cz1kzA", Sig: "MEQCIHZ5Tos5rXzEAFqfbQFQQnIMCWmZaFBfDC5jeAVLg5JLAiAJ/hw3cOeKl5XZw6D1Y2zRzrfk1sdXq9vPmSR+ToHu+g=="}
	published, err := time.Parse(time.RFC3339Nano, "2024-08-31T15:50:05.694Z")
	if err != nil {
		t.Fatal(err)
	}
	expiry, err := time.Parse(time.RFC3339, "2025-01-29T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		pub  time.Time
		sigs []nodebundle.Signature
		pass bool
	}{
		{"before expiry", published, []nodebundle.Signature{old}, true},
		{"at expiry", expiry, []nodebundle.Signature{old}, false},
		{"after expiry", expiry.Add(time.Second), []nodebundle.Signature{old}, false},
		{"unknown key", published, []nodebundle.Signature{{KeyID: "unknown", Sig: old.Sig}}, false},
		{"invalid signature", published, []nodebundle.Signature{{KeyID: old.KeyID, Sig: "AAAA"}}, false},
		{"no signatures", published, nil, false},
		{"invalid then valid", published, []nodebundle.Signature{{KeyID: old.KeyID, Sig: "AAAA"}, old}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := nodebundle.VerifySignature(p.NPM.Keys, l, c.pub, c.sigs)
			if (err == nil) != c.pass {
				t.Fatalf("pass=%v, err=%v", c.pass, err)
			}
		})
	}
}
