package daemon

// The harness for teach-by-demonstration end to end (TEACH-05): the daemon's own
// recorder, store and runner, as newRecordings makes them, on omni's browser server
// from this build and the installed Chrome, against the practice site omni ships,
// with a test acting as the person through the pane's input path. The generator's
// model is a replay backend. Nothing here reaches a real site, a real model or a real
// keychain. These skip without what make browser-driver leaves in dist/ (or fail,
// where OMNI_REQUIRE_BUNDLES=1 says it was built).

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/practicesite"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

var teachBundleRoot string

// teachBundle is the driver as built, with this build's server in it, so the tests
// run what is in the repository and not what was last pinned.
var teachBundle = sync.OnceValues(func() (driver.Bundle, error) {
	src, err := filepath.Abs(filepath.Join("..", "..", "dist", "browser-driver", driver.Platform()))
	if err != nil {
		return driver.Bundle{}, err
	}
	runtime := filepath.Join(filepath.Dir(src), "node-runtime", driver.Platform())
	if _, err := os.Stat(filepath.Join(runtime, driver.NodePath)); err != nil {
		return driver.Bundle{}, fmt.Errorf("no driver in %s: run make browser-driver", filepath.Dir(src))
	}
	root, err := os.MkdirTemp("/tmp", "omnit")
	if err != nil {
		return driver.Bundle{}, err
	}
	teachBundleRoot = root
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

// needTeachBrowser is the bundle, or a skip (a failure where the gate requires it).
func needTeachBrowser(t *testing.T) driver.Bundle {
	t.Helper()
	if testing.Short() {
		t.Skip("drives a real browser")
	}
	missing := func(reason any) {
		t.Helper()
		if os.Getenv("OMNI_REQUIRE_BUNDLES") == "1" {
			t.Fatal(reason)
		}
		t.Skip(reason)
	}
	b, err := teachBundle()
	if err != nil {
		missing(err)
	}
	if _, err := driver.FindChrome(); err != nil {
		missing(err)
	}
	if err := driver.AppsReachable(); err != nil {
		missing(err)
	}
	return b
}

const teachProject event.ProjectID = "prj_teach"

// teachRig is the daemon's recordings as newRecordings makes them, in a fake home, with
// recorded skills on, a fake keychain and runs out of sight. site is the variant of
// the practice site the next recording or run gets; every site started is kept.
type teachRig struct {
	t    *testing.T
	r    *Recordings
	home string
	keys *keychaintest.Fake

	mu      sync.Mutex
	variant practicesite.Variant
	started []*practicesite.Site
}

func newTeachRig(t *testing.T) *teachRig {
	t.Helper()
	b := needTeachBrowser(t)
	home := shortDir(t)
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte("[native]\nrecorded_skills = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := shortDir(t)
	kc := keychaintest.New()
	old := skillKeys
	skillKeys = func() keychain.Keychain { return kc }
	t.Cleanup(func() { skillKeys = old })
	rig := &teachRig{t: t, home: home, keys: kc}
	rig.r = newRecordings(home, run, Models{Home: home}, b, nil, t.Logf)
	t.Cleanup(rig.r.Close)
	// OMNI_TEST_HEADED=1 shows the browser, as omni skill record and a run do.
	headed := os.Getenv("OMNI_TEST_HEADED") == "1"
	rig.r.Service.Headed = headed
	rig.r.Headless = !headed
	// One fixed clock for the recorder, every run and the practice site, so a test
	// that crosses midnight still agrees on today.
	clock := func() time.Time { return teachNow }
	rig.r.Now, rig.r.Zone = clock, time.UTC
	rig.r.Service.Now, rig.r.Service.Zone = clock, time.UTC
	rig.r.Site = func(name string) (http.Handler, error) {
		if name != practicesite.Portfolio {
			return nil, fmt.Errorf("no practice site %q", name)
		}
		rig.mu.Lock()
		defer rig.mu.Unlock()
		s := practicesite.NewVariant(rig.variant)
		s.Now, s.Zone = func() time.Time { return teachNow }, time.UTC
		rig.started = append(rig.started, s)
		return s, nil
	}
	return rig
}

// use makes the next sites started the given variant of the practice site.
func (rig *teachRig) use(v practicesite.Variant) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.variant = v
}

// last is the practice site started last.
func (rig *teachRig) last() *practicesite.Site {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.started[len(rig.started)-1]
}

// sites is how many practice sites were started.
func (rig *teachRig) sites() int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return len(rig.started)
}

// noSiteRunning checks that every practice site omni started has stopped, and that
// its port answers no more.
func (rig *teachRig) noSiteRunning(origins ...string) {
	rig.t.Helper()
	if left := rig.r.Fixtures.Origins(); len(left) != 0 {
		rig.t.Fatalf("practice sites still running: %v", left)
	}
	c := http.Client{Timeout: time.Second}
	for _, o := range origins {
		if resp, err := c.Get(o + "/"); err == nil {
			resp.Body.Close()
			rig.t.Fatalf("%s still answers after its recording or run ended", o)
		}
	}
}

// person is a test acting as the person in the recording's window, through the
// pane's input path, as a person's own clicks and keys go.
type person struct {
	t    *testing.T
	rig  *teachRig
	id   string
	view interface {
		Do(ctx context.Context, args map[string]any) (json.RawMessage, error)
	}
}

// record starts a recording through the daemon's Recordings, as skill.record.start
// does, at a practice address.
func (rig *teachRig) record(name, address, how, goal string) *person {
	rig.t.Helper()
	st, err := rig.r.Start(context.Background(), teachProject, api.SkillRecordStartParams{Name: name, URL: address, How: how, Goal: goal})
	if err != nil {
		rig.t.Fatal(err)
	}
	view, err := rig.r.Service.View(teachProject, st.RecordingID)
	if err != nil {
		rig.t.Fatal(err)
	}
	p := &person{t: rig.t, rig: rig, id: st.RecordingID, view: view}
	p.settle()
	return p
}

func (p *person) do(args map[string]any) json.RawMessage {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := p.view.Do(ctx, args)
	if err != nil {
		p.t.Fatalf("%v: %v", args, err)
	}
	return out
}

func (p *person) control(op, arg string) api.SkillRecordStatus {
	p.t.Helper()
	st, err := p.rig.r.Control(context.Background(), teachProject, api.SkillRecordControlParams{SkillRecordRef: api.SkillRecordRef{RecordingID: p.id}, Op: op, Name: arg, Text: arg})
	if err != nil {
		p.t.Fatalf("%s %s: %v", op, arg, err)
	}
	return st
}

// settle waits until the recorder has taken in every step, with the page read again
// since it last changed, and the moment after a step in which a navigation is still
// that step's has passed.
func (p *person) settle() {
	p.t.Helper()
	if !pollUntil(15*time.Second, 50*time.Millisecond, func() bool {
		var st struct {
			Pending int  `json:"pending"`
			Fresh   bool `json:"fresh"`
		}
		_ = json.Unmarshal(p.do(map[string]any{"op": "record", "do": "status"}), &st)
		return st.Pending == 0 && st.Fresh
	}) {
		p.t.Fatal("the recorder didn't settle")
	}
	time.Sleep(450 * time.Millisecond) // sleep: no event to wait on yet: Chrome reports a click's navigation to the recorder only after the input call returns, and a click may not navigate at all, so neither the recorder's status nor the practice site's requests can say one is still to come
	p.control("status", "")
}

// where is the middle of the one element a locator names, on the viewport now.
func (p *person) where(role, name string) (int, int) {
	p.t.Helper()
	l := map[string]any{"role": role}
	if name != "" {
		l["name"] = name
	}
	var at struct {
		Matches int `json:"matches"`
		X, Y    *int
	}
	if !pollUntil(5*time.Second, 100*time.Millisecond, func() bool {
		at.Matches, at.X, at.Y = 0, nil, nil
		_ = json.Unmarshal(p.do(map[string]any{"op": "record", "do": "locate", "locator": l}), &at)
		return at.Matches == 1 && at.X != nil
	}) {
		p.t.Fatalf("%s %q: %d matches", role, name, at.Matches)
	}
	return *at.X, *at.Y
}

func (p *person) input(events ...map[string]any) {
	p.t.Helper()
	p.do(map[string]any{"op": "input", "events": events})
}

func (p *person) clickAt(x, y int) {
	p.t.Helper()
	p.input(map[string]any{"type": "move", "x": x, "y": y}, map[string]any{"type": "down", "x": x, "y": y, "button": "left", "clicks": 1}, map[string]any{"type": "up", "x": x, "y": y, "button": "left", "clicks": 1})
}

func (p *person) click(role, name string) {
	p.t.Helper()
	x, y := p.where(role, name)
	p.clickAt(x, y)
	p.settle()
}

// typeInto clicks into a field, types, and leaves it with Tab, as a person does.
func (p *person) typeInto(role, name, text string) {
	p.t.Helper()
	x, y := p.where(role, name)
	p.clickAt(x, y)
	p.input(map[string]any{"type": "text", "text": text})
	p.input(map[string]any{"type": "keydown", "key": "Tab"}, map[string]any{"type": "keyup", "key": "Tab"})
	p.settle()
}

func (p *person) back() {
	p.t.Helper()
	p.do(map[string]any{"op": "back"})
	// The back call returns once the navigation has committed, after the page's
	// framenavigated listener has marked the page changed, so settle sees it started.
	p.settle()
}

func (p *person) stop() api.SkillRecordSummary {
	p.t.Helper()
	sum, err := p.rig.r.Stop(context.Background(), teachProject, p.id)
	if err != nil {
		p.t.Fatal(err)
	}
	return sum
}

// teachNow is the fixed clock of the recorder, every run and the practice site.
var teachNow = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

// today is the date a run derives, where the person is.
func today() string { return teachNow.Format(time.DateOnly) }

// demonstrate is the imperfect demonstration of reading the brokerage's total and
// holdings: it starts on the offer page, reached from a link in an email; goes to the
// accounts, chooses the brokerage, wanders to Activity and back, opens Holdings, types
// a wrong date and shows it, corrects it to today and shows it again, waits for the
// table, and marks the total and the table as outputs.
func (rig *teachRig) demonstrate(name string) (*person, api.SkillRecordSummary) {
	rig.t.Helper()
	p := rig.record(name, "practice://portfolio/promo", "link_from_outside", "Each day, read the total value and the holdings of my brokerage account, as of today.")
	p.click("link", "See your accounts")
	p.click("link", practicesite.AccountLabel)
	p.click("link", "Activity")
	p.back()
	p.click("link", "Holdings")
	p.typeInto("textbox", "As of", today()[:8]+"41")
	p.click("button", "Show")
	p.typeInto("textbox", "As of", today())
	p.click("button", "Show")
	// The table comes late: the person waits for it, then marks the total and a cell.
	p.where("cell", "AAPL")
	x, y := p.where("definition", "")
	p.clickAt(x, y)
	p.settle()
	p.control("output", "portfolio_total")
	p.click("cell", "AAPL")
	p.control("output", "holdings")
	p.control("note", "the total is in the Summary box")
	return p, p.stop()
}

// review is the person's confirmations, as omni skill generate asks them: the
// account, every detour code proposed, the start at the accounts page, and the date
// as today.
func (rig *teachRig) review(id string) (api.SkillGenerateParams, *skillrec.Trace) {
	rig.t.Helper()
	prep, err := rig.r.PrepareGenerate(context.Background(), teachProject, id)
	if err != nil {
		rig.t.Fatal(err)
	}
	tr, err := rig.r.Store.Trace(teachProject, id)
	if err != nil {
		rig.t.Fatal(err)
	}
	p := api.SkillGenerateParams{SkillRecordRef: api.SkillRecordRef{RecordingID: id}, ConfirmIdentity: true}
	for _, m := range prep.Proposed {
		p.Marks = append(p.Marks, m.Seq)
	}
	for _, s := range prep.Starts {
		if s.Field == "/accounts" {
			p.StartAt = s.Seq
		}
	}
	for _, d := range prep.Derivations {
		if d.Tag == "today" {
			p.Derivations = append(p.Derivations, d)
		}
	}
	return p, tr
}

// seqOf is the seq of the one recorded event of a kind on a target name, the n-th
// when there are several.
func seqOf(t *testing.T, tr *skillrec.Trace, kind, name string, n int) int {
	t.Helper()
	var seqs []int
	for _, e := range tr.Events {
		if e.Kind == kind && (name == "" || e.Target != nil && e.Target.Name == name || e.Output == name) {
			seqs = append(seqs, e.Seq)
		}
	}
	if n >= len(seqs) {
		b, _ := json.MarshalIndent(tr.Events, "", " ")
		t.Fatalf("no %d-th %s %q in %s", n, kind, name, b)
	}
	return seqs[n]
}

// careful is the answer a careful model gives for the demonstration, once reviewed:
// the account, the Holdings tab, today's date and the second Show, then the outputs.
func careful(t *testing.T, tr *skillrec.Trace, start int) map[string]any {
	t.Helper()
	return map[string]any{
		"start_at": start,
		"steps": []map[string]any{
			{"seq": seqOf(t, tr, skillrec.KindClick, "Brokerage ••{n}", 0), "op": "click"},
			{"seq": seqOf(t, tr, skillrec.KindClick, "Holdings", 0), "op": "click", "within": map[string]any{"role": "navigation", "name": "Account"}},
			{"seq": seqOf(t, tr, skillrec.KindType, "As of", 1), "op": "type", "value": map[string]any{"param": "as_of", "derive": "today"}},
			{"seq": seqOf(t, tr, skillrec.KindClick, "Show", 1), "op": "click"},
			{"seq": seqOf(t, tr, skillrec.KindMarkOutput, "portfolio_total", 0), "op": "extract_value", "output": "portfolio_total", "type": "money", "within": map[string]any{"role": "region", "name": "Summary"}},
			{"seq": seqOf(t, tr, skillrec.KindMarkOutput, "holdings", 0), "op": "extract_table", "output": "holdings", "columns": []string{"Symbol", "Shares", "Value"}},
		},
		"invariants": []map[string]any{{"sum": "holdings", "column": "Value", "equals": "portfolio_total"}},
	}
}

// replayModel is the generator's model on the replay backend: a ProviderModel whose
// provider is pointed at a replay server that answers the exact request the generator
// builds, once, with answer. It keeps what it was asked.
type replayModel struct {
	t      *testing.T
	answer string
	images bool
	asked  []skillgen.Request
	misses []replaybackend.Miss
}

func (m *replayModel) Name() string      { return "claude-fixture" }
func (m *replayModel) TakesImages() bool { return m.images }
func (m *replayModel) Generate(ctx context.Context, req skillgen.Request) (string, *event.ModelUsage, error) {
	m.asked = append(m.asked, req)
	pm := skillgen.ProviderModel{Model: m.Name()}
	stub, err := provider.WithKey(provider.FamilyAnthropic, "fake-key-for-tests", "http://127.0.0.1:1")
	if err != nil {
		return "", nil, err
	}
	pm.P = stub
	body, err := pm.Body(req)
	if err != nil {
		return "", nil, err
	}
	b := replaybackend.New(replaybackend.Exchange{Method: http.MethodPost, URL: "/v1/messages", Request: body,
		Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: teachSSE(m.answer)})
	srv := httptest.NewServer(b)
	defer srv.Close()
	if pm.P, err = provider.WithKey(provider.FamilyAnthropic, "fake-key-for-tests", srv.URL); err != nil {
		return "", nil, err
	}
	text, usage, err := pm.Generate(ctx, req)
	m.misses = append(m.misses, b.Misses()...)
	return text, usage, err
}

// teachSSE is an Anthropic Messages stream whose answer is text.
func teachSSE(text string) []byte {
	delta, _ := json.Marshal(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	return []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_gen\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-fixture\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: " + string(delta) + "\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":40}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
}

// generate makes the pending version through the daemon, with the model answering
// answer over the replay backend.
func (rig *teachRig) generate(p api.SkillGenerateParams, answer any, images bool) (api.SkillGenerateResult, *replayModel, error) {
	rig.t.Helper()
	b, err := json.Marshal(answer)
	if err != nil {
		rig.t.Fatal(err)
	}
	m := &replayModel{t: rig.t, answer: string(b), images: images}
	rig.r.ModelFor = func(event.ProjectID) (skillgen.Model, error) { return m, nil }
	res, err := rig.r.Generate(context.Background(), teachProject, p, api.GenSpend{})
	if len(m.misses) > 0 {
		rig.t.Fatalf("the replay backend didn't recognise the generator's request: %v", m.misses)
	}
	return res, m, err
}

// logSink is a run's session log, as a test has it.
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
	return slices.Clone(s.items)
}

// yesGate is the person answering a run's questions with omni approve: yes to each,
// and every question kept.
type yesGate struct {
	mu    sync.Mutex
	asked []event.ApprovalRequest
}

func (g *yesGate) Wait(_ context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, r)
	return event.ApprovalDecision{ApprovalID: r.ApprovalID, Decision: event.AllowOnce}, nil
}

// ran is one try or run: its result, the session log, the questions, and the practice
// site it ran on.
type ran struct {
	res     *skillrun.Result
	log     *logSink
	gate    *yesGate
	session event.SessionID
	site    *practicesite.Site
	trial   skillstore.Trial
}

var runs int

// run takes a version through the store and the daemon's runner, as skill.try and
// skill.run do: BeginRun, RunSkill, Finish. It checks that the practice site it was
// given stopped when the run ended.
func (rig *teachRig) run(ref, hash string, trial bool) ran {
	rig.t.Helper()
	runs++
	session := event.SessionID(fmt.Sprintf("ses_teach%04d", runs))
	lease, err := rig.r.Skills.BeginRun(teachProject, "read-portfolio", ref, hash, trial, session, nil)
	if err != nil {
		rig.t.Fatal(err)
	}
	before := rig.sites()
	out := ran{log: &logSink{}, gate: &yesGate{}, session: session}
	res, err := rig.r.RunSkill(context.Background(), session, out.log, out.gate, lease)
	if ferr := lease.Finish(res, 7); ferr != nil {
		rig.t.Fatal(ferr)
	}
	if err != nil {
		rig.t.Fatal(err)
	}
	if rig.sites() != before+1 {
		rig.t.Fatalf("the run started %d practice sites", rig.sites()-before)
	}
	out.res, out.site = res, rig.last()
	rig.noSiteRunning()
	if trial {
		rec, _, err := rig.r.Skills.Result(teachProject, "read-portfolio", ref, session)
		if err != nil {
			rig.t.Fatal(err)
		}
		out.trial = rec
	}
	return out
}

// dumpRun is a run, for a failure message.
func dumpRun(r ran) string {
	b, _ := json.MarshalIndent(r.res, "", " ")
	return string(b)
}

// mutationsOf sums the mutations of practice sites.
func mutationsOf(sites ...*practicesite.Site) []string {
	var out []string
	for _, s := range sites {
		out = append(out, s.Mutations()...)
	}
	return out
}

// plainText is every text a run's log holds, its tool calls' titles and results.
func plainText(items []event.Item) string {
	var b strings.Builder
	for _, it := range items {
		j, _ := json.Marshal(it.Body)
		b.Write(j)
		b.WriteByte('\n')
	}
	return b.String()
}
