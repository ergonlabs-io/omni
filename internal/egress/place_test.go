package egress

import (
	"net/netip"
	"testing"
)

// TestPlaceOf: where an address is agrees with Public, and nothing that carries a
// metadata address, in any form, is anywhere omni connects to.
func TestPlaceOf(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]Place{
		"8.8.8.8":                PlacePublic,
		"2606:4700::1111":        PlacePublic,
		"127.0.0.1":              PlaceLoopback,
		"::1":                    PlaceLoopback,
		"::ffff:127.0.0.1":       PlaceLoopback,
		"10.1.2.3":               PlacePrivate,
		"192.168.1.1":            PlacePrivate,
		"100.101.1.2":            PlacePrivate,
		"::ffff:100.101.1.2":     PlacePrivate,
		"::ffff:8.8.8.8":         PlacePublic,
		"fd12::1":                PlacePrivate,
		"169.254.169.254":        PlaceNever,
		"::ffff:169.254.169.254": PlaceNever,
		"64:ff9b::a9fe:a9fe":     PlaceNever,
		"2002:a9fe:a9fe::":       PlaceNever,
		"fd00:ec2::254":          PlaceNever,
		"100.100.100.200":        PlaceNever,
		"168.63.129.16":          PlaceNever,
		"fe80::1":                PlaceNever,
		"0.0.0.0":                PlaceNever,
		"::":                     PlaceNever,
		"224.0.0.1":              PlaceNever,
		"192.0.2.1":              PlaceNever,
	} {
		if got := PlaceOf(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
}
