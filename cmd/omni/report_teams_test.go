package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// The fixture's clock: the report is run at noon on 17 November, so the default
// seven days start at noon on the 10th, and the month at midnight on the 1st.
var teamsNow = time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)

// teamsRoot is a sessions directory of wrapped sessions with usage rows at set times.
// A million output tokens on claude-sonnet-4-6 is $15, so every figure is round.
func teamsRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "sessions")
	store := sessionlog.NewStore(root)
	rw := func(path string) []event.Folder { return []event.Folder{{Path: path, Access: event.AccessRW}} }
	type call struct {
		at      time.Time
		million int64
		peer    string
	}
	day := func(d, h, m, s int) time.Time { return time.Date(2026, 11, d, h, m, s, 0, time.UTC) }
	for _, sess := range []struct {
		meta  event.SessionMeta
		calls []call
	}{
		// Platform's project. The first call is the last second of October.
		{event.SessionMeta{ID: "plat", ProjectID: "prj_platform"}, []call{
			{time.Date(2026, 10, 31, 23, 59, 59, 0, time.UTC), 2, ""}, // $30, last month
			{day(1, 0, 0, 0), 2, ""},                                  // $30, the month's first instant
			{day(12, 9, 0, 0), 2, ""},                                 // $30, in the week too
			{day(17, 11, 59, 59), 1, ""},                              // $15, a second before the report
			{day(17, 12, 0, 1), 5, ""},                                // after the report: not counted
		}},
		// A session in no known project, in a folder platform's pattern claims.
		{event.SessionMeta{ID: "path", ProjectID: "prj_elsewhere", Folders: rw("/work/platform/svc")}, []call{{day(16, 8, 0, 0), 1, ""}}}, // $15
		// Research spent most of its month before the week the report starts at.
		{event.SessionMeta{ID: "res", ProjectID: "prj_research"}, []call{{day(5, 8, 0, 0), 4, ""}}}, // $60
		// Work a paired device asked for, in a project no team has.
		{event.SessionMeta{ID: "asked", ProjectID: "prj_loose"}, []call{{day(15, 8, 0, 0), 1, "SHA256:ops"}}}, // $15
		// Nobody's.
		{event.SessionMeta{ID: "stray", ProjectID: "prj_loose"}, []call{{day(16, 8, 0, 0), 1, ""}}}, // $15
		{event.SessionMeta{ID: "noproject"}, []call{{day(16, 9, 0, 0), 1, ""}}},                     // $15
	} {
		sess.meta.Kind = "wrapped:claude"
		log, lease, err := store.Create(context.Background(), sess.meta)
		if err != nil {
			t.Fatal(err)
		}
		log.Close()
		lease.Release()
		dir, _ := sessionlog.Dir(root, sess.meta.ID)
		var data []byte
		for i, c := range sess.calls {
			zero, out := int64(0), c.million*1_000_000
			row := ledger.Row{Seq: i + 1, Agent: "claude", Provider: ledger.ProviderAnthropic, Model: "claude-sonnet-4-6", Status: 200, Time: c.at, Peer: c.peer,
				Tokens: ledger.Tokens{Uncached: &zero, CacheRead: &zero, CacheWrite: &zero, Output: &out}}
			line, _ := json.Marshal(row)
			data = append(data, append(line, '\n')...)
		}
		if err := os.WriteFile(filepath.Join(dir, ledger.RowsFile), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func teamsChargeback() *ledger.Chargeback {
	b := func(n int64) *int64 { return &n }
	return ledger.NewChargeback([]org.Team{
		{Name: "platform", Projects: []string{"prj_platform", "/work/platform/**"}, BudgetUSD: b(90)},
		{Name: "research", Projects: []string{"prj_research"}, BudgetUSD: b(50)},
		{Name: "ops", Peers: []string{"ops-box"}},
		{Name: "idle", Projects: []string{"prj_idle"}, BudgetUSD: b(10)},
	}, map[string]string{"SHA256:ops": "ops-box"})
}

func teamsReport(t *testing.T, by string, extra ...string) reportDocument {
	t.Helper()
	a, err := parseReportArgs(append([]string{"--by", by}, extra...))
	if err != nil {
		t.Fatal(err)
	}
	a.teams = teamsChargeback()
	doc, err := buildReport(context.Background(), teamsRoot(t), a, teamsNow, ledger.DefaultPrices())
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func groupByID(t *testing.T, doc reportDocument, id string) reportGroup {
	t.Helper()
	for _, g := range *doc.Groups {
		if g.ID == id {
			return g
		}
	}
	t.Fatalf("no group %q in %+v", id, *doc.Groups)
	return reportGroup{}
}

func TestReportByTeamSpendAndBudgets(t *testing.T) {
	t.Parallel()
	doc := teamsReport(t, "team")
	if doc.By != "team" || doc.Month != "2026-11" || doc.Groups == nil {
		t.Fatalf("doc: %+v", doc)
	}
	type want struct {
		calls     int
		weekUSD   float64
		budget    int64
		spentUSD  float64
		remaining float64
		status    string
	}
	for id, w := range map[string]want{
		// The week: the 12th ($30), the 16th by folder ($15) and the 17th ($15). The month
		// adds the 1st ($30), and takes in nothing from October or after the report.
		// $90 of $90 is not over.
		"platform": {3, 60, 90, 90, 0, ledger.BudgetNear},
		// Research's $60 was the 5th: not in the week, but in the month.
		"research": {0, 0, 50, 60, -10, ledger.BudgetOver},
		"idle":     {0, 0, 10, 0, 10, ledger.BudgetOK},
	} {
		g := groupByID(t, doc, id)
		if g.Calls != w.calls || g.CostUSD == nil || *g.CostUSD != w.weekUSD {
			t.Errorf("%s: calls %d, week %v; want %d, %v", id, g.Calls, g.CostUSD, w.calls, w.weekUSD)
		}
		b := g.Budget
		if b == nil || b.Month != "2026-11" || b.BudgetUSD != w.budget || b.SpentUSD != w.spentUSD || b.RemainingUSD != w.remaining || b.Status != w.status || !b.Complete {
			t.Errorf("%s budget: %+v; want %+v", id, b, w)
		}
	}
	// A peer's work, by the name this device gives it, and a team with no budget.
	if g := groupByID(t, doc, "ops"); g.Calls != 1 || *g.CostUSD != 15 || g.Budget != nil {
		t.Errorf("ops: %+v", g)
	}
	// Spend no team claims, a project with none included.
	if g := groupByID(t, doc, "unassigned"); g.Calls != 2 || *g.CostUSD != 30 || g.Budget != nil || !reflect.DeepEqual(g.Sessions, []string{"noproject", "stray"}) {
		t.Errorf("unassigned: %+v", g)
	}
	if doc.Total.Calls != 6 {
		t.Errorf("total calls %d: the report's own window is untouched", doc.Total.Calls)
	}
}

func TestReportByTeamBudgetIgnoresTheWindow(t *testing.T) {
	t.Parallel()
	// One hour of window: nearly none of the month's calls are in it.
	doc := teamsReport(t, "team", "--since", "1h")
	if b := groupByID(t, doc, "platform").Budget; b == nil || b.SpentUSD != 90 || b.Status != ledger.BudgetNear {
		t.Fatalf("platform: %+v", b)
	}
	if g := groupByID(t, doc, "platform"); g.Calls != 1 || *g.CostUSD != 15 {
		t.Fatalf("the window still applies to the totals: %+v", g)
	}
	// A window reaching past the month's start doesn't pull October in.
	doc = teamsReport(t, "team", "--since", "30d")
	if b := groupByID(t, doc, "platform").Budget; b.SpentUSD != 90 {
		t.Fatalf("October counted: %+v", b)
	}
	if g := groupByID(t, doc, "platform"); *g.CostUSD != 120 {
		t.Fatalf("30 days of platform are $120: %+v", g)
	}
}

func TestReportByTeamMonthTurnsAtMidnightUTC(t *testing.T) {
	t.Parallel()
	root := teamsRoot(t)
	a, _ := parseReportArgs([]string{"--by", "team"})
	a.teams = teamsChargeback()
	// The report run a second into 1 November sees the last second of October's call
	// as last month's, and the month so far as the one call at midnight.
	at := time.Date(2026, 11, 1, 0, 0, 1, 0, time.UTC)
	doc, err := buildReport(context.Background(), root, a, at, ledger.DefaultPrices())
	if err != nil {
		t.Fatal(err)
	}
	if b := groupByID(t, doc, "platform").Budget; doc.Month != "2026-11" || b.SpentUSD != 30 || b.Status != ledger.BudgetOK {
		t.Fatalf("1 Nov 00:00:01: %s %+v", doc.Month, b)
	}
	// The second before, it is still October, and October's last call is the month's.
	at = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(-time.Nanosecond)
	doc, err = buildReport(context.Background(), root, a, at, ledger.DefaultPrices())
	if err != nil {
		t.Fatal(err)
	}
	if b := groupByID(t, doc, "platform").Budget; doc.Month != "2026-10" || b.SpentUSD != 30 {
		t.Fatalf("31 Oct 23:59:59.999999999: %s %+v", doc.Month, b)
	}
}

func TestReportByTeamOutput(t *testing.T) {
	t.Parallel()
	doc := teamsReport(t, "team")
	var out, diag bytes.Buffer
	if err := printReport(&out, &diag, doc, false); err != nil {
		t.Fatal(err)
	}
	const want = `                    COST      INPUT      WRITE       READ     OUTPUT     HIT
TOTAL          $105.0000          0          0          0    7000000       -
platform (team)
                $60.0000          0          0          0    4000000       -
  budget 2026-11: $90.0000 of $90, $0.0000 left, near
unassigned (team)
                $30.0000          0          0          0    2000000       -
ops (team)
                $15.0000          0          0          0    1000000       -
idle (team)
                 $0.0000          0          0          0          0       -
  budget 2026-11: $0.0000 of $10, $10.0000 left, ok
research (team)
                 $0.0000          0          0          0          0       -
  budget 2026-11: $60.0000 of $50, $10.0000 over, over
`
	if out.String() != want || diag.Len() != 0 {
		t.Fatalf("output:\n%s\nwant:\n%s\nstderr: %q", out.String(), want, diag.String())
	}
	out.Reset()
	if err := printReport(&out, &diag, doc, true); err != nil {
		t.Fatal(err)
	}
	var decoded reportDocument
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || !reflect.DeepEqual(doc, decoded) {
		t.Fatalf("round trip: %v", err)
	}
	if !strings.Contains(out.String(), `"status": "over"`) || !strings.Contains(out.String(), `"month": "2026-11"`) {
		t.Fatal(out.String())
	}
}

func TestReportByTeamFloorWhenSomethingIsUnpriced(t *testing.T) {
	t.Parallel()
	root := teamsRoot(t)
	// A model with no price, in platform's project, this month.
	dir, _ := sessionlog.Dir(root, "plat")
	zero, out := int64(0), int64(1000)
	row := ledger.Row{Seq: 9, Agent: "claude", Provider: ledger.ProviderAnthropic, Model: "model-nobody-priced", Status: 200, Time: teamsNow.Add(-time.Hour),
		Tokens: ledger.Tokens{Uncached: &zero, CacheRead: &zero, CacheWrite: &zero, Output: &out}}
	line, _ := json.Marshal(row)
	f, err := os.OpenFile(filepath.Join(dir, ledger.RowsFile), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(append(line, '\n'))
	f.Close()
	a, _ := parseReportArgs([]string{"--by", "team"})
	a.teams = teamsChargeback()
	doc, err := buildReport(context.Background(), root, a, teamsNow, ledger.DefaultPrices())
	if err != nil {
		t.Fatal(err)
	}
	b := groupByID(t, doc, "platform").Budget
	if b == nil || b.Complete || b.SpentUSD != 90 {
		t.Fatalf("a floor says so: %+v", b)
	}
	var text, diag bytes.Buffer
	printReport(&text, &diag, doc, false)
	if !strings.Contains(text.String(), "budget 2026-11: $90.0000+ of $90") {
		t.Fatal(text.String())
	}
}

func TestReportByProject(t *testing.T) {
	t.Parallel()
	a, _ := parseReportArgs([]string{"--by", "project"})
	doc, err := buildReport(context.Background(), teamsRoot(t), a, teamsNow, ledger.DefaultPrices())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, g := range *doc.Groups {
		got[g.ID] = *g.CostUSD
	}
	// The week's: platform's 12th and 17th, the path session's project, the loose
	// project's two sessions, and the session with no project.
	want := map[string]float64{"prj_platform": 45, "prj_elsewhere": 15, "prj_loose": 30, noProject: 15}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("projects: %v; want %v", got, want)
	}
	var out, diag bytes.Buffer
	printReport(&out, &diag, doc, false)
	if !strings.Contains(out.String(), "(no project) (project)") || strings.Contains(out.String(), "budget") {
		t.Fatal(out.String())
	}
}

func TestReportByPeerStillWorksAndTeamNeedsAPolicy(t *testing.T) {
	t.Parallel()
	a, err := parseReportArgs([]string{"--by", "team"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = buildReport(context.Background(), teamsRoot(t), a, teamsNow, ledger.DefaultPrices())
	var f *failure
	if err == nil || !errors.As(err, &f) || f.code != exitUsage || !strings.Contains(f.msg, "[[teams]]") {
		t.Fatalf("no policy: %v", err)
	}
	for _, args := range [][]string{{"--by", "team", "--session", "plat"}, {"--by=team", "--session=plat"}} {
		if _, err := parseReportArgs(args); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if _, err := parseReportArgs([]string{"--by", "squad"}); err == nil || !strings.Contains(err.Error(), "peer, tree, project or team") {
		t.Fatalf("unknown --by: %v", err)
	}
	// With no organization on the device there are no teams to report by.
	if _, err := orgTeams(t.TempDir()); err == nil || !strings.Contains(err.Error(), "[[teams]]") {
		t.Fatalf("orgTeams: %v", err)
	}
}

func TestReportHelpSaysBudgetsAreOnlyReported(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"--by peer|tree|project|team", "unassigned", "near (80% or more)", "Budgets are reported only"} {
		if !strings.Contains(reportHelp, want) {
			t.Errorf("help doesn't say %q", want)
		}
	}
}

func TestOnlyLivePinsGiveTheirNames(t *testing.T) {
	t.Parallel()
	key := func(b byte) ed25519.PublicKey {
		return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{b}, 32)).Public().(ed25519.PublicKey)
	}
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	list := []peerproto.Peer{
		{Name: "live", Identity: key(1)},
		{Name: "revoked", Identity: key(2), Revoked: true},
		{Name: "replaced", Identity: key(3), SucceededAt: now.Add(-time.Hour)},
		{Name: "expired", Identity: key(4), GrantUntil: now.Add(-time.Hour)},
		{Identity: key(5)},
	}
	got := liveNames(list, now)
	if len(got) != 1 || got[identity.Fingerprint(key(1))] != "live" {
		t.Fatalf("names: %v", got)
	}
}

func TestTeamFolderPatternsAreSpelledLikeSessionFolders(t *testing.T) {
	t.Parallel()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	canon, err := project.Canonical(real)
	if err != nil {
		t.Fatal(err)
	}
	teams, err := canonicalTeams([]org.Team{{Name: "a", Projects: []string{"prj_x", link + "/svc/**", link}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"prj_x", canon + "/svc/**", canon}
	if !reflect.DeepEqual(teams[0].Projects, want) {
		t.Fatalf("projects: %v; want %v", teams[0].Projects, want)
	}
	// A session in the folder by either name is the team's.
	c := ledger.NewChargeback(teams, nil)
	g := &reportGrouping{spelled: map[string]string{}}
	if got, ok := c.Team("", []string{g.canonical(filepath.Join(link, "svc", "api"))}, ""); !ok || got != "a" {
		t.Fatalf("by the link: %q %v", got, ok)
	}
}

// A call with no time may be this month's, and a session with no recording has no
// time at all: neither can leave a budget looking complete. Another month's unpriced
// call doesn't make this month's incomplete.
func TestBudgetCompletenessIsThisMonths(t *testing.T) {
	t.Parallel()
	zero, out := int64(0), int64(1000)
	unpriced := func(at time.Time) ledger.Row {
		return ledger.Row{Seq: 9, Agent: "claude", Provider: ledger.ProviderAnthropic, Model: "model-nobody-priced", Status: 200, Time: at,
			Tokens: ledger.Tokens{Uncached: &zero, CacheRead: &zero, CacheWrite: &zero, Output: &out}}
	}
	add := func(root string, row ledger.Row) {
		dir, _ := sessionlog.Dir(root, "plat")
		line, _ := json.Marshal(row)
		f, err := os.OpenFile(filepath.Join(dir, ledger.RowsFile), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(append(line, '\n'))
		f.Close()
	}
	run := func(root string) *reportBudget {
		a, _ := parseReportArgs([]string{"--by", "team"})
		a.teams = teamsChargeback()
		doc, err := buildReport(context.Background(), root, a, teamsNow, ledger.DefaultPrices())
		if err != nil {
			t.Fatal(err)
		}
		return groupByID(t, doc, "platform").Budget
	}
	// Last month's unpriced call, inside a 30-day window: this month is still complete.
	root := teamsRoot(t)
	add(root, unpriced(time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)))
	a, _ := parseReportArgs([]string{"--by", "team", "--since", "30d"})
	a.teams = teamsChargeback()
	doc, err := buildReport(context.Background(), root, a, teamsNow, ledger.DefaultPrices())
	if err != nil {
		t.Fatal(err)
	}
	if g := groupByID(t, doc, "platform"); g.CostComplete || !g.Budget.Complete {
		t.Fatalf("the window is incomplete and the month isn't: %+v %+v", g.CostComplete, g.Budget)
	}
	// An unpriced call this month.
	root = teamsRoot(t)
	add(root, unpriced(teamsNow.Add(-time.Hour)))
	if b := run(root); b.Complete {
		t.Fatalf("an unpriced call this month: %+v", b)
	}
	// A call with no time.
	root = teamsRoot(t)
	add(root, unpriced(time.Time{}))
	if b := run(root); b.Complete {
		t.Fatalf("an untimed call: %+v", b)
	}
	// A session with no recording, in the team's project.
	root = teamsRoot(t)
	store := sessionlog.NewStore(root)
	log, lease, err := store.Create(context.Background(), event.SessionMeta{ID: "gone", Kind: "wrapped:claude", ProjectID: "prj_platform"})
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	lease.Release()
	if b := run(root); b.Complete {
		t.Fatalf("a session with no recording: %+v", b)
	}
}
