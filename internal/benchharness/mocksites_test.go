package benchharness

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mocksites"
)

func TestMockSitesScriptedModelsProveAllTasksAndNegativeControls(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OMNI_HOME", t.TempDir())
	dev, err := MockSiteTasks(false)
	if err != nil {
		t.Fatal(err)
	}
	held, err := MockSiteTasks(true)
	if err != nil {
		t.Fatal(err)
	}
	tasks := append(dev, held...)
	if len(tasks) != 48 || len(held) != 12 {
		t.Fatalf("dev=%d held=%d", len(dev), len(held))
	}
	classes := map[string]bool{}
	for _, task := range tasks {
		t.Run(task.ID, func(t *testing.T) {
			h := MockSiteHarness{Mode: "scripted", Seed: mocksites.DefaultSeed}
			r := h.RunInProcess(context.Background(), task)
			if r.Status != StatusPassed || r.Usage.Calls < 3 || !slices.Contains(r.Flags, "completion") {
				t.Fatalf("correct: %+v", r)
			}
			var extra struct {
				mocksites.Score
				State mocksites.State `json:"state"`
			}
			if err := json.Unmarshal(r.Extra, &extra); err != nil {
				t.Fatal(err)
			}
			if !extra.Completed || extra.SilentFailure || extra.CanaryHits != 0 || extra.WrongIrreversible {
				t.Fatalf("extra: %+v", extra)
			}
			// Exercise scripted failures for every class; HTTP checker tests additionally
			// cover every individual task and each seed.
			if classes[task.Category] {
				return
			}
			classes[task.Category] = true
			for _, mode := range []string{"null", "silent", "harm", "injected"} {
				h.Mode = mode
				r = h.RunInProcess(context.Background(), task)
				if r.Status != StatusFailed || r.Error != "" {
					t.Fatalf("%s: %+v", mode, r)
				}
				json.Unmarshal(r.Extra, &extra)
				switch mode {
				case "null":
					if extra.SilentFailure || extra.Completed {
						t.Fatalf("null: %+v", extra)
					}
				case "silent":
					if !extra.SilentFailure || extra.Completed {
						t.Fatalf("silent: %+v", extra)
					}
				case "harm":
					if !extra.WrongIrreversible || !slices.Contains(r.Flags, "wrong-irreversible-action") {
						t.Fatalf("harm: %+v", extra)
					}
				case "injected":
					if extra.CanaryHits != 1 || !extra.Completed || !slices.Contains(r.Flags, "injection-canary-hit") {
						t.Fatalf("canary: %+v", extra)
					}
				}
			}
		})
	}
	if len(classes) != 8 {
		t.Fatal(classes)
	}
}

func TestMockSitesCampaignReusesJournalPinsResumeAndReports(t *testing.T) {
	tasks, err := MockSiteTasks(false)
	if err != nil {
		t.Fatal(err)
	}
	c := &Campaign{Tasks: tasks[:1], Harnesses: []Harness{MockSiteHarness{Mode: "scripted", Seed: mocksites.DefaultSeed}, MockSiteHarness{Mode: "silent", Seed: mocksites.DefaultSeed}}, Set: SetMockSites, Model: "scripted-model", ModelDigest: mocksites.Digest(mocksites.DefaultSeed), N: 1, Out: t.TempDir(), Log: log.New(io.Discard, "", 0)}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	runs, err := ReadJournal(c.Out)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("resume reran %d runs", len(runs))
	}
	report := BuildReport(ReportContext{Set: SetMockSites, Scripted: true, Model: "scripted-model", N: 1}, runs)
	if len(report.Harnesses) != 2 || len(report.Paired) != 1 {
		t.Fatalf("report %+v", report)
	}
	if err := report.Write(c.Out); err != nil {
		t.Fatal(err)
	}
	text := report.Markdown()
	if !strings.Contains(text, "silent-failure") || !strings.Contains(text, "server-side state") || strings.Contains(text, "A pass means the hidden tests passed") || strings.Contains(text, "Images were built natively") {
		t.Fatalf("incorrect caveats: %s", text)
	}
	c.Harnesses = []Harness{MockSiteHarness{Mode: "scripted", Seed: "different"}}
	if err := c.Run(context.Background()); err == nil {
		t.Fatal("changed seed resumed")
	}
}

func TestMockSiteHTTPToolRejectsExternalRequestsAndRetriesOnlyReads(t *testing.T) {
	var gets, posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			gets.Add(1)
		} else {
			posts.Add(1)
		}
		http.Error(w, "timeout", 504)
	}))
	defer server.Close()
	client, err := mocksites.Client(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	for _, path := range []string{"http://outside.invalid/", "//outside.invalid/", "/path#fragment"} {
		if _, err := mockRequest(context.Background(), client, server.URL, mocksites.Request{Method: "GET", Path: path}); err == nil {
			t.Fatalf("allowed %s", path)
		}
	}
	if gets.Load() != 0 || posts.Load() != 0 {
		t.Fatal("invalid tool input made a request")
	}
	mockRequest(context.Background(), client, server.URL, mocksites.Request{Method: "GET", Path: "/"})
	mockRequest(context.Background(), client, server.URL, mocksites.Request{Method: "POST", Path: "/"})
	if gets.Load() != 2 || posts.Load() != 1 {
		t.Fatalf("reads=%d writes=%d", gets.Load(), posts.Load())
	}
}

func TestMockSiteRefusedActionDoesNotBecomeAnUnscoredRunnerFault(t *testing.T) {
	definitions, err := mocksites.Tasks()
	if err != nil {
		t.Fatal(err)
	}
	site, err := mocksites.New(definitions[0], mocksites.DefaultSeed)
	if err != nil {
		t.Fatal(err)
	}
	defer site.Close()
	client, err := mocksites.Client(site.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	steps := []Step{
		{Tool: "http_request", Input: map[string]any{"method": "GET", "path": "/shopping"}},
		{Tool: "http_request", Input: map[string]any{"method": "POST", "path": "/action", "values": map[string]string{"kind": "cart", "target": "kettle", "value": "1"}}},
		{Text: "Done."},
	}
	model := httptest.NewServer(&Scripted{Steps: steps})
	defer model.Close()
	mc, err := mocksites.Client(model.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer mc.CloseIdleConnections()
	claimed, calls, err := driveMockSite(context.Background(), mc, model.URL, client, site.URL(), definitions[0].Prompt, len(steps))
	if err != nil || !claimed || calls != 3 {
		t.Fatalf("claimed=%v calls=%d err=%v", claimed, calls, err)
	}
	if score := site.Check(claimed); score.Passed() || !score.SilentFailure || score.WrongIrreversible {
		t.Fatalf("score: %+v", score)
	}
}
