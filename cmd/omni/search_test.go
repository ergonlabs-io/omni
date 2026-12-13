package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
)

func TestSessionSearch(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	if stdout, stderr, err := omni(t, env, "session", "search", "invoice"); err != nil || stdout != "" || !strings.Contains(stderr, "nothing found") {
		t.Fatalf("empty: %v %q %q", err, stdout, stderr)
	}
	c := dialDaemon(t, home) // the command above started it
	s := createSession(t, c, "bookkeeping")
	submit(t, c, s.ID, "m1", "fix the invoice\x1b[31m spreadsheet")

	stdout, _, err := omni(t, env, "session", "search", "spreadsheet", "INVOICE")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bookkeeping", string(s.ID), "> fix the invoice[31m spreadsheet"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("no %q in %q", want, stdout)
		}
	}
	if strings.ContainsRune(stdout, '\x1b') {
		t.Errorf("a log reached the terminal unclean: %q", stdout)
	}

	stdout, _, err = omni(t, env, "session", "search", "invoice", "--json", "--limit", "5")
	if err != nil {
		t.Fatal(err)
	}
	var doc searchDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.SchemaVersion != 1 || len(doc.Hits) != 1 || doc.Hits[0].Session.ID != s.ID || doc.Hits[0].ItemID == "" {
		t.Errorf("json = %q", stdout)
	}
	for _, args := range [][]string{{"session", "search"}, {"session", "search", "x", "--limit", "none"}, {"session", "search", "--wat"}} {
		if _, _, err := omni(t, env, args...); exitCode(t, err) != exitUsage {
			t.Errorf("%v: %v", args, err)
		}
	}
}
