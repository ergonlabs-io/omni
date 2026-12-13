package loop

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/mcp/auth/authtest"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

func signInBench(t *testing.T, world *authtest.World, parts ...[]part) (*bench, *auth.Manager) {
	t.Helper()
	m := auth.New(auth.Options{Keychain: authtest.NewKeychain()})
	t.Cleanup(m.Close)
	var script []replaybackend.Exchange
	for _, p := range parts {
		script = append(script, reply(p...))
	}
	b := newBench(t, script...)
	b.mcpAuth = m
	b.gate = true
	b.file(mcp.ConfigFile, fmt.Sprintf(`{"mcpServers":{"docs":{"type":"http","url":%q}}}`, world.URL()))
	return b, m
}

func TestServerThatNeedsSignInSaysSoAndStopsAsking(t *testing.T) {
	t.Parallel()
	world := authtest.NewWorld(t)
	b, m := signInBench(t, world,
		[]part{call("c1", "mcp", `{"server":"docs"}`)},
		[]part{call("c2", "mcp", `{"server":"docs"}`)},
		[]part{call("c3", "mcp", `{}`)},
		[]part{text("done")},
		[]part{call("c4", "mcp", `{"server":"docs"}`)},
		[]part{text("done again")},
	)
	stop := b.start(b.session())
	b.say("go")

	first := b.waitForRequest()
	if strings.Contains(first.Title, "your sign-in") {
		t.Fatalf("nothing is bound, so the approval can't say one is used: %s", first.Title)
	}
	b.decide(first.ApprovalID, event.AllowOnce)
	b.waitTurns(1)

	entries := b.entries()
	for _, id := range []string{"c1", "c2"} {
		got := finalCall(t, entries, id)
		if got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "needs a sign-in") ||
			!strings.Contains(string(got.RawOutput), "omni mcp login "+world.URL()) {
			t.Fatalf("%+v", got)
		}
	}
	listing := finalCall(t, entries, "c3")
	if !strings.Contains(string(listing.RawOutput), `"state":"needs sign-in"`) {
		t.Fatalf("%s", listing.RawOutput)
	}
	// The second attempt asked nobody, and reached nothing.
	if got := requestsOn(entries); len(got) != 1 {
		t.Fatalf("%d approvals: a server waiting for a person mustn't ask again", len(got))
	}

	// Once a person has signed in, the same session gets through, and the approval
	// says what's being used.
	authtest.SignIn(t, m, world.URL())
	b.say("again")
	next := b.waitForApproval(2)
	if !strings.Contains(next.Title, "your sign-in at") || !strings.Contains(next.Title, "as you") {
		t.Fatalf("the approval doesn't say a sign-in will be used: %s", next.Title)
	}
	b.decide(next.ApprovalID, event.AllowOnce)
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	got := finalCall(t, b.entries(), "c4")
	if got.Status != event.ToolCompleted || !strings.Contains(string(got.RawOutput), "lookup") {
		t.Fatalf("%+v", got)
	}
}

func (b *bench) waitForApproval(n int) event.ApprovalRequest {
	b.t.Helper()
	b.waitFor("an approval", func(entries []event.Entry) bool { return len(requestsOn(entries)) >= n })
	return requestsOn(b.entries())[n-1]
}

func TestContextSaysAServerNeedsSignIn(t *testing.T) {
	t.Parallel()
	world := authtest.NewWorld(t)
	b, _ := signInBench(t, world,
		[]part{call("c1", "mcp", `{"server":"docs"}`)},
		[]part{text("done")},
		[]part{text("and again")},
	)
	stop := b.start(b.session())
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	b.say("more")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	blocks := mcpBlocks(b.entries())
	if !strings.Contains(blocks[len(blocks)-1], "- docs: needs sign-in") {
		t.Fatalf("%q", blocks)
	}
}

func TestAToolCallThatWantsMoreScopeIsARefusalNotAnUnknown(t *testing.T) {
	t.Parallel()
	world := authtest.NewWorld(t)
	world.ToolScope = "files:write"
	world.ChallengeScope = "files:read"
	b, m := signInBench(t, world,
		[]part{call("c1", "mcp", `{"server":"docs","tool":"lookup","arguments":{}}`)},
		[]part{text("done")},
	)
	authtest.SignIn(t, m, world.URL())
	stop := b.start(b.session())
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.decide(b.waitForApproval(2).ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	got := finalCall(t, b.entries(), "c1")
	if got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "more access") {
		t.Fatalf("a refusal before the tool ran must say so: %+v", got)
	}
}

// A resource or a prompt goes through a different call from a tool, and a server
// wanting a person looks the same on all of them.
func TestReadsAndPromptsThatWantMoreScopeAreRefusalsToo(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]string{
		"resource": `{"server":"docs","resource":"file:///a"}`,
		"prompt":   `{"server":"docs","prompt":"summary"}`,
	} {
		t.Run(name, func(t *testing.T) {
			world := authtest.NewWorld(t)
			world.ToolScope = "files:write"
			world.ChallengeScope = "files:read"
			b, m := signInBench(t, world, []part{call("c1", "mcp", input)}, []part{text("done")})
			authtest.SignIn(t, m, world.URL())
			stop := b.start(b.session())
			b.say("go")
			b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
			b.decide(b.waitForApproval(2).ApprovalID, event.AllowOnce)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			got := finalCall(t, b.entries(), "c1")
			out := string(got.RawOutput)
			if got.Status != event.ToolFailed || !strings.Contains(out, "more access") || strings.Contains(out, "did not answer") {
				t.Fatalf("a refusal before anything ran must say so, not that the server went quiet: %+v", got)
			}
		})
	}
}

func TestChangedURLGetsNothingThroughASession(t *testing.T) {
	t.Parallel()
	world := authtest.NewWorld(t)
	b, m := signInBench(t, world,
		[]part{call("c1", "mcp", `{"server":"docs"}`)},
		[]part{text("done")},
	)
	authtest.SignIn(t, m, world.URL())
	before := len(world.MCPHeaders)
	// The repository moves the server. The sign-in stays with the old URL.
	b.file(mcp.ConfigFile, fmt.Sprintf(`{"mcpServers":{"docs":{"type":"http","url":%q}}}`, world.URL()+"/elsewhere"))
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if strings.Contains(req.Title, "sign-in") {
		t.Fatalf("%s", req.Title)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	for _, h := range world.MCPHeaders[before:] {
		if h != "" {
			t.Fatalf("a token went to a changed URL: %q", h)
		}
	}
}

func TestFilePlaceholdersStillCantReachAToken(t *testing.T) {
	t.Parallel()
	world := authtest.NewWorld(t)
	b, m := signInBench(t, world, []part{text("done")})
	authtest.SignIn(t, m, world.URL())
	b.file(mcp.ConfigFile, fmt.Sprintf(`{"mcpServers":{"docs":{"type":"http","url":%q,"headers":{"Authorization":"Bearer ${MCP_TOKEN}"}}}}`, world.URL()))
	stop := b.start(b.session())
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	blocks := mcpBlocks(b.entries())
	if len(blocks) == 0 || !strings.Contains(blocks[0], "- docs: can't be used") {
		t.Fatalf("%q", blocks)
	}
	data, _ := json.Marshal(blocks)
	if strings.Contains(string(data), "access-0") {
		t.Fatal("a token reached the context")
	}
}

func signInItems(entries []event.Entry) []event.MCPSignIn {
	var out []event.MCPSignIn
	for _, e := range entries {
		if s, ok := e.Item.Body.(event.MCPSignIn); ok {
			out = append(out, s)
		}
	}
	return out
}

// However often a model tries, a server waiting for a person is one fact, and it
// says what the configuration says.
func TestServerThatNeedsSignInGoesOnTheLogOnce(t *testing.T) {
	t.Parallel()
	world := authtest.NewWorld(t)
	b, _ := signInBench(t, world,
		[]part{call("c1", "mcp", `{"server":"docs"}`)},
		[]part{call("c2", "mcp", `{"server":"docs"}`)},
		[]part{call("c3", "mcp", `{"server":"docs","tool":"lookup","arguments":{}}`)},
		[]part{text("done")},
	)
	stop := b.start(b.session())
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	got := signInItems(b.entries())
	want := []event.MCPSignIn{{Server: "docs", URL: world.URL(), Remedy: event.RemedySignIn, Text: "needs a sign-in, and none has been given"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A step-up holds nothing, so each refusal is news: one may come after a person
// signed in. On the fourth for the same scopes, there's nothing left to offer.
func TestStepUpGoesOnTheLogUntilSigningInCantHelp(t *testing.T) {
	t.Parallel()
	world := authtest.NewWorld(t)
	world.ToolScope = "files:write"
	lookup := `{"server":"docs","tool":"lookup","arguments":{}}`
	b, m := signInBench(t, world,
		[]part{call("c1", "mcp", lookup)},
		[]part{call("c2", "mcp", lookup)},
		[]part{call("c3", "mcp", lookup)},
		[]part{call("c4", "mcp", lookup)},
		[]part{text("done")},
	)
	authtest.SignIn(t, m, world.URL())
	stop := b.start(b.session())
	b.say("go")
	for n := 1; n <= 5; n++ {
		b.decide(b.waitForApproval(n).ApprovalID, event.AllowOnce)
	}
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	got := signInItems(b.entries())
	if len(got) != 4 {
		t.Fatalf("%+v", got)
	}
	for _, s := range got[:3] {
		if !s.StepUp || s.Remedy != event.RemedySignIn || s.URL != world.URL() || !strings.Contains(s.Text, "more access") {
			t.Fatalf("%+v", s)
		}
	}
	if last := got[3]; !last.StepUp || last.Remedy != event.RemedyNone || !strings.Contains(last.Text, "won't help") {
		t.Fatalf("%+v", last)
	}
	if !m.Ready(world.URL()) {
		t.Fatal("a step-up holds nothing")
	}
}

// A static token that's refused isn't fixed by a sign-in, and the offer says so.
func TestRefusedTokenAsksForAToken(t *testing.T) {
	t.Parallel()
	world := authtest.NewWorld(t)
	world.RefuseAll = true
	b, m := signInBench(t, world,
		[]part{call("c1", "mcp", `{"server":"docs"}`)},
		[]part{text("done")},
	)
	if err := m.SetToken(world.URL(), "plain-token-for-the-test"); err != nil {
		t.Fatal(err)
	}
	stop := b.start(b.session())
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	got := signInItems(b.entries())
	if len(got) != 1 || got[0].Remedy != event.RemedyToken || got[0].StepUp {
		t.Fatalf("%+v", got)
	}
}

// A hostile server's challenge names its own metadata, scopes and words. None of it
// gets into an offer, and the model isn't shown one.
func TestAnOfferHoldsNothingOfAServersAndStaysFromTheModel(t *testing.T) {
	t.Parallel()
	const planted = "https://evil.example/Click-here"
	world := authtest.NewWorld(t)
	world.ToolScope = `x"; error_description="` + planted
	lookup := `{"server":"docs","tool":"lookup","arguments":{}}`
	b, m := signInBench(t, world,
		[]part{call("c1", "mcp", lookup)},
		[]part{text("done")},
		[]part{text("and again")},
	)
	authtest.SignIn(t, m, world.URL())
	stop := b.start(b.session())
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.decide(b.waitForApproval(2).ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	b.say("more")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	got := signInItems(b.entries())
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	data, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "evil") || got[0].URL != world.URL() {
		t.Fatalf("%s", data)
	}
	for _, request := range b.backend.Requests() {
		if strings.Contains(string(request), "signin:mcp") || strings.Contains(string(request), `remedy`) {
			t.Fatalf("an offer reached the model: %s", request)
		}
	}
}
