package nodebundle

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"time"
)

type Signature struct {
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

// VerifySignature trusts only pinned keys valid when the pinned package was
// published. An expiry equal to publication is already expired. No keys are fetched.
func VerifySignature(keys []Key, l Locked, published time.Time, sigs []Signature) error {
	if published.IsZero() {
		return fmt.Errorf("%s has no pinned publish time", l.Name)
	}
	digest := sha256.Sum256([]byte(l.Name + "@" + l.Version + ":" + l.Integrity))
	for _, k := range keys {
		if k.KeyType != "ecdsa-sha2-nistp256" || k.Scheme != "ecdsa-sha2-nistp256" {
			return fmt.Errorf("unsupported pinned registry key %s", k.KeyID)
		}
		der, err := base64.StdEncoding.DecodeString(k.Key)
		if err != nil {
			return fmt.Errorf("pinned registry key %s: %w", k.KeyID, err)
		}
		parsed, err := x509.ParsePKIXPublicKey(der)
		if err != nil {
			return fmt.Errorf("pinned registry key %s: %w", k.KeyID, err)
		}
		pub, ok := parsed.(*ecdsa.PublicKey)
		if !ok || pub.Curve != elliptic.P256() {
			return fmt.Errorf("pinned registry key %s isn't ECDSA P-256", k.KeyID)
		}
		if k.Expires != nil && !k.Expires.After(published) {
			continue
		}
		for _, s := range sigs {
			if s.KeyID != k.KeyID {
				continue
			}
			sig, err := base64.StdEncoding.DecodeString(s.Sig)
			if err == nil && ecdsa.VerifyASN1(pub, digest[:], sig) {
				return nil
			}
		}
	}
	return fmt.Errorf("%s %s has no valid registry signature by a pinned key valid at publication", l.Name, l.Version)
}
