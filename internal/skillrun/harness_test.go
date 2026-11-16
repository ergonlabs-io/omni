package skillrun

// These run the practice browser for real: omni's browser server from this build, on
// the installed Chrome, against practice sites on loopback, with no model. They need
// what make browser-driver leaves in dist/ for this platform and a Chrome the driver may
// drive, and skip without (or fail, where OMNI_REQUIRE_BUNDLES=1 says they were built).

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if bundleRoot != "" {
		os.RemoveAll(bundleRoot)
	}
	os.Exit(code)
}

var bundleRoot string

// bundle is the driver as built, with this build's server in it, so the tests run
// what is in the repository and not what was last pinned. Its manifest is its pin.
var bundle = sync.OnceValues(func() (driver.Bundle, error) {
	src, err := filepath.Abs(filepath.Join("..", "..", "dist", "browser-driver", driver.Platform()))
	if err != nil {
		return driver.Bundle{}, err
	}
	runtime := filepath.Join(filepath.Dir(src), "node-runtime", driver.Platform())
	if _, err := os.Stat(filepath.Join(runtime, driver.NodePath)); err != nil {
		return driver.Bundle{}, fmt.Errorf("no driver in %s: run make browser-driver", filepath.Dir(src))
	}
	root, err := os.MkdirTemp("/tmp", "omnis")
	if err != nil {
		return driver.Bundle{}, err
	}
	bundleRoot = root
	build := filepath.Join(root, "build")
	if err := os.CopyFS(build, os.DirFS(src)); err != nil {
		return driver.Bundle{}, err
	}
	if err := os.Remove(filepath.Join(build, driver.ManifestName)); err != nil {
		return driver.Bundle{}, err
	}
	for _, name := range []string{driver.NodePath, "LICENSE.node"} {
		data, err := os.ReadFile(filepath.Join(runtime, filepath.FromSlash(name)))
		if err != nil {
			return driver.Bundle{}, err
		}
		to := filepath.Join(build, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return driver.Bundle{}, err
		}
		mode := os.FileMode(0o644)
		if name == driver.NodePath {
			mode = 0o755
		}
		if err := os.WriteFile(to, data, mode); err != nil {
			return driver.Bundle{}, err
		}
	}
	server, err := fs.Sub(driver.Servers, "server")
	if err != nil {
		return driver.Bundle{}, err
	}
	if err := os.RemoveAll(filepath.Join(build, "server")); err != nil {
		return driver.Bundle{}, err
	}
	if err := os.CopyFS(filepath.Join(build, "server"), server); err != nil {
		return driver.Bundle{}, err
	}
	manifest, err := driver.WriteManifest(build, driver.Platform())
	if err != nil {
		return driver.Bundle{}, err
	}
	b := driver.Bundle{Root: filepath.Join(root, "servers"), Platform: driver.Platform(), Manifest: manifest}
	if err := os.MkdirAll(filepath.Dir(b.Dir()), 0o700); err != nil {
		return driver.Bundle{}, err
	}
	return b, os.Rename(build, b.Dir())
})

// needBrowser is the bundle and a Chrome, or a skip (fatal when required).
func needBrowser(t *testing.T) (driver.Bundle, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("drives a real browser")
	}
	b, err := bundle()
	if err != nil {
		livePrerequisiteMissing(t, err)
	}
	chrome, err := driver.FindChrome()
	if err != nil {
		livePrerequisiteMissing(t, err)
	}
	if err := driver.AppsReachable(); err != nil {
		livePrerequisiteMissing(t, err)
	}
	return b, chrome.Path
}

// shortDir is a directory with a path short enough for a Unix socket in it.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// logSink is a session's log, as a test has it.
type logSink struct {
	mu    sync.Mutex
	items []event.Item
}

func (s *logSink) Emit(item event.Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = append(s.items, item)
	return nil
}

func (s *logSink) EmitDelta(event.Delta) {}

func (s *logSink) all() []event.Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]event.Item(nil), s.items...)
}

// gate answers every question, and keeps them. answer can say per question.
type gate struct {
	mu     sync.Mutex
	asked  []event.ApprovalRequest
	answer func(event.ApprovalRequest) event.ApprovalOption
}

func (g *gate) Wait(_ context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	g.mu.Lock()
	g.asked = append(g.asked, r)
	answer := g.answer
	g.mu.Unlock()
	d := event.AllowOnce
	if answer != nil {
		d = answer(r)
	}
	return event.ApprovalDecision{ApprovalID: r.ApprovalID, Decision: d}, nil
}

func (g *gate) questions() []event.ApprovalRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]event.ApprovalRequest(nil), g.asked...)
}

// rig is a host on practice sites, as a test runs it.
type rig struct {
	t        *testing.T
	host     *Host
	fixtures *Fixtures
	key      []byte
	runs     atomic.Int32
	mu       sync.Mutex
	egress   []egress.Decision
}

func newRig(t *testing.T) *rig {
	t.Helper()
	b, chrome := needBrowser(t)
	r := &rig{t: t, fixtures: &Fixtures{}, key: []byte("0123456789abcdef0123456789abcdef")}
	r.host = NewHost(HostOptions{
		Enabled: func() bool { return true }, Dir: shortDir(t), Root: b.Root, Driver: b, Chrome: chrome,
		Fixtures: r.fixtures,
		Egress: func(d egress.Decision) {
			r.mu.Lock()
			r.egress = append(r.egress, d)
			r.mu.Unlock()
		},
	})
	return r
}

// site starts a practice site, as omni does.
func (r *rig) site(b *broker) string {
	r.t.Helper()
	x, err := r.fixtures.Start(b)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { x.Close() })
	return x.Origin()
}

// trial is one run's session, with its log and gate.
type trial struct {
	*HostRun
	sink *logSink
	gate *gate
	rig  *rig
	id   string
}

func (r *rig) start(sites ...string) *trial {
	r.t.Helper()
	n := r.runs.Add(1)
	tr := &trial{sink: &logSink{}, gate: &gate{}, rig: r, id: fmt.Sprintf("run%d", n)}
	run, err := r.host.Start(context.Background(), RunOptions{ID: tr.id, Session: event.SessionID("ses_" + tr.id), Sink: tr.sink, Gate: tr.gate, Sites: sites})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(run.Close)
	tr.HostRun = run
	return tr
}

// run runs a plan in the trial, bound to the person's account.
func (tr *trial) run(p *Plan, origin string, journal Journal) *Result {
	tr.rig.t.Helper()
	o := tr.Options()
	o.Origins = map[string]string{LogicalOrigin: origin}
	o.Key = tr.rig.key
	o.Now = func() time.Time { return time.Date(2026, 11, 14, 15, 0, 0, 0, time.UTC) }
	o.Zone = time.UTC
	o.Journal = journal
	o.RunID = tr.id
	res, err := Run(context.Background(), p, o)
	if err != nil {
		tr.rig.t.Fatal(err)
	}
	return res
}

func (r *rig) bind(p *Plan, id string) *Plan {
	p.Identity.Account.IDHMAC = IdentityHMAC(r.key, LogicalOrigin, "", id)
	return p
}

// portfolioPlan is the hand-written plan TEACH-00a's P1 was: every contract on.
func portfolioPlan() *Plan {
	return &Plan{
		IRSchema: 1, Name: "read-portfolio",
		Params:  map[string]Param{"as_of": {Type: "date", Derive: "today", TZ: "person"}},
		Origins: []string{LogicalOrigin},
		Identity: &Identity{
			Account:   &Account{Source: Source{StepID: "s2", Kind: "path", Pattern: "/accounts/{account}"}, ShownAs: accountLabel, ConfirmedBy: "person"},
			Bootstrap: []string{"s1", "s2"},
			Period:    &Check{Param: "as_of", Prefix: "Prices as of"},
			Currency:  &Check{Expect: "USD", Prefix: "All values in"},
		},
		Steps: []Step{
			{StepID: "s1", Op: OpNavigate, Path: "/accounts", Class: "navigate", Post: &Post{Heading: "Accounts"}},
			{StepID: "s2", Op: OpClick, Target: &Locator{Role: "link", Name: accountLabel, Within: &Locator{Role: "main"}}, Class: "navigate",
				Post: &Post{Path: "/accounts/*", Heading: accountLabel}},
			{StepID: "s3", Op: OpClick, Target: &Locator{Role: "link", Name: "Holdings", Within: &Locator{Role: "navigation", Name: "Account"}}, Class: "navigate",
				Post: &Post{Path: "/accounts/*/holdings", Heading: "Holdings"}},
			{StepID: "s4", Op: OpType, Target: &Locator{Role: "textbox", Name: "As of"}, Value: &Value{Param: "as_of"}, Class: "type"},
			{StepID: "s5", Op: OpClick, Target: &Locator{Role: "button", Name: "Show"}, Class: "submit", Post: &Post{Path: "/accounts/*/holdings", Heading: "Holdings"}},
			{StepID: "s6", Op: OpExtractValue, Label: "Total value", Target: &Locator{Role: "region", Name: "Summary"}, Output: "portfolio_total", Type: "money"},
			{StepID: "s7", Op: OpExtractTable, Target: &Locator{Role: "table", Name: "Holdings"}, Columns: []string{"Symbol", "Shares", "Value"}, Output: "holdings"},
		},
		Invariants: []Invariant{{Sum: "holdings", Column: "Value", Equals: "portfolio_total"}},
	}
}

// labPlan is a plan on the lab: open it, do something, finish, read the status. The
// account is read from the page's data-account-id.
func labPlan(act Step) *Plan {
	act.StepID = "s2"
	return &Plan{
		IRSchema: 1, Name: "lab",
		Origins: []string{LogicalOrigin},
		Identity: &Identity{
			Account:   &Account{Source: Source{StepID: "s1", Kind: "attr", Target: &Locator{Role: "main"}, Attr: "data-account-id"}, ShownAs: accountLabel},
			Bootstrap: []string{"s1"},
		},
		Steps: []Step{
			{StepID: "s1", Op: OpNavigate, Path: "/lab", Class: "navigate", Post: &Post{Heading: "Lab"}},
			act,
			{StepID: "s3", Op: OpClick, Target: &Locator{Role: "link", Name: "Finish"}, Class: "navigate", Post: &Post{Path: "/lab/done", Heading: "Done"}},
			{StepID: "s4", Op: OpExtractValue, Label: "Status", Output: "status"},
		},
	}
}

// texts is every text the log holds, as a client or a remote one would see it.
func (s *logSink) text() string {
	var b strings.Builder
	for _, item := range s.all() {
		fmt.Fprintf(&b, "%+v\n", item.Body)
	}
	return b.String()
}
