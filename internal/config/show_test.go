package config

import (
	"slices"
	"testing"
)

// The bridge is on with nothing set, so a table without it would read as off.
func TestShowListsTheBridgeByDefault(t *testing.T) {
	e, err := LoadFrom(t.TempDir(), "claude", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	want := Row{Path: "bridge", Value: "true", Source: builtinSource}
	if !slices.Contains(e.Rows(), want) {
		t.Errorf("rows lack %+v:\n%s", want, e.Show())
	}
}
