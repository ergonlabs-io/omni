package egress

import "testing"

func TestOnlyANamedHostNoOneShutIsAskable(t *testing.T) {
	r := NewRules()
	r.Answer("shut.example:443", false)
	r.Answer("open.example:443", true)
	for hp, want := range map[string]bool{
		"example.com:443":   true,
		"example.com:8080":  true,
		"shut.example:443":  false,
		"open.example:443":  false,
		"127.0.0.1:443":     false,
		"[::1]:443":         false,
		"localhost:80":      false,
		"printer.local:80":  false,
		"intranet:80":       false,
		"Example.com:443":   false,
		"example.com":       false,
		"example.com:0443":  false,
		"example.com:70000": false,
		"0x7f.1:443":        false,
		"10.1:443":          false,
		"a.b.0:443":         false,
	} {
		if got := r.Askable(hp); got != want {
			t.Errorf("%s: %v, want %v", hp, got, want)
		}
	}
}
