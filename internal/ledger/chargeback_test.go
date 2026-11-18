package ledger

import (
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/policy/org"
)

const (
	fpA = "SHA256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func teamsFixture() *Chargeback {
	return NewChargeback([]org.Team{
		{Name: "platform", Projects: []string{"prj_platform", "/work/platform/**"}, Peers: []string{fpA, "alice-laptop"}},
		{Name: "research", Projects: []string{"prj_research", "/work/research"}, Peers: []string{"bob-desktop"}},
	}, map[string]string{"SHA256:bbb": "alice-laptop", "SHA256:ccc": "bob-desktop", "SHA256:zzz": "carol"})
}

func TestTeamMapping(t *testing.T) {
	c := teamsFixture()
	for name, tc := range map[string]struct {
		project string
		folders []string
		peer    string
		want    string
		ok      bool
	}{
		"project id":                         {"prj_research", nil, "", "research", true},
		"folder under a pattern":             {"prj_other", []string{"/work/platform/api/src"}, "", "platform", true},
		"the folder itself":                  {"", []string{"/work/research"}, "", "research", true},
		"a sibling isn't under it":           {"", []string{"/work/researchlab"}, "", "", false},
		"a folder past the pattern":          {"", []string{"/work/research/x"}, "", "", false},
		"peer by fingerprint":                {"", nil, fpA, "platform", true},
		"peer by device name":                {"", nil, "SHA256:ccc", "research", true},
		"a named peer of no team":            {"", nil, "SHA256:zzz", "", false},
		"an unknown peer":                    {"", nil, "SHA256:nope", "", false},
		"the project wins over a peer":       {"prj_research", nil, fpA, "research", true},
		"a folder wins over a peer":          {"", []string{"/work/platform/x"}, "SHA256:ccc", "platform", true},
		"an unmapped project, a mapped peer": {"prj_unmapped", []string{"/elsewhere"}, "SHA256:bbb", "platform", true},
		"nothing at all":                     {"", nil, "", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := c.Team(tc.project, tc.folders, tc.peer)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Team = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
	// Names aren't known without the paired devices: only fingerprints match.
	bare := NewChargeback(c.Teams(), nil)
	if got, ok := bare.Team("", nil, "SHA256:bbb"); ok {
		t.Fatalf("a name was matched with none known: %q", got)
	}
	if got, ok := bare.Team("", nil, fpA); !ok || got != "platform" {
		t.Fatalf("a fingerprint: %q, %v", got, ok)
	}
}

func TestBudgetStatus(t *testing.T) {
	for _, tc := range []struct {
		spent     float64
		budget    int64
		status    string
		remaining float64
	}{
		{0, 100, BudgetOK, 100},
		{79.99, 100, BudgetOK, 20.01},
		{80, 100, BudgetNear, 20},
		{99.99, 100, BudgetNear, 0.01},
		{100, 100, BudgetNear, 0},
		{100.01, 100, BudgetOver, -0.01},
		{250, 100, BudgetOver, -150},
		{0, 1, BudgetOK, 1},
	} {
		got, rem := BudgetStatus(tc.spent, tc.budget)
		if got != tc.status || rem < tc.remaining-1e-9 || rem > tc.remaining+1e-9 {
			t.Errorf("BudgetStatus(%v, %d) = %s, %v; want %s, %v", tc.spent, tc.budget, got, rem, tc.status, tc.remaining)
		}
	}
}

func TestMonthsAreUTC(t *testing.T) {
	// 23:30 on the 30th in New York is already December in UTC.
	ny := time.FixedZone("EST", -5*3600)
	at := time.Date(2026, 11, 30, 23, 30, 0, 0, ny)
	if got := MonthName(at); got != "2026-12" {
		t.Fatalf("month: %s", got)
	}
	if got := MonthStart(at); !got.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("start: %v", got)
	}
	end := time.Date(2026, 11, 30, 23, 59, 59, 999999999, time.UTC)
	if MonthName(end) != "2026-11" || MonthName(end.Add(time.Nanosecond)) != "2026-12" {
		t.Fatal("the month turns at midnight UTC")
	}
	if got := MonthStart(time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)); got.Month() != time.January || got.Day() != 1 {
		t.Fatalf("january: %v", got)
	}
}

// The first team in the policy's order wins, whether it claims by ID or by folder.
func TestTheFirstTeamWinsWhateverItClaimsBy(t *testing.T) {
	c := NewChargeback([]org.Team{
		{Name: "first", Projects: []string{"/work/**"}},
		{Name: "second", Projects: []string{"prj_second"}},
	}, nil)
	if got, _ := c.Team("prj_second", []string{"/work/x"}, ""); got != "first" {
		t.Fatalf("an earlier folder pattern lost to a later ID: %q", got)
	}
	if got, _ := c.Team("prj_second", []string{"/elsewhere"}, ""); got != "second" {
		t.Fatalf("by ID: %q", got)
	}
}

func TestPeerConflictsAreNamed(t *testing.T) {
	names := map[string]string{fpA: "alice-laptop", "SHA256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb": "bob-desktop"}
	teams := []org.Team{
		{Name: "a", Peers: []string{fpA}},
		{Name: "b", Peers: []string{"alice-laptop", "bob-desktop"}},
	}
	got := NewChargeback(teams, names).PeerConflicts()
	if len(got) != 1 || !strings.Contains(got[0], "alice-laptop") || !strings.Contains(got[0], "a and b") {
		t.Fatalf("conflicts: %v", got)
	}
	// With the device's names unknown, nothing can be said to overlap.
	if got := NewChargeback(teams, nil).PeerConflicts(); len(got) != 0 {
		t.Fatalf("without names: %v", got)
	}
}
