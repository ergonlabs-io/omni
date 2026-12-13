package main

import (
	"strings"
	"testing"
)

func TestACPSubcommand(t *testing.T) {
	t.Parallel()
	inv, err := ParseArgs([]string{"acp", "--help"})
	if err != nil || inv.Subcommand != "acp" || inv.Agent != "" {
		t.Fatalf("%+v: %v", inv, err)
	}
	for _, text := range []string{"read-only", "approval.authenticate", "approval.decide", "token", "headless", "ACP v2"} {
		if !strings.Contains(acpHelp, text) {
			t.Fatalf("acp help missing %q", text)
		}
	}
	if !strings.Contains(helpText(), "    acp ") {
		t.Fatal("acp missing from top-level help")
	}
}
