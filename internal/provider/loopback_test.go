package provider

import "testing"

// Host names are case-insensitive, so LOCALHOST is loopback like localhost.
func TestLoopbackHostNamesIgnoreCase(t *testing.T) {
	for host, want := range map[string]bool{"localhoſt": false, "localhost": true, "LOCALHOST": true, "LocalHost": true, "127.0.0.1": true, "::1": true, "example.com": false} {
		if got := isLoopback(host); got != want {
			t.Errorf("isLoopback(%q) = %v, want %v", host, got, want)
		}
	}
}
