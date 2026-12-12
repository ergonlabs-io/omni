//go:build unix

package testenv

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/relay"
)

func TestRelayTLS(t *testing.T) {
	r := RelayTLS(t)
	origin, roots, caPath := r.Origin, r.Roots, r.CAFile
	pem, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal(err)
	}
	fromFile := x509.NewCertPool()
	if !fromFile.AppendCertsFromPEM(pem) || !fromFile.Equal(roots) {
		t.Fatal("CA PEM and returned roots differ")
	}
	key, err := identity.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if c, err := relay.Dial(ctx, origin, key, relay.DialOptions{}); err == nil {
		c.Close()
		t.Fatal("system roots trusted a throwaway CA")
	} else if !strings.Contains(err.Error(), "failed to verify certificate") {
		// The websocket library doesn't wrap the TLS error, and each system words why
		// it refused in its own way.
		t.Fatalf("want a TLS verification failure, got %v", err)
	}
	c, err := relay.Dial(ctx, origin, key, relay.DialOptions{TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"127.0.0.1", "localhost"} {
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: time.Second}, Config: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: name}}
		conn, err := d.DialContext(ctx, "tcp", strings.TrimPrefix(origin, "wss://"))
		if err != nil {
			t.Fatalf("certificate for %s: %v", name, err)
		}
		conn.Close()
	}
	if roots.Equal(RelayTLS(t).Roots) {
		t.Fatal("two relays reused a CA")
	}
}
