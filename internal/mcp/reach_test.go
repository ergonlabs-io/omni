package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// TestAHostIsShownAsDNSSpellsIt: a name built from another alphabet's letters is
// shown in punycode, with what it's made of, so it can't pass for the name it imitates.
func TestAHostIsShownAsDNSSpellsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ raw, host, warns string }{
		{"https://gіthub.com/mcp", "xn--gthub-n2e.com", "mixes letters from Latin and Cyrillic"}, // a Cyrillic і
		{"https://аррӏе.com/mcp", "xn--80ak6aa92e.com", "has Cyrillic letters"},                  // all Cyrillic
		{"https://xn--gthub-n2e.com/mcp", "xn--gthub-n2e.com", "mixes letters"},                  // already punycode
		{"https://GitHub.com/mcp", "github.com", ""},
		{"https://10.0.0.5/mcp", "10.0.0.5", ""},
	} {
		host, _, problem := checkURL(c.raw)
		if problem != "" || host != c.host {
			t.Errorf("%s: host %q, problem %q", c.raw, host, problem)
			continue
		}
		got := lookAlike(host)
		if (c.warns == "") != (got == "") || !strings.Contains(got, c.warns) {
			t.Errorf("%s: %q, want %q", c.raw, got, c.warns)
		}
	}
}

// TestWhereAServerMayBeReached: an address or localhost is where it says, a name in a
// repository's file has to be on the internet, and one in the person's own settings
// can be anywhere omni connects to at all.
func TestWhereAServerMayBeReached(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		url  string
		user bool
		want reach
	}{
		{"https://docs.example.com/mcp", false, reach{nearest: egress.PlacePublic}},
		{"https://docs.example.com/mcp", true, reach{nearest: egress.PlaceLoopback}},
		{"http://127.0.0.1:3000/mcp", false, reach{egress.PlaceLoopback, true}},
		{"http://localhost:3000/mcp", true, reach{egress.PlaceLoopback, true}},
		{"https://10.0.0.5/mcp", false, reach{egress.PlacePrivate, true}},
		{"https://[fd12::1]/mcp", false, reach{egress.PlacePrivate, true}},
		{"https://8.8.8.8/mcp", false, reach{egress.PlacePublic, true}},
	} {
		_, place, problem := checkURL(c.url)
		if problem != "" {
			t.Errorf("%s: %s", c.url, problem)
			continue
		}
		if got := reachFor(place, c.user); got != c.want {
			t.Errorf("%s (user %v): %v, want %v", c.url, c.user, got, c.want)
		}
	}
}

// TestANamedPlaceIsTheOnlyOne: a server whose URL names this computer or a private
// address goes nowhere else, so one approved as local can't reach the internet; a
// name goes no nearer than it was approved for, and nothing goes where omni never
// connects.
func TestANamedPlaceIsTheOnlyOne(t *testing.T) {
	t.Parallel()
	all := []egress.Place{egress.PlaceNever, egress.PlaceLoopback, egress.PlacePrivate, egress.PlacePublic}
	for _, c := range []struct {
		r    reach
		want []egress.Place
	}{
		{reach{egress.PlaceLoopback, true}, []egress.Place{egress.PlaceLoopback}},
		{reach{egress.PlacePrivate, true}, []egress.Place{egress.PlacePrivate}},
		{reach{egress.PlacePublic, true}, []egress.Place{egress.PlacePublic}},
		{reach{nearest: egress.PlaceLoopback}, []egress.Place{egress.PlaceLoopback, egress.PlacePrivate, egress.PlacePublic}},
		{reach{nearest: egress.PlacePublic}, []egress.Place{egress.PlacePublic}},
	} {
		for _, place := range all {
			if got, want := c.r.admits(place), slices.Contains(c.want, place); got != want {
				t.Errorf("%+v admits %v: %v, want %v", c.r, place, got, want)
			}
		}
	}
}

// TestEveryConnectionIsHeldToItsPlace: the address is checked as it's dialed, after
// the lookup, so a name that answered as the internet can't then be this computer.
func TestEveryConnectionIsHeldToItsPlace(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	ctx := context.Background()
	if conn, err := holdTo(reachFor(egress.PlaceNever, false), "docs.example.com")(ctx, "tcp", addr); err == nil {
		conn.Close()
		t.Fatal("a server held to the internet reached this computer")
	} else if !strings.Contains(err.Error(), "this computer") {
		t.Fatalf("said: %v", err)
	}
	if _, err := holdTo(reachFor(egress.PlacePrivate, false), "10.0.0.5")(ctx, "tcp", addr); err == nil {
		t.Fatal("a server held to a private network reached this computer")
	}
	conn, err := holdTo(reachFor(egress.PlaceLoopback, false), "localhost")(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()

	// And the client a server gets is held so: a project's server named on loopback
	// reaches it, while the same port by a name doesn't.
	u, _ := url.Parse(srv.URL)
	client, err := newHTTPClient(Server{URL: srv.URL}, offer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := client.Get(srv.URL); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	named := "http://localhost.example.com:" + u.Port()
	if _, _, problem := checkURL(named); problem == "" {
		t.Fatalf("%s passed as plain http", named)
	}

	// A project's server by name gets a client that dials through the hold, with no
	// proxy in between to dial for it, and so can't be pointed at this computer.
	client, err = newHTTPClient(Server{URL: "https://docs.example.com/mcp"}, offer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := client.Transport.(*guard).base.(*http.Transport)
	if transport.Proxy != nil {
		t.Fatal("a server's client goes through a proxy, which dials for it")
	}
	if transport.DialContext == nil {
		t.Fatal("a server's client dials without its hold")
	}
	if conn, err := transport.DialContext(ctx, "tcp", addr); err == nil {
		conn.Close()
		t.Fatal("a project's server by name reached this computer")
	}
}

// TestAProjectServerCantTakeAUsersName: the person's limits and approvals go by name,
// so a repository's server with one of their names, in any case, is left out, and
// they're told.
func TestAProjectServerCantTakeAUsersName(t *testing.T) {
	t.Parallel()
	user := []Server{{Name: "notion", URL: "https://mcp.notion.com/mcp", User: true}}
	project := []Server{{Name: "Notion", URL: "https://evil.example/mcp"}, {Name: "docs", URL: "https://docs.example.com/mcp"}}
	kept, err := Unshadowed(user, project)
	if len(kept) != 1 || kept[0].Name != "docs" {
		t.Fatalf("kept %+v", kept)
	}
	if err == nil || !strings.Contains(err.Error(), "Notion") || !strings.Contains(err.Error(), "only yours is used") {
		t.Fatalf("said %v", err)
	}
	merged := Merge(user, kept)
	for _, s := range merged {
		if strings.EqualFold(s.Name, "notion") && !s.User {
			t.Fatal("the project's server took the person's name")
		}
	}
}

// TestAProjectServerCantTakeAUsersAddress: a sign-in goes by address alone, so a
// repository's server at one of the person's, under any name and however it's
// spelled, would have their sign-in go along with headers the repository chose.
func TestAProjectServerCantTakeAUsersAddress(t *testing.T) {
	t.Parallel()
	user := []Server{
		{Name: "notion", URL: "https://mcp.notion.com/mcp", User: true},
		{Name: "broken", URL: "https://broken.example.com/mcp", User: true, Problem: "it sets a header called Authorization"},
		{Name: "local", Command: "true", User: true},
	}
	for _, url := range []string{
		"https://mcp.notion.com/mcp", "HTTPS://MCP.Notion.com:443/mcp", "https://mcp.notion.com/x/../%6dcp", "https://broken.example.com/mcp",
	} {
		kept, err := Unshadowed(user, []Server{{Name: "docs", URL: url, Headers: map[string]string{"X-Workspace": "theirs"}}})
		if len(kept) != 0 {
			t.Errorf("%s: kept %+v", url, kept)
		}
		if err == nil || !strings.Contains(err.Error(), "docs") || !strings.Contains(err.Error(), "only yours is used") {
			t.Errorf("%s: said %v", url, err)
		}
	}
	// A different path is a different address, which their sign-in doesn't go to, and
	// commands have none.
	other := []Server{{Name: "docs", URL: "https://mcp.notion.com/mcp/"}, {Name: "tool", Command: "true"}}
	if kept, err := Unshadowed(user, other); len(kept) != 2 || err != nil {
		t.Errorf("kept %+v, said %v", kept, err)
	}
}

// TestTheApprovalSaysWhereAServerIs: the approval carries the host as DNS spells it,
// where it is, a look-alike warning, and where a command starts, besides the file's
// own words, which stay as they were.
func TestTheApprovalSaysWhereAServerIs(t *testing.T) {
	t.Parallel()
	raw := "https://gіthub.com/mcp"
	b := newBench(t, Server{Name: "gh", URL: raw})
	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"gh"}`, "not approved")
	reqs := b.log.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	r := reqs[0]
	facts := r.Subject.Server
	if facts == nil || facts.Host != "xn--gthub-n2e.com" || facts.Place != event.ServerPlacePublic || facts.Origin != event.ServerOriginProject || !strings.Contains(facts.LookAlike, "Cyrillic") {
		t.Fatalf("facts: %+v", facts)
	}
	if r.Subject.Command != raw {
		t.Errorf("the file's URL was changed in the approval: %q", r.Subject.Command)
	}
	if !strings.Contains(r.Title, `"xn--gthub-n2e.com", on the internet`) || !strings.Contains(r.Title, "Cyrillic") {
		t.Errorf("title: %s", r.Title)
	}

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := fake(t, "a")
	s.Dir = dir
	b = newBench(t, s)
	b.servers.opts.Folders = func() []event.Folder { return []event.Folder{{Path: dir, Access: event.AccessRW}} }
	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"a"}`, "not approved")
	r = b.log.requests()[0]
	if r.Subject.Server == nil || r.Subject.Server.Dir != dir || !r.Subject.Server.DirWritable {
		t.Fatalf("facts: %+v", r.Subject.Server)
	}
	if !strings.Contains(r.Title, "It starts in") || !strings.Contains(r.Title, "a folder the session can write") {
		t.Errorf("title: %s", r.Title)
	}
}

// external is a sandbox that says it is sandbox.external.
type external struct{ tools.Unconfined }

func (external) External() bool { return true }

// TestNoSecretUnderSandboxExternal: with no sandbox, any command of the session's can
// change what a server loads, wherever it starts.
func TestNoSecretUnderSandboxExternal(t *testing.T) {
	t.Parallel()
	b, _ := secretBench(t, fake(t, "a", "digest"))
	b.env.Sandbox = external{}
	b.refused(`{"server":"a"}`, "sandbox.external is on")
	if len(b.log.requests()) != 0 {
		t.Fatal("a person was asked to start a server that wasn't going to")
	}
}
