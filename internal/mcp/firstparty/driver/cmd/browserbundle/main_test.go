package main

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
	if err := verifySignature(p.NPM.KeyID, p.NPM.Key, l, []signature{{KeyID: p.NPM.KeyID, Sig: pinnedSig}}); err != nil {
		t.Fatal(err)
	}
	changed := l
	changed.Integrity = strings.Replace(l.Integrity, "B", "C", 1)
	if err := verifySignature(p.NPM.KeyID, p.NPM.Key, changed, []signature{{KeyID: p.NPM.KeyID, Sig: pinnedSig}}); err == nil {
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
	forged := []signature{{KeyID: p.NPM.KeyID, Sig: base64.StdEncoding.EncodeToString(sig)}}
	if err := verifySignature(p.NPM.KeyID, p.NPM.Key, l, forged); err == nil {
		t.Error("a signature by another key, under the pinned key's ID, verified")
	}
	// The same signature is good against its own key, so the check above failed for
	// the right reason.
	der, err := x509.MarshalPKIXPublicKey(&other.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifySignature(p.NPM.KeyID, base64.StdEncoding.EncodeToString(der), l, forged); err != nil {
		t.Errorf("own key: %v", err)
	}
	if err := verifySignature(p.NPM.KeyID, p.NPM.Key, l, nil); err == nil {
		t.Error("no signature verified")
	}
}

func TestCooldown(t *testing.T) {
	published := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	r := driver.Release{Version: "1.2.3", Published: published}
	if err := cooled("x", r, 7, published.Add(6*24*time.Hour)); err == nil {
		t.Error("a 6-day-old release passed a 7-day cooldown")
	}
	if err := cooled("x", r, 7, published.Add(7*24*time.Hour)); err != nil {
		t.Errorf("a 7-day-old release: %v", err)
	}
	r.SecurityFix = "GHSA-xxxx-xxxx-xxxx"
	if err := cooled("x", r, 7, published.Add(time.Hour)); err != nil {
		t.Errorf("a security fix was held back: %v", err)
	}
}
