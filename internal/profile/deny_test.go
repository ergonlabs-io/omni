package profile

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestClaudesToolsAreDeniedAPath(t *testing.T) {
	args, err := Lookup("claude").Deny([]string{"/h/.omni/run", `/odd "path"/run`})
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 1 {
		t.Fatalf("%q", args)
	}
	value, ok := strings.CutPrefix(args[0], "--settings=")
	if !ok {
		t.Fatalf("%q", args[0])
	}
	var got struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
		Sandbox struct {
			Enabled    *bool `json:"enabled"`
			Filesystem struct {
				DenyRead, DenyWrite []string
			} `json:"filesystem"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal([]byte(value), &got); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Read(//h/.omni/run/**)", "Edit(//h/.omni/run/**)", `Read(//odd "path"/run/**)`} {
		if !slices.Contains(got.Permissions.Deny, want) {
			t.Errorf("no %q in %q", want, got.Permissions.Deny)
		}
	}
	for _, list := range [][]string{got.Sandbox.Filesystem.DenyRead, got.Sandbox.Filesystem.DenyWrite} {
		if !slices.Equal(list, []string{"/h/.omni/run", `/odd "path"/run`}) {
			t.Errorf("%q", list)
		}
	}
	// A person's choice: this adds what's denied, and doesn't turn a sandbox on or off.
	if got.Sandbox.Enabled != nil {
		t.Error("the sandbox was switched")
	}
}

// Codex's only way of denying a read replaces what the person chose for its sandbox.
// This fails if someone adds one without deciding that.
func TestCodexIsLeftAsThePersonSetIt(t *testing.T) {
	if Lookup("codex").Deny != nil {
		t.Error("a codex launch changes its sandbox")
	}
}
