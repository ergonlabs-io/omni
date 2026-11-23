package relay

import "testing"

func TestLoopbackListenIgnoresCase(t *testing.T) {
	for addr, want := range map[string]bool{"localhoſt:80": false, "localhost:80": true, "LOCALHOST:80": true, "127.0.0.1:80": true, ":80": false, "example.com:80": false} {
		if got := isLoopbackListen(addr); got != want {
			t.Errorf("isLoopbackListen(%q) = %v, want %v", addr, got, want)
		}
	}
}
