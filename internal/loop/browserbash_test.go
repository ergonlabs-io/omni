package loop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// TestMain lets the test binary be the fake first-party server, as omni's browser on
// fixture pages.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == firstpartytest.FakeFlag {
		firstpartytest.ServeFake(os.Args[2:])
		return
	}
	os.Exit(m.Run())
}

// fakeBrowser is omni's browser as the fake server on fixture pages, for a session to
// have.
func fakeBrowser(t *testing.T) *firstparty.Launcher {
	t.Helper()
	// A Unix socket's path has to be short, and t.TempDir's isn't.
	home, err := os.MkdirTemp("", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	dir, root := filepath.Join(home, "run", "mcp"), filepath.Join(home, "servers")
	for _, d := range []string{dir, root} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const name = "omni.fake"
	def := firstpartytest.Install(t, root, name, "site")
	def.Tier = event.TierBrowse
	l := firstparty.New(firstparty.Options{Dir: dir, Root: root, Catalog: []firstparty.Definition{def},
		Enabled: func() []string { return []string{name} }})
	t.Cleanup(l.Close)
	return l
}

// End to end, with no rule of anyone's in the way: a session reads a page in omni's
// browser, which taints it by page, and the bash call the model makes next comes back
// to a person as the taint gate's question. On a
// no, it doesn't run.
func TestAPageReadThenBashAsksAPerson(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "mcp", `{"server":"omni.fake","tool":"browser_navigate","arguments":{"url":"`+firstpartytest.SiteOrigin+`/news"}}`)),
		reply(call("c2", "mcp", `{"server":"omni.fake","tool":"browser_read","arguments":{}}`)),
		reply(call("c3", "bash", touch)),
		reply(text("done")),
	)
	b.gate = true
	b.firstParty = fakeBrowser(t)
	stop := b.start(b.session())
	b.say("go")
	var asked event.ApprovalRequest
	answered := map[event.ApprovalID]bool{}
	b.waitFor("the bash question", func(entries []event.Entry) bool {
		for _, req := range requestsOn(entries) {
			if req.Subject.Tool == "bash" {
				asked = req
				return true
			}
			// The browser's own steps are let through: this is about what comes after.
			if !answered[req.ApprovalID] {
				answered[req.ApprovalID] = true
				b.decide(req.ApprovalID, event.AllowOnce)
			}
		}
		return false
	})
	if b.ran() {
		t.Fatal("bash ran before anyone answered")
	}
	if asked.Title != policy.TaintGateTitle(asked.Subject.Tool) {
		t.Fatalf("not the taint gate's question: %+v", asked)
	}
	b.decide(asked.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.ran() {
		t.Fatal("bash ran after a no")
	}
	var page bool
	for _, e := range b.entries() {
		if taint, ok := e.Item.Body.(event.Taint); ok && taint.By == event.TaintPage && taint.Via == event.TaintViaMCP {
			page = true
		}
	}
	if !page {
		t.Fatal("reading the page didn't taint the session by page")
	}
}

// A session holds its project's browser only while a turn of its runs: once the turn
// is over, another session in the folder can have it, though this one is still open.
func TestATurnsEndLetsGoOfTheBrowser(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "mcp", `{"server":"omni.fake","tool":"browser_navigate","arguments":{"url":"`+firstpartytest.SiteOrigin+`/news"}}`)),
		reply(text("done")),
	)
	b.firstParty = fakeBrowser(t).ForSession("prj_A", "ses_A")
	stop := b.start(b.session())
	b.say("go")
	b.waitTurns(1)
	running, holder := b.firstParty.Browsing("prj_A")
	if !running || holder != "" {
		t.Errorf("after the turn: running %v, held by %q", running, holder)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}
