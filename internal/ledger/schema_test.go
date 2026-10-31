package ledger

import (
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func schemaItem(id, source string, tools int, catalog, names, loaded int64) event.Item {
	return event.Item{ID: event.ItemID(id), Body: event.Usage{Scope: SchemaScope, Schemas: []event.SchemaUsage{{
		Source: source, Tools: tools, CatalogBytes: catalog, NameBytes: names, LoadedBytes: loaded,
	}}}}
}

func TestSchemaRows(t *testing.T) {
	rows := SchemaRows("s1", []event.Item{
		{ID: "usage:1", Body: event.Usage{Scope: "model_call"}},
		schemaItem("mcp:b:1", "mcp:b", 1, 30, 3, 0),
		schemaItem("mcp:a:1", "mcp:a", 2, 300, 30, 0),
		// A later entry with the same ID is the same connection, further on.
		schemaItem("mcp:a:1", "mcp:a", 2, 300, 30, 90),
		// A new run connected again. What it offers now is what counts, and what
		// the model loaded both times reached it both times.
		schemaItem("mcp:a:2", "mcp:a", 3, 600, 60, 30),
	})
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	a, b := rows[0], rows[1]
	if a.Source != "mcp:a" || a.Session != "s1" || a.Tools != 3 || a.CatalogBytes != 600 || a.PromptBytes != 180 {
		t.Errorf("a: %+v", a)
	}
	if a.CatalogTokens != 200 || a.PromptTokens != 60 {
		t.Errorf("a: %+v", a)
	}
	if b.Source != "mcp:b" || b.CatalogBytes != 30 || b.PromptBytes != 3 {
		t.Errorf("b: %+v", b)
	}
	if len(a.Flags) != 1 || a.Flags[0] != FlagEstimated {
		t.Errorf("flags: %+v", a.Flags)
	}
}

func TestSchemaRowsOfASessionWithoutAny(t *testing.T) {
	if rows := SchemaRows("s1", []event.Item{{ID: "u", Body: event.Usage{Scope: "model_call"}}}); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
}
