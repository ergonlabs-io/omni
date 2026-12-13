package main

import "testing"

func TestGatewayCertsFlagsAreRead(t *testing.T) {
	t.Parallel()
	f, err := parseGatewayFlags([]string{"certs", "acme", "--ca", "/c/ca.pem", "--cert=/c/me.pem", "--cert-key", "/c/me.key", "--no-ca", "--no-cert"})
	if err != nil {
		t.Fatal(err)
	}
	if f.ca != "/c/ca.pem" || f.cert != "/c/me.pem" || f.certKey != "/c/me.key" || !f.noCA || !f.noCert || len(f.words) != 2 {
		t.Fatalf("%+v", f)
	}
}
