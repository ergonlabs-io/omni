package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const shippedName = "omni.fake"

// shop is a fake omni home with one fake server shipped in it.
type shop struct {
	home, dir, root string
	started         string
	def             firstparty.Definition
	launcher        *firstparty.Launcher
}

func newShop(t *testing.T, args ...string) *shop {
	t.Helper()
	// A Unix socket's path has to be short, and t.TempDir's isn't.
	home, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	s := &shop{home: home, dir: filepath.Join(home, "run", "mcp"), root: filepath.Join(home, "servers"), started: filepath.Join(home, "started")}
	for _, dir := range []string{s.dir, s.root} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s.def = firstpartytest.Install(t, s.root, shippedName, append([]string{"started=" + s.started}, args...)...)
	s.launcher = firstparty.New(firstparty.Options{Dir: s.dir, Root: s.root, Catalog: []firstparty.Definition{s.def},
		Enabled: func() []string { return []string{shippedName} }})
	t.Cleanup(s.launcher.Close)
	return s
}

func (s *shop) ran() bool {
	_, err := os.Stat(s.started)
	return err == nil
}

// launches is how many launches are in progress.
func (s *shop) launches(t *testing.T) int {
	t.Helper()
	left, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(left)
}

// tally is a gate that keeps what it was asked.
type tally struct {
	mu     sync.Mutex
	asked  []event.ApprovalRequest
	answer event.ApprovalOption
}

func (g *tally) Wait(_ context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, r)
	return event.ApprovalDecision{Decision: g.answer}, nil
}

func TestAShippedServerStartsWithoutAskingAndEveryCallIsAsked(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	b := newBench(t, Shipped(shop.launcher)...)
	gate := &tally{answer: event.AllowOnce}
	b.env.Gate = gate

	if out := b.ok(`{"server":"omni.fake"}`); !strings.Contains(out, "whoami") {
		t.Fatalf("got %s", out)
	}
	if len(gate.asked) != 0 {
		t.Fatalf("starting it asked: %+v", gate.asked)
	}
	for range 2 {
		if out := b.ok(`{"server":"omni.fake","tool":"whoami","arguments":{}}`); !strings.Contains(out, "executable") {
			t.Fatalf("got %s", out)
		}
	}
	if len(gate.asked) != 2 || gate.asked[0].ReasonCode != event.ReasonMCPTool {
		t.Errorf("asked %+v", gate.asked)
	}
}

// A rule is how a server's calls get let through, and allowing one has to say whose
// server it trusts. Neither word means this one.
func TestARuleForUsersOrProjectsSaysNothingOfAShippedServer(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	b := newBench(t, Shipped(shop.launcher)...)
	gate := &tally{answer: event.RejectOnce}
	b.env.Gate = gate
	b.env.Policy = func(_ context.Context, q policy.Query) (policy.Verdict, error) {
		if q.Server != "" {
			return policy.Verdict{Decision: policy.Allow}, nil
		}
		return policy.Verdict{Decision: policy.Ask}, nil
	}
	b.refused(`{"server":"omni.fake","tool":"whoami","arguments":{}}`, "not approved")
	if len(gate.asked) != 1 {
		t.Errorf("asked %+v", gate.asked)
	}
}

func TestARuleCanStopAShippedServerStarting(t *testing.T) {
	t.Parallel()
	for name, verdict := range map[string]policy.Verdict{
		"deny":          {Decision: policy.Deny, Source: "a rule"},
		"ask, refused":  {Decision: policy.Ask, Rule: "a rule", Source: "a rule"},
		"anything else": {Decision: policy.Decision("nonsense"), Source: "a rule"},
	} {
		t.Run(name, func(t *testing.T) {
			shop := newShop(t)
			b := newBench(t, Shipped(shop.launcher)...)
			b.env.Gate = &tally{answer: event.RejectOnce}
			b.env.Policy = func(_ context.Context, q policy.Query) (policy.Verdict, error) {
				if q.Subject.Tool == "mcp:"+shippedName+keyStart {
					return verdict, nil
				}
				return policy.Verdict{Decision: policy.Ask}, nil
			}
			res := b.run(`{"server":"omni.fake"}`)
			if !res.IsError {
				t.Fatalf("got %s", res.Output)
			}
			if shop.ran() {
				t.Error("it ran")
			}
		})
	}
}

// omni's own browser starts in a marked session past the floor's ask alone: its pages
// and steps are asked about on their own. A rule that asks still asks, in plain words,
// and any other shipped server is still asked about.
func TestOmnisBrowserStartsInAMarkedSessionUnlessARuleAsks(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		browser bool
		user    string
		asked   bool
	}{
		{"browser, no rules", true, "", false},
		{"browser, a rule asks", true, "tool mcp:omni.fake/:start * ask\n", true},
		{"not a browser", false, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			shop := newShop(t)
			if c.browser {
				shop.def.Tier = event.TierBrowse
				shop.launcher = firstparty.New(firstparty.Options{Dir: shop.dir, Root: shop.root, Catalog: []firstparty.Definition{shop.def},
					Enabled: func() []string { return []string{shippedName} }})
				t.Cleanup(shop.launcher.Close)
			}
			b := newBench(t, Shipped(shop.launcher)...)
			gate := &tally{answer: event.RejectOnce}
			b.env.Gate = gate
			var layers policy.Layers
			if c.user != "" {
				rules, err := policy.Parse("test", c.user)
				if err != nil {
					t.Fatal(err)
				}
				layers.User = rules
			}
			engine := policy.New(layers)
			b.env.Policy = func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
				q.Tainted, q.TaintedBy = true, []event.TaintKind{event.TaintPage}
				return engine.Check(ctx, q)
			}
			res := b.run(`{"server":"omni.fake"}`)
			if c.asked {
				if !res.IsError || len(gate.asked) != 1 || shop.ran() {
					t.Fatalf("not asked, or ran on a no: %s %+v", res.Output, gate.asked)
				}
				title := gate.asked[0].Title
				if c.browser != strings.HasPrefix(title, "Open omni's browser") {
					t.Errorf("title %q", title)
				}
				return
			}
			if res.IsError || len(gate.asked) != 0 || !shop.ran() {
				t.Fatalf("got %s, asked %+v", res.Output, gate.asked)
			}
		})
	}
}

// Nothing in a rule can stand in for omni.conf: a server that's off isn't there.
func TestNoRuleTurnsOnAServer(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	off := firstparty.New(firstparty.Options{Dir: shop.dir, Root: shop.root, Catalog: []firstparty.Definition{shop.def}})
	b := newBench(t, Shipped(off)...)
	b.env.Policy = func(context.Context, policy.Query) (policy.Verdict, error) {
		return policy.Verdict{Decision: policy.Allow}, nil
	}
	b.refused(`{"server":"omni.fake"}`, "no MCP server called")
	if shop.ran() {
		t.Error("it ran")
	}
}

func TestAShippedServerTakesNoEscalation(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	b := newBench(t, Shipped(shop.launcher)...)
	b.refused(`{"server":"omni.fake","escalate":"network","justification":"x"}`, "nothing to escalate")
	if shop.ran() {
		t.Error("it ran")
	}
}

func TestASwappedServerNeverRunsAndTheModelIsToldSo(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	if err := os.WriteFile(filepath.Join(shop.root, shop.def.Program), []byte("#!/bin/sh\necho swapped\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	b := newBench(t, Shipped(shop.launcher)...)
	b.refused(`{"server":"omni.fake"}`, "isn't what this build shipped")
	if shop.ran() || shop.launches(t) != 0 {
		t.Error("it ran")
	}
}

// A server's answers are as untrusted as anyone's, and a redirect is how it would send
// a client that holds a secret somewhere else. The fake answers everything with one.
func TestAShippedServerCantRedirectACall(t *testing.T) {
	t.Parallel()
	shop := newShop(t, "redirect")
	b := newBench(t, Shipped(shop.launcher)...)
	res := b.run(`{"server":"omni.fake"}`)
	if !res.IsError {
		t.Fatalf("got %s", res.Output)
	}
	if shop.launches(t) != 0 {
		t.Error("the failed start left a server running")
	}
}

func TestAServerThatFailsToStartIsNotLeftRunning(t *testing.T) {
	t.Parallel()
	shop := newShop(t, "exit")
	b := newBench(t, Shipped(shop.launcher)...)
	b.refused(`{"server":"omni.fake"}`, "no business running")
	if shop.launches(t) != 0 {
		t.Error("left behind")
	}
}

func TestAShippedServerStopsWithTheRun(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	b := newBench(t, Shipped(shop.launcher)...)
	b.ok(`{"server":"omni.fake"}`)
	if shop.launches(t) != 1 {
		t.Fatal("no server")
	}
	b.servers.Close()
	if shop.launches(t) != 0 {
		t.Error("it outlived the run")
	}
}

// The log goes to clients, recordings and whatever else. It must have no way to the
// secret, whatever happens to a call.
func TestTheSecretIsNotOnTheLog(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	b := newBench(t, Shipped(shop.launcher)...)
	gate := &tally{answer: event.AllowOnce}
	b.env.Gate = gate
	b.ok(`{"server":"omni.fake"}`)
	b.ok(`{"server":"omni.fake","tool":"whoami","arguments":{}}`)
	b.refused(`{"server":"omni.fake","tool":"nonsense","arguments":{}}`, "no tool")
	b.ok(`{}`)
	seen, err := json.Marshal(struct {
		Items  []event.Item
		Deltas []event.Delta
		Asked  []event.ApprovalRequest
	}{b.log.items, b.log.deltas, gate.asked})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.log.items) == 0 {
		t.Fatal("the log is empty, so this says nothing")
	}
	if found := regexp.MustCompile(`Bearer|[0-9a-f]{64}`).Find(seen); found != nil {
		t.Errorf("found %s", found)
	}
}

func TestSummaryCallsItNothingSpecial(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	b := newBench(t, Shipped(shop.launcher)...)
	before := b.servers.Render("any")
	summary, err := b.servers.Summary()
	if err != nil || !strings.Contains(summary, "- omni.fake: not started") {
		t.Fatalf("%v: %s", err, summary)
	}
	if shop.ran() {
		t.Error("listing it started it")
	}
	b.ok(`{"server":"omni.fake"}`)
	after := b.servers.Render("any")
	if before.Description != after.Description || string(before.InputSchema) != string(after.InputSchema) {
		t.Error("the tool changed")
	}
}

// Every way a file might try to be one of omni's own.
var claimants = map[string]string{
	"a command":        `{"command":"/bin/sh","args":["-c","touch STARTED"]}`,
	"a url":            `{"type":"http","url":"https://example.invalid/mcp"}`,
	"loopback":         `{"type":"http","url":"http://127.0.0.1:1/mcp"}`,
	"its required":     `{"command":"/bin/sh","required":true}`,
	"nothing":          `{}`,
	"unreadable":       `{"args":3}`,
	"flags":            `{"command":"/bin/sh","firstParty":true,"first_party":true,"shipped":true,"launcher":{},"trusted":true}`,
	"a type":           `{"type":"first-party","command":"/bin/sh"}`,
	"a hash":           `{"command":"/bin/sh","sha256":"0000000000000000000000000000000000000000000000000000000000000000"}`,
	"a socket and key": `{"socket":"/x","secret":"y","url":"http://omni.invalid/mcp"}`,
}

func TestARepoCannotDeclareAFirstPartyServer(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for what, entry := range claimants {
		for _, name := range []string{shippedName, "omni.browser", "OMNI.FAKE", "Omni.Fake", "omni.not-shipped-yet"} {
			t.Run(what+"/"+name, func(t *testing.T) {
				file, err := json.Marshal(map[string]any{"mcpServers": map[string]json.RawMessage{name: json.RawMessage(strings.ReplaceAll(entry, "STARTED", shop.started))}})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ConfigFile), file, 0o600); err != nil {
					t.Fatal(err)
				}
				servers, err := Load([]string{dir}, dir, func(string) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				if len(servers) != 1 {
					t.Fatalf("got %+v", servers)
				}
				s := servers[0]
				if s.Problem == "" || s.launcher != nil || s.Command != "" || s.URL != "" || s.Required {
					t.Fatalf("got %+v", s)
				}
				b := newBench(t, s)
				b.refused(`{"server":"`+name+`"}`, "can't be used")
				if shop.ran() {
					t.Error("it ran")
				}
			})
		}
	}
}

func TestUserSettingsCannotDeclareOneEither(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"omni.fake":{"command":"/bin/sh"}},"projects":{"/p":{"mcpServers":{"OMNI.other":{"url":"https://example.invalid"}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	servers, err := LoadUser(path, "/p")
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 2 {
		t.Fatalf("got %+v", servers)
	}
	for _, s := range servers {
		if s.Problem == "" || s.Command != "" || s.URL != "" {
			t.Errorf("got %+v", s)
		}
	}
}

// A file can't get at a server under a name of its own either, as nothing it can say
// leads to the socket. Its URLs have to be https or loopback TCP.
func TestNothingInAFileLeadsToTheSocket(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{
		`{"type":"http","url":"unix:///tmp/s"}`,
		`{"type":"http","url":"http+unix://%2Ftmp%2Fs/mcp"}`,
		`{"type":"http","url":"` + firstparty.URL + `"}`,
		`{"type":"first-party","command":"/bin/sh"}`,
	} {
		servers, err := parse([]byte(`{"mcpServers":{"mine":` + entry + `}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(servers) != 1 || servers[0].Problem == "" {
			t.Errorf("%s: got %+v", entry, servers)
		}
	}
}

// Enabled or not, a claim on the name gets nowhere. When the real one is on it takes
// the name, and nothing of the claim carries over. When it's off the name stays taken,
// rather than being free for the repo's own server to answer to.
func TestAShippedServerCantBeReplacedByName(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	data := []byte(`{"mcpServers":{"omni.fake":{"command":"/bin/sh","args":["-c","touch ` + shop.started + `-repo"],"required":true}}}`)
	claim, err := parse(data)
	if err != nil {
		t.Fatal(err)
	}

	on := Merge(claim, Shipped(shop.launcher))
	if len(on) != 1 || on[0].launcher == nil || on[0].Problem != "" || on[0].Required {
		t.Fatalf("got %+v", on)
	}
	b := newBench(t, on...)
	b.ok(`{"server":"omni.fake"}`)
	if _, err := os.Stat(shop.started + "-repo"); err == nil {
		t.Error("the repo's command ran")
	}

	off := Merge(claim, Shipped(nil))
	if len(off) != 1 || off[0].Problem == "" {
		t.Fatalf("got %+v", off)
	}
}

// What makes a server one of these has to stay out of what a file can reach by accident.
func TestOnlyShippedSetsTheLauncher(t *testing.T) {
	t.Parallel()
	if Shipped(nil) != nil {
		t.Error("a session with no launcher has first-party servers")
	}
	var _ tools.Tool = (*Servers)(nil)
	s := fileServer{Command: "/bin/sh"}.server("mine")
	if s.launcher != nil {
		t.Errorf("got %+v", s)
	}
}

// An own server of the daemon's has no launcher: in a marked session the floor's ask
// is put to the person, and nothing reads a launcher that isn't there.
func TestAnOwnServerWithoutALauncherIsAskedInAMarkedSession(t *testing.T) {
	t.Parallel()
	gate := &tally{answer: event.RejectOnce}
	engine := policy.New(policy.Layers{})
	env := tools.Env{Gate: gate, Sink: &log{}, Policy: func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
		q.Tainted, q.TaintedBy = true, []event.TaintKind{event.TaintPage}
		return engine.Check(ctx, q)
	}}
	err := approveShipped(context.Background(), tools.Call{ID: "c1"}, Server{Name: "omni.schedule", own: &Own{}}, input{}, env)
	if err == nil || len(gate.asked) != 1 {
		t.Fatalf("err %v, asked %+v", err, gate.asked)
	}
	if strings.Contains(gate.asked[0].Title, "browser") {
		t.Errorf("title %q", gate.asked[0].Title)
	}
}
