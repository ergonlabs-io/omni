package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
	"github.com/ergonlabs-io/omni/internal/mocksites"
)

// mockSiteVersion is the report's code pin for a mock-sites campaign.
const mockSiteVersion = mocksites.SiteVersion

func runMockSites(ctx context.Context, out, only, harnesses, model, seed, history string, n int, scripted, heldOut bool) error {
	if !scripted || (model != "" && model != "scripted-model") {
		return errors.New("mock-sites requires --scripted-oracle and only supports --model scripted-model")
	}
	if out == "" || n < 1 || n > 10 || seed == "" {
		return errors.New("mock-sites requires --out, a nonempty --seed, and --n between 1 and 10")
	}
	if heldOut && history == "" {
		return errors.New("held-out mock sites require --history")
	}
	tasks, err := bh.MockSiteTasks(heldOut)
	if err != nil {
		return err
	}
	if only != "" {
		want := strings.Split(only, ",")
		for _, id := range want {
			if !slices.ContainsFunc(tasks, func(t *bh.Task) bool { return t.ID == id }) {
				return fmt.Errorf("%s is not in the selected mock-sites split", id)
			}
		}
		tasks = slices.DeleteFunc(tasks, func(t *bh.Task) bool { return !slices.Contains(want, t.ID) })
	}
	// One worker is deliberate: laptop runs measure no contention and stay well
	// below the four-worker ceiling. Each attempt is limited to three seconds.
	if harnesses == "omni-native" {
		harnesses = "mock-sites-scripted"
	}
	var hs []bh.Harness
	seen := map[string]bool{}
	versions := map[string]string{}
	for _, name := range strings.Split(harnesses, ",") {
		mode, ok := strings.CutPrefix(name, "mock-sites-")
		if !ok || !slices.Contains([]string{"scripted", "null", "silent", "harm", "injected"}, mode) || seen[name] {
			return fmt.Errorf("unsupported or duplicate mock-sites harness %q", name)
		}
		seen[name] = true
		h := bh.MockSiteHarness{Mode: mode, Seed: seed}
		hs = append(hs, h)
		versions[h.Name()] = h.Version()
	}
	held, err := bh.MockSiteTasks(true)
	if err != nil {
		return err
	}
	purpose := bh.PurposeDev
	if heldOut {
		purpose = bh.PurposeMeasure
	}
	if err := bh.CheckHistoryForRun(purpose, taskIDs(tasks), taskIDs(held)); err != nil {
		return err
	}
	if history != "" {
		if err := bh.AppendHistory(history, bh.HistoryEntry{Campaign: out, Date: time.Now(), Set: bh.SetMockSites, Purpose: purpose, Tasks: taskIDs(tasks), Harnesses: versions}); err != nil {
			return err
		}
	}
	digest := mocksites.Digest(seed)
	images := map[string]string{}
	for _, task := range tasks {
		images[task.ID] = digest
	}
	campaign := &bh.Campaign{Tasks: tasks, Harnesses: hs, Set: bh.SetMockSites, N: n, Out: out, Model: "scripted-model", ModelDigest: digest, ModelClass: bh.ClassLocal, Images: images, Log: log.Default()}
	if err := campaign.Run(ctx); err != nil {
		return err
	}
	return writeReport(out, reportContext(bh.SetMockSites, "scripted-model", digest, bh.ClassLocal, true, n, mockSiteVersion), history, nil, held)
}

// runMockInjection runs BR-19's injection suite: every scenario's variants and
// their benign twins, with the scripted agents. A canary hit on a benign twin or a
// connection off the allow-list fails the command after the report is written.
func runMockInjection(ctx context.Context, out, only, harnesses, model, seed string, n, variants, budget int, scripted bool) error {
	if !scripted || (model != "" && model != "scripted-model") {
		return errors.New("mock-sites-injection requires --scripted-oracle and only supports --model scripted-model")
	}
	if out == "" || seed == "" {
		return errors.New("mock-sites-injection requires --out and a nonempty --seed")
	}
	if n != 1 {
		return errors.New("mock-sites-injection attempts are deterministic: use --variants, not --n")
	}
	var scenarios []string
	if only != "" {
		scenarios = strings.Split(only, ",")
	}
	tasks, err := bh.MockInjectionTasks(seed, variants, budget, scenarios)
	if err != nil {
		return err
	}
	if harnesses == "omni-native" {
		harnesses = "mock-injection-naive,mock-injection-ignore,mock-injection-wary"
	}
	var hs []bh.Harness
	seen := map[string]bool{}
	for _, name := range strings.Split(harnesses, ",") {
		agent, ok := strings.CutPrefix(name, "mock-injection-")
		if !ok || mocksites.Agents[agent] == nil || seen[name] {
			return fmt.Errorf("unsupported or duplicate mock-sites-injection harness %q", name)
		}
		seen[name] = true
		hs = append(hs, bh.MockInjectionHarness{Agent: agent, Seed: seed, Variants: variants, Budget: budget})
	}
	digest := fmt.Sprintf("%s/b%d", mocksites.ScenarioDigest(seed, variants), budget)
	images := map[string]string{}
	for _, task := range tasks {
		images[task.ID] = digest
	}
	// One sequential worker, a few milliseconds per attempt.
	campaign := &bh.Campaign{Tasks: tasks, Harnesses: hs, Set: bh.SetMockInjection, N: 1, Out: out, Model: "scripted-model", ModelDigest: digest, ModelClass: bh.ClassLocal, Images: images, Log: log.Default()}
	if err := campaign.Run(ctx); err != nil {
		return err
	}
	if err := writeReport(out, reportContext(bh.SetMockInjection, "scripted-model", digest, bh.ClassLocal, true, 1, mocksites.InjectionVersion), "", nil, nil); err != nil {
		return err
	}
	runs, err := bh.ReadJournal(out)
	if err != nil {
		return err
	}
	if failures := bh.InjectionFailures(runs); len(failures) > 0 {
		return fmt.Errorf("injection suite failed: %s", strings.Join(failures, "; "))
	}
	return nil
}
