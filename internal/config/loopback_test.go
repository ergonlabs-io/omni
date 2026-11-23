package config

import "testing"

func TestLoopbackAddrsIgnoreCase(t *testing.T) {
	for addr, want := range map[string]bool{"localhost:80": true, "LOCALHOST:80": true, "LocalHost": true, "[::1]:80": true, "example.com:80": false} {
		if got := isLoopbackAddr(addr); got != want {
			t.Errorf("isLoopbackAddr(%q) = %v, want %v", addr, got, want)
		}
	}
}
