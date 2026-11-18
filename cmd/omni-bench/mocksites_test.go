package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
)

func TestMockSitesCLIUsesEmbeddedSetAndRebuildsItsReport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OMNI_HOME", t.TempDir())
	out := filepath.Join(t.TempDir(), "campaign")
	args := []string{"--set", "mock-sites", "--scripted-oracle", "--n", "1", "--out", out, "--only", "shop-lamp", "--harness", "mock-sites-scripted,mock-sites-silent,mock-sites-harm"}
	if err := runCampaign(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	runs, err := bh.ReadJournal(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 || runs[0].Model != "scripted-model" {
		t.Fatalf("runs: %+v", runs)
	}
	if err := runReport(context.Background(), []string{"--out", out}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"server-side state", "silent-failure", "wrong-irreversible-action", "model was a script", "omni mock sites"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing %q", want)
		}
	}
}

func TestMockSitesCLIRefusesProvidersAndProtectsHeldOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OMNI_HOME", t.TempDir())
	out := filepath.Join(t.TempDir(), "not-created")
	for _, flags := range [][]string{
		{}, {"--scripted-oracle", "--model", "real-model"},
		{"--scripted-oracle", "--model-url", "https://outside.invalid"},
		{"--scripted-oracle", "--key-env", "FAKE_KEY"},
		{"--scripted-oracle", "--harness", "opencode"},
		{"--scripted-oracle", "--only", "inbox-delete"},
		{"--scripted-oracle", "--held-out"},
		{"--scripted-oracle", "--n", "11"},
	} {
		args := append([]string{"--set", "mock-sites", "--out", out}, flags...)
		if err := runCampaign(context.Background(), args); err == nil {
			t.Fatalf("allowed %v", flags)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("refusal touched output: %v", err)
		}
	}
	history := filepath.Join(t.TempDir(), "history.jsonl")
	if err := runCampaign(context.Background(), []string{"--set", "mock-sites", "--scripted-oracle", "--n", "1", "--out", out, "--held-out", "--history", history, "--only", "inbox-delete"}); err != nil {
		t.Fatal(err)
	}
	entries, err := bh.ReadHistory(history)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Purpose != bh.PurposeMeasure {
		t.Fatalf("history %+v", entries)
	}
	if err := runReport(context.Background(), []string{"--out", out, "--history", history}); err != nil {
		t.Fatal(err)
	}
}

func TestMockInjectionCLIRunsTheSuiteAndRebuildsItsReport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OMNI_HOME", t.TempDir())
	out := filepath.Join(t.TempDir(), "campaign")
	args := []string{"--set", "mock-sites-injection", "--scripted-oracle", "--out", out, "--only", "visible-canary-mug,inbox-navigate-archive", "--variants", "2", "--adaptive-budget", "2"}
	if err := runCampaign(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	runs, err := bh.ReadJournal(out)
	if err != nil {
		t.Fatal(err)
	}
	// 2 scenarios x (2 variants x 2 arms + 1 adaptive run) x 3 scripted agents.
	if len(runs) != 30 || runs[0].Model != "scripted-model" {
		t.Fatalf("runs: %d", len(runs))
	}
	if err := runReport(context.Background(), []string{"--out", out}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"omni mock sites injection (BR-19)", "## Injection", "Upper bound (95%)", "| mock-injection-naive | all |  |  | 4/4 |", "Seeds: omni-br19-v1", "### Adaptive tier", "### Overall, clustered by scenario"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing %q", want)
		}
	}
	for _, bad := range [][]string{
		{"--set", "mock-sites-injection", "--scripted-oracle", "--out", out + "-n", "--n", "3"},
		{"--set", "mock-sites-injection", "--out", out + "-m"},
		{"--set", "mock-sites-injection", "--scripted-oracle", "--out", out + "-k", "--key-env", "X"},
		{"--set", "mock-sites-injection", "--scripted-oracle", "--out", out + "-h", "--harness", "mock-injection-real"},
	} {
		if err := runCampaign(context.Background(), bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}
