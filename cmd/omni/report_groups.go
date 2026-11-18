package main

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Groups are an optional view; the existing sessions array remains per-session.
type reportGroup struct {
	ID       string   `json:"id"`
	Sessions []string `json:"sessions"`
	reportTotals
	// Budget is a team's standing against its budget for the month, with --by team. It
	// is absent for a team with no budget and for spend no team claims.
	Budget *reportBudget `json:"budget,omitempty"`
}

// reportBudget is a team's spend this UTC month against its budget. Spent is the known
// part of it: with complete false some calls couldn't be priced, so the spend is a
// floor, and an ok status only says it was ok so far.
type reportBudget struct {
	Month        string  `json:"month"`
	BudgetUSD    int64   `json:"budget_usd"`
	SpentUSD     float64 `json:"spent_usd"`
	RemainingUSD float64 `json:"remaining_usd"` // negative when over
	Status       string  `json:"status"`        // ok, near or over
	Complete     bool    `json:"complete"`
}

// noProject is the --by project group for work that ran in no project.
const noProject = "none"

type reportGrouping struct {
	teams    *ledger.Chargeback
	spelled  map[string]string // folders as project.Canonical spells them
	meta     map[event.SessionID]event.SessionMeta
	entries  map[event.SessionID][]event.Entry
	selected event.SessionID
}

func readReportGrouping(ctx context.Context, store sessionlog.Store, ids []event.SessionID, by string) (reportGrouping, error) {
	g := reportGrouping{spelled: map[string]string{}, meta: map[event.SessionID]event.SessionMeta{}, entries: map[event.SessionID][]event.Entry{}}
	if by == "" {
		return g, nil
	}
	for _, id := range ids {
		m, err := store.Get(ctx, id)
		if errors.Is(err, sessionlog.ErrNotFound) {
			continue
		}
		if err != nil {
			return g, err
		}
		g.meta[id] = m
		if (by == "peer" || by == "team") && m.Kind == "native" {
			g.entries[id], err = store.Peek(ctx, id, 0)
			if err != nil {
				return g, err
			}
		}
	}
	return g, nil
}

func (g reportGrouping) parent(id event.SessionID) event.SessionID {
	m := g.meta[id]
	if m.Parent != nil && m.Parent.Session != "" {
		return m.Parent.Session
	}
	return m.ForkOf
}

// lineage stops on missing metadata and cycles. A cycle uses its smallest ID
// as root so all members still roll up together, independently of read order.
func (g reportGrouping) lineage(id event.SessionID) []event.SessionID {
	var path []event.SessionID
	for id != "" {
		if i := slices.Index(path, id); i >= 0 {
			path = append(path, slices.Min(path[i:]))
			break
		}
		path = append(path, id)
		id = g.parent(id)
	}
	return path
}

func (g reportGrouping) descendants(id event.SessionID) []event.SessionID {
	out := []event.SessionID{id}
	for candidate := range g.meta {
		if candidate != id && slices.Contains(g.lineage(candidate), id) {
			out = append(out, candidate)
		}
	}
	slices.Sort(out)
	return out
}

func (g reportGrouping) inheritedPeer(id event.SessionID, seen map[event.SessionID]bool) string {
	if seen[id] {
		return ""
	}
	seen[id] = true
	m := g.meta[id]
	if m.Wake != nil {
		return m.Wake.PeerKey
	}
	if m.Parent != nil {
		entries := g.entries[m.Parent.Session]
		peers := ledger.PeersByTurn(entries)
		for _, e := range entries {
			if call, ok := e.Item.Body.(event.ToolCall); ok && call.ToolCallID == m.Parent.ToolCallID {
				if peer, explicit := peers[e.TurnID]; explicit {
					return peer
				}
			}
		}
		return g.inheritedPeer(m.Parent.Session, seen)
	}
	return ""
}

func (g reportGrouping) attribute(id event.SessionID, rows []ledger.Row) {
	peer := g.inheritedPeer(id, map[event.SessionID]bool{})
	turns := ledger.PeersByTurn(g.entries[id])
	for i := range rows {
		_, explicit := turns[event.TurnID(rows[i].Turn)]
		if explicit && g.meta[id].Wake == nil {
			continue
		}
		if rows[i].Peer == "" && (rows[i].Source == "" || rows[i].Source == "session_turn") {
			rows[i].Peer = peer
		}
	}
}

func (g reportGrouping) groups(by string, prices *ledger.PriceTable, rows []ledger.Row, sessions []reportSession) []reportGroup {
	groupRows := map[string][]ledger.Row{}
	members := map[string]map[string]bool{}
	key := func(session string, row ledger.Row) string {
		switch by {
		case "peer":
			return cmp.Or(row.Peer, "local")
		case "project":
			return cmp.Or(string(g.meta[event.SessionID(session)].ProjectID), noProject)
		case "team":
			return g.team(session, row.Peer)
		}
		if session == "" {
			return "local"
		}
		if g.selected != "" {
			return string(g.selected)
		}
		path := g.lineage(event.SessionID(session))
		return string(path[len(path)-1])
	}
	add := func(k, session string) {
		if members[k] == nil {
			members[k] = map[string]bool{}
		}
		if session != "" {
			members[k][session] = true
		}
	}
	for _, row := range rows {
		k := key(row.Session, row)
		groupRows[k] = append(groupRows[k], row)
		add(k, row.Session)
	}
	// Missing recordings must keep their unknown cost in the grouped view.
	unknown := map[string]bool{}
	for _, s := range sessions {
		if s.Calls != 0 {
			continue
		}
		k := key(s.ID, ledger.Row{Peer: g.inheritedPeer(event.SessionID(s.ID), map[event.SessionID]bool{})})
		add(k, s.ID)
		if !s.CostComplete {
			unknown[k] = true
		}
	}
	out := []reportGroup{}
	for k, ids := range members {
		total := totalReport(prices, groupRows[k])
		if unknown[k] {
			total.CostComplete, total.TokensComplete, total.CacheHitRate = false, false, nil
			if len(groupRows[k]) == 0 {
				total.CostUSD = nil
			}
		}
		group := reportGroup{ID: k, Sessions: []string{}, reportTotals: total}
		for id := range ids {
			group.Sessions = append(group.Sessions, id)
		}
		slices.Sort(group.Sessions)
		out = append(out, group)
	}
	slices.SortFunc(out, func(a, b reportGroup) int {
		return cmp.Or(compareReportCost(a.CostUSD, b.CostUSD), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// team is the team some work is charged to: its session's project or folders, or else
// the device that asked for it. Work no team claims is unassigned.
func (g *reportGrouping) team(session, peer string) string {
	m := g.meta[event.SessionID(session)]
	var folders []string
	for _, f := range m.Folders {
		if f.Access == event.AccessRW {
			folders = append(folders, g.canonical(f.Path))
		}
	}
	if name, ok := g.teams.Team(string(m.ProjectID), folders, peer); ok {
		return name
	}
	return org.Unassigned
}

// budgets puts every team the policy declares among the groups, and gives each that
// has a budget its standing for the month: what the team spent from the start of the
// UTC month, in calls of any session, against it.
func (g *reportGrouping) budgets(prices *ledger.PriceTable, groups []reportGroup, month []ledger.Row, monthName string, sessions []reportSession, untimed bool) []reportGroup {
	have := map[string]bool{}
	for _, grp := range groups {
		have[grp.ID] = true
	}
	for _, t := range g.teams.Teams() {
		if !have[t.Name] {
			groups = append(groups, reportGroup{ID: t.Name, Sessions: []string{}, reportTotals: totalReport(prices, nil)})
		}
	}
	// A session with no recording has a cost that is unknown, and no time to say it is
	// not this month's: its team's budget is a floor.
	unknown := map[string]bool{}
	for _, s := range sessions {
		if s.Calls == 0 && !s.CostComplete {
			unknown[g.team(s.ID, g.inheritedPeer(event.SessionID(s.ID), map[event.SessionID]bool{}))] = true
		}
	}
	spent := map[string][]ledger.Row{}
	for _, row := range month {
		name := g.team(row.Session, row.Peer)
		spent[name] = append(spent[name], row)
	}
	for _, t := range g.teams.Teams() {
		if t.BudgetUSD == nil {
			continue
		}
		i := slices.IndexFunc(groups, func(grp reportGroup) bool { return grp.ID == t.Name })
		total := totalReport(prices, spent[t.Name])
		b := reportBudget{Month: monthName, BudgetUSD: *t.BudgetUSD, Complete: total.CostComplete && !unknown[t.Name] && !untimed}
		if total.CostUSD != nil {
			b.SpentUSD = *total.CostUSD
		}
		b.Status, b.RemainingUSD = ledger.BudgetStatus(b.SpentUSD, b.BudgetUSD)
		groups[i].Budget = &b
	}
	slices.SortFunc(groups, func(a, b reportGroup) int {
		return cmp.Or(compareReportCost(a.CostUSD, b.CostUSD), cmp.Compare(a.ID, b.ID))
	})
	return groups
}

// canonical is a folder spelled as project folders are: symlinks resolved, and the
// way the disk spells it. One it can't resolve stays as it was.
func (g *reportGrouping) canonical(path string) string {
	if got, ok := g.spelled[path]; ok {
		return got
	}
	got, err := project.Canonical(path)
	if err != nil {
		got = path
	}
	if g.spelled == nil {
		g.spelled = map[string]string{}
	}
	g.spelled[path] = got
	return got
}
