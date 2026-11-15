package skillrun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// With recorded skills off, which is the default, no run starts and so no practice
// browser launches, whatever a run asks for.
func TestOffMeansNoPracticeBrowser(t *testing.T) {
	var f Fixtures
	x, err := f.Start(&broker{})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	dir := t.TempDir()
	for _, enabled := range []func() bool{nil, func() bool { return false }} {
		h := NewHost(HostOptions{Enabled: enabled, Dir: dir, Fixtures: &f})
		_, err := h.Start(context.Background(), RunOptions{ID: "r1", Sink: &logSink{}, Sites: []string{x.Origin()}})
		if !errors.Is(err, ErrOff) {
			t.Fatalf("started with recorded skills off: %v", err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a run left %v", entries)
	}
	// Nor is the practice browser in what sessions are given.
	for _, d := range firstparty.Catalog() {
		if d.Name == firstparty.PracticeBrowserName || d.Tier == event.TierPractice {
			t.Fatal("the practice browser is in the sessions' catalog")
		}
	}
	if !strings.Contains(ErrOff.Error(), "recorded_skills") {
		t.Errorf("%v", ErrOff)
	}
}

func TestValidate(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	good := func() *Plan {
		p := portfolioPlan()
		p.Identity.Account.IDHMAC = IdentityHMAC(key, LogicalOrigin, "", personAccount)
		return p
	}
	if err := Validate(good()); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*Plan){
		"newer schema":       func(p *Plan) { p.IRSchema = 2 },
		"unknown op":         func(p *Plan) { p.Steps[0].Op = "eval" },
		"step twice":         func(p *Plan) { p.Steps[1].StepID = "s1" },
		"unknown param":      func(p *Plan) { p.Steps[3].Value.Param = "when" },
		"query in post.path": func(p *Plan) { p.Steps[2].Post.Path = "/accounts/*/holdings?as_of=*" },
		"short bootstrap":    func(p *Plan) { p.Identity.Bootstrap = []string{"s1"} },
		"unbound account":    func(p *Plan) { p.Identity.Account.IDHMAC = "" },
		"no identity":        func(p *Plan) { p.Identity = nil },
		"no class":           func(p *Plan) { p.Steps[2].Class = "" },
		"class from nowhere": func(p *Plan) { p.Steps[2].Class = "pay" },
		"navigate off site":  func(p *Plan) { p.Steps[0].Path = "//evil.example/x" },
		"no outputs":         func(p *Plan) { p.Steps = p.Steps[:5] },
		"bad origin":         func(p *Plan) { p.Origins = []string{"https://x.example/path"} },
		"empty prefix":       func(p *Plan) { p.Identity.Currency.Prefix = " " },
		"pattern without id": func(p *Plan) { p.Identity.Account.Source.Pattern = "/accounts/*" },
		"bad attr": func(p *Plan) {
			p.Identity.Account.Source = Source{StepID: "s2", Kind: "attr", Target: &Locator{Role: "main"}, Attr: "onclick"}
		},
		"type from later":   func(p *Plan) { p.Steps[3].Value = &Value{Output: "portfolio_total"} },
		"output on a click": func(p *Plan) { p.Steps[2].Output = "x" },
	}
	for name, f := range bad {
		p := good()
		f(p)
		if err := Validate(p); err == nil {
			t.Errorf("%s: valid", name)
		}
	}
}

// A step that started and never ended: at type or above it may have taken effect, so
// it is outcome_unknown; below, not_executed. A torn last line wasn't synced, so it
// wasn't sent.
func TestRecoverAfterARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal")
	j, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(j.Started("s1", event.ClassNavigate))
	must(j.Ended("s1", ConfirmedExecuted))
	must(j.Started("s2", event.ClassNavigate))
	must(j.Started("s4", event.ClassType))
	must(j.Started("s5", event.ClassSubmit))
	j.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"kind":"step_started","step_id":"s6"`)
	f.Close()
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("journal mode %v", info.Mode())
	}
	got, err := Recover(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []Recovered{
		{"s1", event.ClassNavigate, ConfirmedExecuted, true},
		{"s2", event.ClassNavigate, NotExecuted, false},
		{"s4", event.ClassType, OutcomeUnknown, false},
		{"s5", event.ClassSubmit, OutcomeUnknown, false},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestIdentityHMACNormalises(t *testing.T) {
	k := []byte("0123456789abcdef")
	a := IdentityHMAC(k, LogicalOrigin, "", "BRK-4821-7731")
	if a != IdentityHMAC(k, LogicalOrigin, "", " brk 4821 7731 ") {
		t.Error("not normalised")
	}
	for _, other := range [][3]string{{LogicalOrigin, "", "BRK-4821-0042"}, {"http://127.0.0.1:1", "", "BRK-4821-7731"}, {LogicalOrigin, "ws2", "BRK-4821-7731"}} {
		if a == IdentityHMAC(k, other[0], other[1], other[2]) {
			t.Errorf("%v gives the same HMAC", other)
		}
	}
}

// A source is shown through its template: the account's place is {account}, whoever's
// it is, and a segment that is the account's id is too, wherever it is.
func TestSourceTemplate(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	p := portfolioPlan()
	p.Identity.Account.IDHMAC = IdentityHMAC(key, LogicalOrigin, "", personAccount)
	in := &interp{p: p, o: Options{Key: key, Origins: map[string]string{LogicalOrigin: "http://127.0.0.1:9"}}, url: "http://127.0.0.1:9/"}
	for raw, want := range map[string]string{
		"/accounts/" + personAccount + "/holdings": "/accounts/{account}/holdings",
		"/accounts/" + otherAccount + "/holdings":  "/accounts/{account}/holdings",
		"/accounts/" + personAccount:               "/accounts/{account}",
		"/export/brk-4821-7731/x":                  "/export/{account}/x",
		"/help":                                    "/help",
	} {
		if got := in.template(raw); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
	p.Identity.Account.Source = Source{StepID: "s2", Kind: "attr", Target: &Locator{Role: "main"}, Attr: "data-account-id"}
	if got := in.template("/a/" + personAccount); got != "/a/{account}" {
		t.Errorf("attr source: %s", got)
	}
}

func TestMoney(t *testing.T) {
	for in, want := range map[string]int64{"$11,020.50": 1102050, "-$721.00": -72100, "$0.00": 0, "1,000": 100000} {
		if got, ok := cents(in); !ok || got != want {
			t.Errorf("%s: %d", in, got)
		}
	}
	if money(1102050) != "$11,020.50" || money(-72100) != "-$721.00" {
		t.Error(money(1102050), money(-72100))
	}
}

// The skillrun role's floor: no shell, no edits, no children, no notes.
func TestSkillrunRoleFloor(t *testing.T) {
	user, err := policy.Parse("user", "tool bash * allow\ntool edit * allow\ntool spawn * allow")
	if err != nil {
		t.Fatal(err)
	}
	rules := policy.New(policy.Layers{Role: event.RoleSkillrun, User: user})
	for _, tool := range []string{"bash", "edit", "spawn"} {
		v, err := rules.Check(context.Background(), policy.Query{Subject: event.Subject{Type: policy.SubjectTool, Tool: tool}})
		if err != nil || v.Decision != policy.Deny {
			t.Errorf("%s: %+v %v", tool, v, err)
		}
	}
}
