package ledger

import (
	"cmp"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
)

// SchemaScope is the scope of a usage item that reports tool definitions.
const SchemaScope = "tool_schema"

// SchemaRow is one source of tool definitions in a session: a line of the ledger
// saying what a server's tools cost, and what deferring them saved. A native
// session's rows are read from its log, where the rest of its usage is.
type SchemaRow struct {
	Session string `json:"session"`
	Source  string `json:"source"`
	Tools   int    `json:"tools"`

	// CatalogBytes is what the source offers, which is what the prompt didn't have
	// to carry. CatalogTokens is what that comes to.
	CatalogBytes  int64 `json:"catalog_bytes"`
	CatalogTokens int64 `json:"catalog_tokens"`
	// PromptBytes is what the model really got: names in the context, and the
	// definitions it asked for. PromptTokens is what that comes to.
	PromptBytes  int64 `json:"prompt_bytes"`
	PromptTokens int64 `json:"prompt_tokens"`

	Flags []string `json:"flags,omitempty"`
}

// EstimateTokens turns a size into tokens. Nothing here can count them exactly, and
// JSON runs denser than prose, so bytes over three stands in, which overestimates
// both. The frozen prefix's budget is held to the same rule.
func EstimateTokens(bytes int64) int64 { return bytes / 3 }

// SchemaRows reads a session's schema costs from its log, one row per source, in
// source order. Each item is one connection to a source, and the last entry with an
// item's ID is its state. What a source offers and what its names take are from its
// latest connection. Definitions add up over all of them, since each reached the
// model.
func SchemaRows(session string, items []event.Item) []SchemaRow {
	type connection struct {
		order int
		usage event.SchemaUsage
	}
	latest := map[event.ItemID][]connection{}
	for i, item := range items {
		u, ok := item.Body.(event.Usage)
		if !ok || u.Scope != SchemaScope {
			continue
		}
		var conns []connection
		for _, s := range u.Schemas {
			conns = append(conns, connection{i, s})
		}
		latest[item.ID] = conns
	}
	var connections []connection
	for _, conns := range latest {
		connections = append(connections, conns...)
	}
	slices.SortStableFunc(connections, func(a, b connection) int { return cmp.Compare(a.order, b.order) })

	names := map[string]int64{}
	rows := map[string]*SchemaRow{}
	for _, c := range connections {
		row, ok := rows[c.usage.Source]
		if !ok {
			row = &SchemaRow{Session: session, Source: c.usage.Source, Flags: []string{FlagEstimated}}
			rows[c.usage.Source] = row
		}
		row.Tools = c.usage.Tools
		row.CatalogBytes = c.usage.CatalogBytes
		row.PromptBytes += c.usage.LoadedBytes
		names[c.usage.Source] = c.usage.NameBytes
	}
	out := make([]SchemaRow, 0, len(rows))
	for source, row := range rows {
		row.PromptBytes += names[source]
		row.CatalogTokens = EstimateTokens(row.CatalogBytes)
		row.PromptTokens = EstimateTokens(row.PromptBytes)
		out = append(out, *row)
	}
	slices.SortFunc(out, func(a, b SchemaRow) int { return cmp.Compare(a.Source, b.Source) })
	return out
}
