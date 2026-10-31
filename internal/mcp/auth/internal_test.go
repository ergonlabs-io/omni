package auth

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ScratchKeychain is the macOS keychain, in one file a test made.
func ScratchKeychain(tool, path string) Keychain { return &macKeychain{tool: tool, path: path} }

// FakeTool is a macOS keychain whose tool is a script that records its arguments and
// stdin, prints what it was given as an error, and fails.
func FakeTool(t *testing.T, dir, args, stdin string) Keychain {
	t.Helper()
	script := filepath.Join(dir, "tool")
	body := "#!/bin/sh\necho \"$@\" > " + args + "\ncat > " + stdin + "\ncat " + stdin + " >&2\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return &macKeychain{tool: script}
}

func TestFakeSecretServiceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "secret-tool")
	body := `#!/bin/sh
store="` + dir + `/item-$5"
case "$1" in
store) file="` + dir + `/item-$6"; cat > "$file" ;;
lookup) file="` + dir + `/item-$5"; [ -f "$file" ] || exit 1; cat "$file" ;;
clear) file="` + dir + `/item-$5"; [ -f "$file" ] || exit 1; rm -f "$file" ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	k := &secretService{tool: script}
	if _, err := k.Get("x"); err != ErrNoItem {
		t.Fatalf("%v", err)
	}
	if err := k.Put("x", "value"); err != nil {
		t.Fatal(err)
	}
	if got, err := k.Get("x"); err != nil || got != "value" {
		t.Fatalf("%q, %v", got, err)
	}
	if err := k.Delete("x"); err != nil {
		t.Fatal(err)
	}
	if err := k.Delete("x"); err != ErrNoItem {
		t.Fatalf("%v", err)
	}
}

func TestClassifyAddresses(t *testing.T) {
	for addr, want := range map[string]reach{
		"8.8.8.8": reachPublic, "2606:4700::1111": reachPublic,
		"10.0.0.1": reachPrivate, "172.16.0.1": reachPrivate, "192.168.1.1": reachPrivate, "100.64.0.1": reachPrivate, "fd12::1": reachPrivate,
		"127.0.0.1": reachLoopback, "::1": reachLoopback, "::ffff:127.0.0.1": reachLoopback,
	} {
		got, ok := classify(netip.MustParseAddr(addr))
		if !ok || got != want {
			t.Errorf("%s = %v, %v", addr, got, ok)
		}
	}
	for _, addr := range []string{
		"169.254.169.254", "fe80::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "fd00:ec2::254", "::ffff:169.254.169.254", "64:ff9b::a9fe:a9fe", "0.1.2.3",
	} {
		if _, ok := classify(netip.MustParseAddr(addr)); ok {
			t.Errorf("%s must never be reached", addr)
		}
	}
}

func TestControlHoldsRequestsToTheServersOwnNetwork(t *testing.T) {
	for _, c := range []struct {
		limit reach
		addr  string
		ok    bool
	}{
		{reachPublic, "8.8.8.8:443", true},
		{reachPublic, "10.0.0.1:443", false},
		{reachPublic, "127.0.0.1:443", false},
		{reachPublic, "[::1]:443", false},
		{reachPublic, "169.254.169.254:80", false},
		{reachPrivate, "10.0.0.1:443", true},
		{reachPrivate, "127.0.0.1:443", false},
		{reachPrivate, "169.254.169.254:80", false},
		{reachLoopback, "127.0.0.1:443", true},
		{reachLoopback, "10.0.0.1:443", true},
		{reachLoopback, "169.254.169.254:80", false},
	} {
		err := c.limit.control("tcp", c.addr, nil)
		if (err == nil) != c.ok {
			t.Errorf("%v to %s: %v", c.limit, c.addr, err)
		}
	}
}

// A public server's metadata can name a loopback address over https, which passes
// the URL check. The dial is what stops it.
func TestFetcherRefusesAnAddressAtConnect(t *testing.T) {
	f := newFetcher(reachPublic)
	var doc map[string]any
	_, err := f.get(t.Context(), "https://127.0.0.1:9/x", &doc)
	if err == nil || !strings.Contains(err.Error(), "can't send omni") {
		t.Fatalf("%v", err)
	}
	if _, err := f.endpoint("http://127.0.0.1:9/x", "thing"); err == nil {
		t.Fatal("a public server can't use plain http, even to loopback")
	}
}

func TestChallengeParsing(t *testing.T) {
	for name, c := range map[string]struct {
		fields []string
		want   challenge
	}{
		"plain":      {[]string{`Bearer resource_metadata="https://a/b", scope="x y"`}, challenge{resourceMetadata: "https://a/b", scopes: []string{"x", "y"}}},
		"case":       {[]string{`bearer Resource_Metadata="https://a/b"`}, challenge{resourceMetadata: "https://a/b"}},
		"unquoted":   {[]string{`Bearer error=insufficient_scope, scope=x`}, challenge{err: "insufficient_scope", scopes: []string{"x"}}},
		"comma":      {[]string{`Bearer realm="a, b", error="invalid_token"`}, challenge{err: "invalid_token"}},
		"escape":     {[]string{`Bearer realm="a\"b", scope="x"`}, challenge{scopes: []string{"x"}}},
		"two fields": {[]string{`Basic realm="x"`, `Bearer scope="y"`}, challenge{scopes: []string{"y"}}},
		"after":      {[]string{`Bearer scope="y", Basic realm="x", scope="z"`}, challenge{scopes: []string{"y"}}},
		"before":     {[]string{`Digest realm="x", scope="z", Bearer scope="y"`}, challenge{scopes: []string{"y"}}},
		"other":      {[]string{`Basic realm="x"`}, challenge{}},
		"bad scope":  {[]string{`Bearer scope="ok bad\"quote"`}, challenge{scopes: []string{"ok"}}},
	} {
		t.Run(name, func(t *testing.T) {
			got := parseChallenge(c.fields)
			if got.resourceMetadata != c.want.resourceMetadata || got.err != c.want.err || !slices.Equal(got.scopes, c.want.scopes) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func FuzzParseChallenge(f *testing.F) {
	f.Add(`Bearer resource_metadata="https://a/b", scope="x y"`)
	f.Add(`Bearer "`)
	f.Add(`,,,=,"\`)
	f.Fuzz(func(t *testing.T, s string) { parseChallenge([]string{s}) })
}

func TestIssuerPlaces(t *testing.T) {
	f := newFetcher(reachPublic)
	u, _ := f.endpoint("https://auth.example.com/tenant1", "x")
	want := []string{
		"https://auth.example.com/.well-known/oauth-authorization-server/tenant1",
		"https://auth.example.com/.well-known/openid-configuration/tenant1",
		"https://auth.example.com/tenant1/.well-known/openid-configuration",
	}
	if got := issuerPlaces(u); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	u, _ = f.endpoint("https://auth.example.com", "x")
	want = []string{
		"https://auth.example.com/.well-known/oauth-authorization-server",
		"https://auth.example.com/.well-known/openid-configuration",
	}
	if got := issuerPlaces(u); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestReachOfLiterals(t *testing.T) {
	ctx := context.Background()
	for host, want := range map[string]reach{"127.0.0.1": reachLoopback, "localhost": reachLoopback, "10.1.1.1": reachPrivate, "8.8.8.8": reachPublic} {
		if got := reachOf(ctx, host); got != want {
			t.Errorf("%s = %v", host, got)
		}
	}
}

func TestPartial(t *testing.T) {
	if got := partial([]byte("abc tok"), []byte("token")); got != 3 {
		t.Fatalf("%d", got)
	}
	if got := partial([]byte("abc\n\n"), []byte("token")); got != 0 {
		t.Fatalf("%d", got)
	}
}
