package org

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const teamsTOML = `
[[teams]]
name = "platform"
projects = ["prj_platform", "/work/platform/**"]
peers = ["SHA256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "alice-laptop"]
monthly_budget_usd = 500

[[teams]]
name = "research"
projects = ["prj_research"]
`

func TestTeamsAreRead(t *testing.T) {
	f := newFixture(t)
	f.mdm("org = \"acme\"\nversion = 1\n" + teamsTOML)
	p := wantPolicy(t, Load(f.src), ViaMDM, 1)
	if len(p.Teams) != 2 {
		t.Fatalf("teams: %+v", p.Teams)
	}
	a, b := p.Teams[0], p.Teams[1]
	if a.Name != "platform" || !slices.Equal(a.Projects, []string{"prj_platform", "/work/platform/**"}) ||
		!slices.Equal(a.Peers, []string{"SHA256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "alice-laptop"}) || a.BudgetUSD == nil || *a.BudgetUSD != 500 {
		t.Fatalf("platform: %+v", a)
	}
	if b.Name != "research" || b.BudgetUSD != nil || len(b.Peers) != 0 {
		t.Fatalf("a team with no budget has none: %+v", b)
	}
}

func TestTeamsAreRefusedAsStrictlyAsTheRest(t *testing.T) {
	for name, tc := range map[string]struct{ toml, want string }{
		"unknown key":             {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\nlimit = 3\n", "teams.limit is not something"},
		"unknown top-level table": {"[teamz]\nx = 1\n", "teamz"},
		"negative budget":         {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\nmonthly_budget_usd = -5\n", "below 0"},
		"zero budget":             {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\nmonthly_budget_usd = 0\n", "above 0"},
		"fractional budget":       {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\nmonthly_budget_usd = 10.5\n", "whole number"},
		"huge budget":             {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\nmonthly_budget_usd = 1e15\n", "whole number"},
		"string budget":           {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\nmonthly_budget_usd = \"500\"\n", "monthly_budget_usd"},
		"duplicate team":          {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\n[[teams]]\nname = \"a\"\nprojects = [\"q\"]\n", "already declared"},
		"duplicate by case":       {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\n[[teams]]\nname = \"A\"\nprojects = [\"q\"]\n", "already declared"},
		"no name":                 {"[[teams]]\nprojects = [\"p\"]\n", "name is missing"},
		"padded name":             {"[[teams]]\nname = \" a\"\nprojects = [\"p\"]\n", "name is missing"},
		"reserved name":           {"[[teams]]\nname = \"Unassigned\"\nprojects = [\"p\"]\n", "no team can have it"},
		"no members":              {"[[teams]]\nname = \"a\"\nmonthly_budget_usd = 5\n", "no projects or peers"},
		"empty project":           {"[[teams]]\nname = \"a\"\nprojects = [\"\"]\n", "empty, padded"},
		"project in two teams":    {"[[teams]]\nname = \"a\"\nprojects = [\"p\"]\n[[teams]]\nname = \"b\"\nprojects = [\"p\"]\n", "already \"a\"'s"},
		"project twice":           {"[[teams]]\nname = \"a\"\nprojects = [\"p\", \"p\"]\n", "twice"},
		"peer in two teams":       {"[[teams]]\nname = \"a\"\npeers = [\"x\"]\n[[teams]]\nname = \"b\"\npeers = [\"x\"]\n", "already \"a\"'s"},
		"relative path":           {"[[teams]]\nname = \"a\"\nprojects = [\"work/x\"]\n", "neither a project ID"},
		"unclean path":            {"[[teams]]\nname = \"a\"\nprojects = [\"/work/../x\"]\n", "clean path"},
		"nested patterns":         {"[[teams]]\nname = \"a\"\nprojects = [\"/work/**\"]\n[[teams]]\nname = \"b\"\nprojects = [\"/work/platform/**\"]\n", "overlaps"},
		"nested the other way":    {"[[teams]]\nname = \"a\"\nprojects = [\"/work/platform/*\"]\n[[teams]]\nname = \"b\"\nprojects = [\"/work/**\"]\n", "overlaps"},
		"same pattern":            {"[[teams]]\nname = \"a\"\nprojects = [\"/work/x\"]\n[[teams]]\nname = \"b\"\nprojects = [\"/work/x\"]\n", "already"},
		"fingerprint in a case":   {"[[teams]]\nname = \"a\"\npeers = [\"%s\"]\n[[teams]]\nname = \"b\"\npeers = [\"%s\"]\n", "already"},
		"short fingerprint":       {"[[teams]]\nname = \"a\"\npeers = [\"SHA256:abc\"]\n", "neither a fingerprint"},
		"peer name in capitals":   {"[[teams]]\nname = \"a\"\npeers = [\"Alice\"]\n", "neither a fingerprint"},
		"bad pattern":             {"[[teams]]\nname = \"a\"\nprojects = [\"/work/[\"]\n", "project path"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			toml := tc.toml
			if strings.Contains(toml, "%s") {
				toml = fmt.Sprintf(toml, "SHA256:"+strings.Repeat("a", 43), "SHA256:"+strings.Repeat("A", 43))
			}
			f.mdm("org = \"acme\"\nversion = 1\n" + toml)
			wantErr(t, Load(f.src), tc.want)
		})
	}
}
