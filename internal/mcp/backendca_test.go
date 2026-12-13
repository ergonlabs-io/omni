package mcp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/clientcert"
	"github.com/ergonlabs-io/omni/internal/clientcert/certtest"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// A backend's CA bundle is that backend's alone. An MCP server at the same address,
// reached after the backend has connected, still has to be trusted by this machine.
func TestABackendsCAIsntTrustedByAnMCPConnection(t *testing.T) {
	t.Parallel()
	ca := certtest.NewCA(t, "a backend's private ca")
	srv := certtest.Serve(t, ca, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[{"id":"m"}]}`)
	}))
	files := clientcert.Files{CA: certtest.Write(t, filepath.Join(t.TempDir(), "ca.pem"), ca.PEM, 0o644)}
	p, err := provider.NewAnthropic(provider.Options{BaseURL: srv.URL, APIKey: "not-a-real-key", TLS: files})
	if err != nil {
		t.Fatal(err)
	}
	if got := provider.Probe(context.Background(), p, ""); !got.Listed {
		t.Fatalf("the backend didn't reach it: %+v", got)
	}

	c, err := newHTTPClient(Server{URL: srv.URL}, offer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(srv.URL + "/mcp")
	if err == nil {
		resp.Body.Close()
		t.Fatal("an MCP connection trusts the backend's CA")
	}
	var unverified *tls.CertificateVerificationError
	if !errors.As(err, &unverified) {
		t.Fatalf("%v", err)
	}
}
