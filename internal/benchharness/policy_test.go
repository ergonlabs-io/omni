package benchharness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

var priceDay = time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)

func tasksOf(v ...Visibility) []*Task {
	var ts []*Task
	for i, vis := range v {
		ts = append(ts, &Task{ID: string(rune('a'+i)) + "-task", Visibility: vis})
	}
	return ts
}

func wantErr(t *testing.T, err error, words ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one with %q", words)
	}
	for _, w := range words {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err, w)
		}
	}
}

func TestHostedFreeModelsGetPublicTasksOnly(t *testing.T) {
	prices := ledger.DefaultPrices()
	p := RunPolicy{Model: "some-free:free", Class: ClassHostedFree, Harnesses: []Harness{Native{}}, N: 1,
		Tasks: tasksOf(VisibilityPublic, VisibilityPrivate)}
	_, err := p.Check(prices, priceDay)
	wantErr(t, err, "b-task", "private", "hosted free model", "public tasks only")

	// Not saying is private, so a task nobody marked doesn't leak.
	p.Tasks = tasksOf(VisibilityPublic, "")
	_, err = p.Check(prices, priceDay)
	wantErr(t, err, "b-task", "private")

	p.Tasks = tasksOf(VisibilityPublic, VisibilityPublic)
	if _, err := p.Check(prices, priceDay); err != nil {
		t.Errorf("public tasks refused: %v", err)
	}
}

func TestLocalAndPaidModelsMayRunPrivateTasks(t *testing.T) {
	prices := ledger.DefaultPrices()
	private := tasksOf(VisibilityPrivate)
	if _, err := (RunPolicy{Model: "qwen3:4b", Class: ClassLocal, Harnesses: []Harness{Native{}}, N: 1, Tasks: private}).Check(prices, priceDay); err != nil {
		t.Errorf("local model on a private task: %v", err)
	}
	paid := RunPolicy{Model: "claude-sonnet-5-5", Class: ClassPaid, Milestone: "compare-harnesses", CapUSD: 500,
		Harnesses: []Harness{Native{}}, N: 1, Tasks: private, MaxCallsPerRun: 10}
	if _, err := paid.Check(prices, priceDay); err != nil {
		t.Errorf("paid model on a private task: %v", err)
	}
}

func TestRoutineRunsRefuseAModelNotMarkedFree(t *testing.T) {
	prices := ledger.DefaultPrices()
	p := RunPolicy{Model: "claude-sonnet-5-5", Class: ClassPaid, Harnesses: []Harness{Native{}}, N: 1, Tasks: tasksOf(VisibilityPublic)}
	_, err := p.Check(prices, priceDay)
	wantErr(t, err, "not marked free", "--milestone", "--budget-usd")

	// A cap alone doesn't make a milestone.
	p.CapUSD = 100
	_, err = p.Check(prices, priceDay)
	wantErr(t, err, "--milestone")
}

func TestAPaidRunWithNoCapDoesNotStart(t *testing.T) {
	prices := ledger.DefaultPrices()
	p := RunPolicy{Model: "claude-sonnet-5-5", Class: ClassPaid, Milestone: "compare-harnesses", Harnesses: []Harness{Native{}}, N: 1, Tasks: tasksOf(VisibilityPublic)}
	_, err := p.Check(prices, priceDay)
	wantErr(t, err, "no budget cap", "--budget-usd")
	p.CapUSD = -5
	_, err = p.Check(prices, priceDay)
	wantErr(t, err, "no budget cap")
}

func TestAPaidRunWhoseWorstCaseIsOverTheCapDoesNotStart(t *testing.T) {
	prices := ledger.DefaultPrices()
	p := RunPolicy{Model: "claude-sonnet-5-5", Class: ClassPaid, Milestone: "compare-harnesses", CapUSD: 1,
		Harnesses: []Harness{Native{}, Opencode{}}, N: 5, Tasks: tasksOf(VisibilityPublic, VisibilityPublic)}
	_, err := p.Check(prices, priceDay)
	wantErr(t, err, "worst case", "over the $1.00 cap")
}

func TestWorstCaseCountsRetriesAndSkipsControls(t *testing.T) {
	prices := ledger.DefaultPrices()
	p := RunPolicy{Model: "claude-sonnet-5-5", Class: ClassPaid, Milestone: "compare-harnesses", CapUSD: 1e6,
		Harnesses: []Harness{Native{}, Opencode{}, Null{}, Oracle{}}, N: 5, Tasks: tasksOf(VisibilityPublic, VisibilityPublic, VisibilityPublic),
		MaxCallsPerRun: 100, MaxInput: 100_000, MaxOutput: 10_000}
	l, err := p.Check(prices, priceDay)
	if err != nil {
		t.Fatal(err)
	}
	if l.Runs != 3*5*2 || l.Attempts != 30*maxAttempts || l.MaxCalls != 30*maxAttempts*100 {
		t.Errorf("limits %+v: want 30 model runs, %d attempts, %d calls", l, 30*maxAttempts, 30*maxAttempts*100)
	}
	// Sonnet is $3 in and $15 out per million at the least, so a call at these
	// limits can't cost less than $0.45; the worst case is calls times the dearest.
	if l.WorstPerCallUSD == nil || *l.WorstPerCallUSD < 0.45 {
		t.Fatalf("per call %v", l.WorstPerCallUSD)
	}
	if got, want := *l.WorstCaseUSD, *l.WorstPerCallUSD*float64(l.MaxCalls); got != want {
		t.Errorf("worst case %g, want calls x per call = %g", got, want)
	}
	out := l.Describe(p)
	for _, w := range []string{"maximum model calls: 9000", "worst-case spend: $", "cap $1000000.00", `milestone "compare-harnesses"`} {
		if !strings.Contains(out, w) {
			t.Errorf("summary lacks %q:\n%s", w, out)
		}
	}
}

func TestAPaidModelWithNoPriceCannotBeBounded(t *testing.T) {
	p := RunPolicy{Model: "mystery-model", Class: ClassPaid, Milestone: "compare-harnesses", CapUSD: 1e9,
		Harnesses: []Harness{Native{}}, N: 1, Tasks: tasksOf(VisibilityPublic)}
	_, err := p.Check(ledger.DefaultPrices(), priceDay)
	wantErr(t, err, "no price", "worst case can't be bounded")
}

func TestFreeModelsHaveAZeroWorstCaseAndStillShowTheirCalls(t *testing.T) {
	p := RunPolicy{Model: "qwen3:4b", Class: ClassLocal, Harnesses: []Harness{Native{}}, N: 5, Tasks: tasksOf(VisibilityPrivate, VisibilityPrivate)}
	l, err := p.Check(ledger.DefaultPrices(), priceDay)
	if err != nil {
		t.Fatal(err)
	}
	if l.WorstCaseUSD == nil || *l.WorstCaseUSD != 0 || l.MaxCalls != 10*maxAttempts*DefaultMaxCallsPerRun {
		t.Errorf("limits %+v", l)
	}
	if out := l.Describe(p); !strings.Contains(out, "$0.00 (free model)") || !strings.Contains(out, "maximum model calls") {
		t.Errorf("summary:\n%s", out)
	}
}

func TestAModelIsPaidUnlessMarkedOrOnLoopback(t *testing.T) {
	for _, c := range []struct {
		marked ModelClass
		url    string
		want   ModelClass
	}{
		{"", "http://127.0.0.1:11434", ClassLocal},
		{"", "http://localhost:11434", ClassLocal},
		{"", "http://[::1]:8080", ClassLocal},
		{"", "https://openrouter.ai/api", ClassPaid},
		{"", "http://192.168.1.5:11434", ClassPaid},
		{"", "garbage", ClassPaid},
		{ClassHostedFree, "https://openrouter.ai/api", ClassHostedFree},
	} {
		if got, err := ClassifyModel(c.marked, c.url); err != nil || got != c.want {
			t.Errorf("%q at %s is %s, want %s", c.marked, c.url, got, c.want)
		}
	}
	for _, u := range []string{"https://openrouter.ai/api", "http://192.168.1.5:11434", "http://127.0.0.1.evil.example:80", "garbage"} {
		if got, err := ClassifyModel(ClassLocal, u); err == nil {
			t.Errorf("a model at %s was allowed to be called local (%s)", u, got)
		}
	}
	if got, err := ClassifyModel(ClassLocal, "http://127.0.0.1:11434"); err != nil || got != ClassLocal {
		t.Errorf("a loopback model marked local: %v %v", got, err)
	}
	if _, err := ParseModelClass("free"); err == nil {
		t.Error(`"free" is ambiguous between local and hosted, and should be refused`)
	}
}

func TestTaskVisibilityAndSplitComeFromTaskToml(t *testing.T) {
	load := func(meta string) (*Task, error) {
		dir := filepath.Join(t.TempDir(), "t")
		for f, body := range map[string]string{"task.toml": "[metadata]\n" + meta, "instruction.md": "do it", "tests/test.sh": "true"} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return LoadTask(dir)
	}
	task, err := load("visibility = \"public\"\nsplit = \"held-out\"\n")
	if err != nil || task.Visibility != VisibilityPublic || task.Split != SplitHeldOut {
		t.Fatalf("%+v %v", task, err)
	}
	if task, err = load(""); err != nil || task.Visibility != VisibilityPrivate || task.FollowUp != "" {
		t.Errorf("unmarked: %+v %v, want private and no follow-up", task, err)
	}
	if task, err = load("[agent]\nfollow_up = \"\"\"\nActually, redo it.\n\"\"\"\n"); err != nil || task.FollowUp != "Actually, redo it." {
		t.Errorf("follow-up: %q %v", task.FollowUp, err)
	}
	if _, err = load("visibility = \"semi\"\n"); err == nil {
		t.Error("an unknown visibility was accepted")
	}
	if _, err = load("split = \"test\"\n"); err == nil {
		t.Error("an unknown split was accepted")
	}
}

func TestTheGateHoldsARunToItsCallLimit(t *testing.T) {
	up := serve(t, &Scripted{Model: "m", Steps: []Step{{Text: "x"}}})
	g := &Gate{Upstream: up, Model: "m", MaxCalls: 2}
	front := serve(t, g)
	body := `{"model":"m","messages":[{"role":"user","content":"x"}]}`
	for i, want := range []int{200, 200, 403} {
		if resp, _ := postJSON(t, front+"/v1/messages", body); resp.StatusCode != want {
			t.Errorf("call %d: %d, want %d", i+1, resp.StatusCode, want)
		}
	}
	// Counting tokens is not a generation, and costs nothing to allow.
	if resp, _ := postJSON(t, front+"/v1/messages/count_tokens", body); resp.StatusCode != 200 {
		t.Errorf("count_tokens: %d", resp.StatusCode)
	}
	if st := g.Stats(); len(st.Refused) != 1 || !strings.Contains(st.Refused[0], "held to 2 model calls") {
		t.Errorf("refused %v", st.Refused)
	}
}

func TestAHeldSpendCapIsTheWorstCase(t *testing.T) {
	prices := ledger.DefaultPrices()
	p := RunPolicy{Model: "claude-sonnet-5-5", Class: ClassPaid, Milestone: "compare-harnesses", CapUSD: 5,
		Harnesses: []Harness{Native{}}, N: 10, Tasks: tasksOf(VisibilityPublic, VisibilityPublic), SpendHeld: true}
	l, err := p.Check(prices, priceDay)
	if err != nil {
		t.Fatalf("a held cap whose unheld worst case is over it: %v", err)
	}
	if *l.WorstCaseUSD != 5 || *l.UnheldUSD <= 5 {
		t.Errorf("worst %g, unheld %g: want the $5 cap, and more than it unheld", *l.WorstCaseUSD, *l.UnheldUSD)
	}
	for _, w := range []string{"worst-case spend: $5.00, the cap, held by the gate", "could cost $"} {
		if d := l.Describe(p); !strings.Contains(d, w) {
			t.Errorf("description lacks %q:\n%s", w, d)
		}
	}
	// One call at the token limits still has to fit.
	p.CapUSD = 0.01
	_, err = p.Check(prices, priceDay)
	wantErr(t, err, "one call at the token limits", "over the $0.01 cap")
}
