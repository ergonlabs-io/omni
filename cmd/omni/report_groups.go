package main

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Groups are an optional view; the existing sessions array remains per-session.
type reportGroup struct {
	ID       string   `json:"id"`
	Sessions []string `json:"sessions"`
	reportTotals
}

type reportGrouping struct {
	meta     map[event.SessionID]event.SessionMeta
	entries  map[event.SessionID][]event.Entry
	selected event.SessionID
}

func readReportGrouping(ctx context.Context, store sessionlog.Store, ids []event.SessionID, by string) (reportGrouping, error) {
	g := reportGrouping{meta: map[event.SessionID]event.SessionMeta{}, entries: map[event.SessionID][]event.Entry{}}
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
		if by == "peer" && m.Kind == "native" {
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
		if by == "peer" {
			return cmp.Or(row.Peer, "local")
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
