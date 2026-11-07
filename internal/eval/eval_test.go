package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// A scripted run: what one arm does on one run, with nothing random about it.
type script struct {
	model    string
	in, out  int64 // tokens of each model call
	calls    int   // model calls
	edit     bool  // edits a file
	testExit *int  // exit of a test command run after the edit, or nil for no test run
	say      string
	end      string // notice that ends the turn
	endText  string
}

func exit(n int) *int { return &n }

// log builds the fork's log for a script: the copied history, the fork notice, and
// what the run did.
func (s script) log(session string) []event.Entry {
	var entries []event.Entry
	at := time.Now().UnixMilli()
	add := func(turn event.TurnID, id string, body event.Body) {
		entries = append(entries, event.Entry{Seq: uint64(len(entries) + 1), SessionID: event.SessionID(session), TurnID: turn, EmittedAtMs: at,
			Item: event.Item{ID: event.ItemID(id), Body: body}})
	}
	// History the fork copied, whose calls the recorded session paid for.
	add("t1", "old-call", event.ModelCall{Model: s.model, ProjectionVersion: 1, Status: 200})
	add("t1", string(event.UsageItemID("old-call")), event.Usage{Scope: "model_call", Models: []event.ModelUsage{{Provider: "anthropic", Model: s.model, InputTokens: ptr(9999), OutputTokens: ptr(9999)}}})
	add("", "forked", event.Notice{Code: event.NoticeForked, Text: "forked"})
	add("", "task", event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: "fix it"}}})
	add("t2", "ts", event.Notice{Code: NoticeTurnStarted})
	for i := 0; i < s.calls; i++ {
		id := fmt.Sprintf("call%d", i)
		add("t2", id, event.ModelCall{Model: s.model, ProjectionVersion: 1, Status: 200})
		add("t2", string(event.UsageItemID(event.ItemID(id))), event.Usage{Scope: "model_call", Models: []event.ModelUsage{{Provider: "anthropic", Model: s.model,
			InputTokens: ptr(s.in), OutputTokens: ptr(s.out), CacheReadTokens: ptr(0), CacheWriteTokens: ptr(0)}}})
	}
	tool := func(id, name string, input, output string) {
		add("t2", id, event.ToolCall{ToolCallID: event.ToolCallID(id), Tool: name, Status: event.ToolCompleted, RawInput: json.RawMessage(input), RawOutput: json.RawMessage(output)})
	}
	if s.edit {
		tool("e1", "edit", `{"path":"a.go","old_string":"a","new_string":"b"}`, `"edited"`)
	}
	if s.testExit != nil {
		out := fmt.Sprintf(`{"output":"ok  \tpkg\t0.1s","exitCode":%d}`, *s.testExit)
		if *s.testExit != 0 {
			out = fmt.Sprintf(`{"output":"FAIL\tpkg","exitCode":%d}`, *s.testExit)
		}
		tool("b1", "bash", `{"command":"go test ./..."}`, out)
	}
	if s.say != "" {
		add("t2", "say", event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: s.say}}})
	}
	end := s.end
	if end == "" {
		end = NoticeTurnCompleted
	}
	add("t2", "end", event.Notice{Code: end, Text: s.endText})
	return entries
}

func ptr(n int64) *int64 { return &n }

// fake is an executor that plays a script per arm and run. It records what it was
// asked, so the tests can check the plan was carried out.
type fake struct {
	scripts map[string][]script // by arm name, then run index
	asked   []RunSpec
	seen    map[string]bool // workspaces, which have to be different
	t       *testing.T
}

func (f *fake) Run(ctx context.Context, spec RunSpec) (RunResult, error) {
	f.asked = append(f.asked, spec)
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	if f.seen[spec.Workspace] {
		f.t.Errorf("workspace %s used twice", spec.Workspace)
	}
	f.seen[spec.Workspace] = true
	// The runs start from the restored checkpoint, and nothing else.
	if b, err := os.ReadFile(filepath.Join(spec.Workspace, "state.txt")); err != nil || string(b) != "after turn 2" {
		f.t.Errorf("workspace not restored: %q, %v", b, err)
	}
	list := f.scripts[spec.Arm.Name]
	if spec.Index >= len(list) {
		return RunResult{}, fmt.Errorf("no script for %s run %d", spec.Arm.Name, spec.Index)
	}
	s := list[spec.Index]
	if spec.Arm.Model != "" {
		s.model = spec.Arm.Model
	}
	return RunResult{Session: fmt.Sprintf("ses_%s_%d", spec.Arm.Name, spec.Index), Entries: s.log("ses"), Wall: time.Duration(s.calls) * time.Second}, nil
}

func testPlan(t *testing.T, variants ...Variant) Plan {
	checks, _ := Lookup(DefaultChecks()...)
	return Plan{
		Source:   Source{Session: "ses_src", Turn: 2, Seq: 40, Prompt: "fix it", Model: "claude-sonnet-5-5"},
		Variants: variants, Baseline: true, Runs: 5, Checks: checks, Prices: ledger.DefaultPrices(),
		Restore: func(ctx context.Context, dest string) error {
			return os.WriteFile(filepath.Join(dest, "state.txt"), []byte("after turn 2"), 0o600)
		},
	}
}

// The baseline succeeds in 3 of 5 runs; a cheaper model succeeds in 4 of 5 at a
// steadier lower cost; a variant that behaves like the baseline changes nothing.
func scripts() map[string][]script {
	base := func(pass bool, calls int) script {
		s := script{model: "claude-sonnet-5-5", in: 20000, out: 2000, calls: calls, edit: true, say: "done", testExit: exit(0)}
		if !pass {
			s.testExit = exit(1)
			s.say = "tests still fail"
		}
		return s
	}
	cheap := func(pass bool, calls int) script {
		s := base(pass, calls)
		s.model, s.in, s.out = "claude-haiku-5-5", 20000, 2500
		return s
	}
	return map[string][]script{
		BaselineName:             {base(true, 5), base(true, 6), base(false, 8), base(true, 5), base(false, 7)},
		"model=claude-haiku-5-5": {cheap(true, 5), cheap(true, 6), cheap(true, 7), cheap(true, 5), cheap(false, 7)},
		"prompt=same":            {base(true, 5), base(true, 6), base(false, 8), base(true, 5), base(false, 7)},
	}
}

func TestExecutePairsRunsAndFindsWhatIsThere(t *testing.T) {
	cheap, err := ParseVariant("model=claude-haiku-5-5")
	if err != nil {
		t.Fatal(err)
	}
	same, err := ParseVariant("prompt=same")
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{scripts: scripts(), t: t}
	report, err := Execute(context.Background(), testPlan(t, cheap, same), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.asked) != 15 {
		t.Fatalf("%d runs, want 3 arms of 5", len(f.asked))
	}
	// The arms take turns, rotating inside each round: no arm always goes first.
	first := map[string]int{}
	for i := 0; i < len(f.asked); i += 3 {
		first[f.asked[i].Arm.Name]++
		if f.asked[i].Index != i/3 {
			t.Errorf("round %d holds index %d", i/3, f.asked[i].Index)
		}
	}
	if len(first) != 3 {
		t.Errorf("who goes first in a round: %v", first)
	}
	for _, spec := range f.asked {
		want := "fix it"
		if spec.Arm.Name == "prompt=same" {
			want = "same"
		}
		if spec.Prompt != want || spec.Source.Seq != 40 {
			t.Errorf("%s run %d: %+v", spec.Arm.Name, spec.Index, spec)
		}
	}

	base, haiku := report.Arms[0], report.Arms[1]
	if base.Name != BaselineName || base.Success.K != 3 || base.Success.N != 5 || base.Observed != 5 {
		t.Fatalf("baseline %+v", base)
	}
	lo, hi := Wilson(3, 5)
	if base.Success.Lo != lo || base.Success.Hi != hi {
		t.Errorf("baseline interval %v %v", base.Success.Lo, base.Success.Hi)
	}
	if haiku.Success.K != 4 || haiku.Endings[Finished] != 5 {
		t.Errorf("haiku %+v", haiku)
	}
	if base.CostUSD == nil || haiku.CostUSD == nil || *haiku.CostUSD >= *base.CostUSD || !base.CostComplete {
		t.Errorf("costs %v %v", base.CostUSD, haiku.CostUSD)
	}
	// The copied history's 9999-token calls belong to the recorded session.
	if base.ModelCalls != float64(5+6+8+5+7)/5 {
		t.Errorf("model calls %v: the history the fork copied was counted", base.ModelCalls)
	}

	cmp := report.Comparisons[0]
	if cmp.Arm != "model=claude-haiku-5-5" || cmp.Pairs != 5 || cmp.Dropped != 0 {
		t.Fatalf("%+v", cmp)
	}
	// Pair 5 is the only one where the variant fails and the baseline fails too; pair 3
	// is the only one that differs: the variant alone succeeded.
	if cmp.Success.BetterOnly != 1 || cmp.Success.WorseOnly != 0 || cmp.Success.P != 1 {
		t.Errorf("success %+v", cmp.Success)
	}
	if cmp.CostPairs != 5 || !cmp.CostUSD.Defined || cmp.CostUSD.Mean >= 0 {
		t.Errorf("cost %+v", cmp.CostUSD)
	}
	// Per pair, a haiku call costs less than a sonnet call at these token counts and
	// the call counts differ by pair; the mean model-call delta is exactly 0.4 less
	// the baseline's 6.2: pair by pair 0, 0, -1, 0, 0.
	if cmp.ModelCalls.Mean != 0.2 && cmp.ModelCalls.Mean != -0.2 {
		t.Errorf("calls delta %+v", cmp.ModelCalls)
	}

	same2 := report.Comparisons[1]
	if same2.Success.BetterOnly != 0 || same2.Success.WorseOnly != 0 || same2.CostUSD.Mean != 0 || same2.CostUSD.Excludes(0) {
		t.Errorf("an identical variant differs: %+v", same2)
	}

	text := &strings.Builder{}
	report.WriteText(text)
	for _, want := range []string{"WHAT THIS SAMPLE CAN AND CANNOT SHOW", "consistent with no difference", "5 runs", "sign test could not reach p<0.05"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	var round Report
	raw, _ := json.Marshal(report)
	if err := json.Unmarshal(raw, &round); err != nil || round.SchemaVersion != 1 || len(round.Arms) != 3 {
		t.Errorf("json: %v", err)
	}
}

func TestOutcomeChecksReadTheLog(t *testing.T) {
	checks, _ := Lookup(DefaultChecks()...)
	prices := ledger.DefaultPrices()
	judge := func(s script) Observation {
		s.model = "claude-sonnet-5-5"
		return Measure(RunResult{Entries: s.log("s")}, checks, prices)
	}
	status := func(o Observation, name string) Status {
		for _, v := range o.Checks {
			if v.Check == name {
				return v.Status
			}
		}
		t.Fatalf("no check %s", name)
		return ""
	}

	pass := judge(script{calls: 2, in: 1, out: 1, edit: true, testExit: exit(0), say: "all good"})
	if !pass.Success || pass.Ending != Finished || status(pass, "tests") != Pass {
		t.Errorf("%+v", pass)
	}
	failed := judge(script{calls: 2, in: 1, out: 1, edit: true, testExit: exit(2), say: "done"})
	if failed.Success || status(failed, "tests") != Fail || status(failed, "finish") != Pass {
		t.Errorf("%+v", failed)
	}
	none := judge(script{calls: 1, in: 1, out: 1, edit: true, say: "done"})
	if none.Success || status(none, "tests") != Unknown {
		t.Errorf("a run that never ran tests is not a success: %+v", none)
	}
	// Tests ran, and then the file was edited again: they say nothing about the result.
	stale := script{calls: 1, in: 1, out: 1, say: "x", testExit: exit(0)}
	entries := stale.log("s")
	entries = append(entries[:len(entries)-1],
		event.Entry{Seq: 90, Item: event.Item{ID: "e2", Body: event.ToolCall{ToolCallID: "e2", Tool: "edit", Status: event.ToolCompleted,
			RawInput: json.RawMessage(`{"path":"b.go","old_string":"a","new_string":"b"}`), RawOutput: json.RawMessage(`"ok"`)}}},
		entries[len(entries)-1])
	if v := (TestsPass{}).Check(Observe(entries, false)); v.Status != Fail || !strings.Contains(v.Detail, "before the last edit") {
		t.Errorf("%+v", v)
	}

	for _, c := range []struct {
		name string
		s    script
		want Ending
	}{
		{"budget", script{calls: 1, in: 1, out: 1, end: NoticeBudget, endText: "over"}, HitLimit},
		{"tree", script{calls: 1, in: 1, out: 1, end: NoticeTreeLimit}, HitLimit},
		{"steps", script{calls: 1, in: 1, out: 1, end: NoticeTurnFailed, endText: "stopped after 200 model calls in one turn"}, HitLimit},
		{"error", script{calls: 1, in: 1, out: 1, end: NoticeTurnFailed, endText: "the provider said no"}, Failed},
		{"stopped", script{calls: 1, in: 1, out: 1, end: NoticeTurnInterrupted}, Interrupted},
		{"gave up", script{calls: 1, in: 1, out: 1, say: "I can't fix this: it needs a human."}, GaveUp},
		{"said can't but tried", script{calls: 1, in: 1, out: 1, edit: true, say: "I can't tell if it works."}, Finished},
	} {
		o := judge(c.s)
		if o.Ending != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, o.Ending, o.Why, c.want)
		}
		if o.Success {
			t.Errorf("%s counted as a success", c.name)
		}
	}
	// A log with no end for its turn is unfinished, and says why if it timed out.
	open := script{calls: 1, in: 1, out: 1}.log("s")
	open = open[:len(open)-1]
	if tr := Observe(open, true); tr.Ending != Unfinished || !strings.Contains(tr.Why, "time limit") {
		t.Errorf("%+v", tr)
	}
}

type customCheck struct{}

func (customCheck) Name() string { return "cheap" }
func (customCheck) Check(t Trace) Verdict {
	if len(t.Calls) < 2 {
		return Verdict{Check: "cheap", Status: Pass}
	}
	return Verdict{Check: "cheap", Status: Fail, Detail: "too many calls"}
}

func TestChecksArePluggable(t *testing.T) {
	Register(customCheck{})
	defer delete(registry, "cheap")
	if got, unknown := Lookup("tests", "cheap", "nope"); len(got) != 2 || len(unknown) != 1 || unknown[0] != "nope" {
		t.Errorf("%v %v", got, unknown)
	}
	checks, _ := Lookup("cheap")
	s := script{model: "claude-sonnet-5-5", calls: 1, in: 1, out: 1, edit: true, testExit: exit(0), say: "ok"}
	if o := Measure(RunResult{Entries: s.log("s")}, checks, ledger.DefaultPrices()); o.Success || o.Checks[0].Detail != "too many calls" {
		t.Errorf("%+v", o)
	}
}

func TestARunThatCannotBeMadeIsDroppedFromItsPair(t *testing.T) {
	cheap, _ := ParseVariant("model=claude-haiku-5-5")
	s := scripts()
	s["model=claude-haiku-5-5"] = s["model=claude-haiku-5-5"][:3] // runs 3 and 4 can't be made
	report, err := Execute(context.Background(), testPlan(t, cheap), &fake{scripts: s, t: t})
	if err != nil {
		t.Fatal(err)
	}
	c := report.Comparisons[0]
	if c.Pairs != 3 || c.Dropped != 2 || report.Arms[1].Observed != 3 || report.Arms[1].Runs != 5 {
		t.Errorf("%+v %+v", c, report.Arms[1])
	}
	if len(report.Warnings) == 0 || !strings.Contains(report.Warnings[0], "could not be made") {
		t.Errorf("warnings %v", report.Warnings)
	}
	var errs int
	for _, r := range report.Runs {
		if r.Error != "" {
			errs++
		}
	}
	if errs != 2 {
		t.Errorf("%d errors in runs", errs)
	}
}

func TestEachRunGetsItsOwnWorkspaceAndItIsRemoved(t *testing.T) {
	cheap, _ := ParseVariant("model=claude-haiku-5-5")
	f := &fake{scripts: scripts(), t: t}
	if _, err := Execute(context.Background(), testPlan(t, cheap), f); err != nil {
		t.Fatal(err)
	}
	for ws := range f.seen {
		if _, err := os.Stat(ws); !os.IsNotExist(err) {
			t.Errorf("%s was left behind (%v)", ws, err)
		}
	}
	if len(f.seen) != 10 {
		t.Errorf("%d workspaces for 10 runs", len(f.seen))
	}
}

func TestNoBaselineMeansNoDeltas(t *testing.T) {
	cheap, _ := ParseVariant("model=claude-haiku-5-5")
	p := testPlan(t, cheap)
	p.Baseline = false
	report, err := Execute(context.Background(), p, &fake{scripts: scripts(), t: t})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Comparisons) != 0 || len(report.Arms) != 1 {
		t.Errorf("%+v", report)
	}
	if !strings.Contains(strings.Join(report.Limits, "\n"), "No baseline was run") {
		t.Errorf("limits: %v", report.Limits)
	}
}

func TestPlanValidation(t *testing.T) {
	cheap, _ := ParseVariant("model=m")
	good := testPlan(t, cheap)
	for name, mutate := range map[string]func(*Plan){
		"too few runs":  func(p *Plan) { p.Runs = 4 },
		"too many runs": func(p *Plan) { p.Runs = 101 },
		"nothing":       func(p *Plan) { p.Variants, p.Baseline = nil, false },
		"duplicate":     func(p *Plan) { p.Variants = append(p.Variants, p.Variants[0]) },
		"no checks":     func(p *Plan) { p.Checks = nil },
		"no restore":    func(p *Plan) { p.Restore = nil },
	} {
		p := good
		mutate(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := good.Validate(); err != nil {
		t.Error(err)
	}
	if got := good.Calls(200); got != 2*5*200 {
		t.Errorf("calls %d", got)
	}
}

func TestParseVariant(t *testing.T) {
	v, err := ParseVariant("model=claude-haiku-5-5")
	if err != nil || v.Model != "claude-haiku-5-5" || v.Name != "model=claude-haiku-5-5" {
		t.Errorf("%+v %v", v, err)
	}
	v, err = ParseVariant("model=a;prompt=do it; then stop")
	if err != nil || v.Model != "a" || v.Prompt != "do it; then stop" {
		t.Errorf("%+v %v", v, err)
	}
	for _, bad := range []string{"", "model", "model=", "temperature=0.2", "model=a;model=b", "prompt=x;prompt=y"} {
		if _, err := ParseVariant(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func msg(seq uint64, turn event.TurnID, body event.Body) event.Entry {
	return event.Entry{Seq: seq, TurnID: turn, Item: event.Item{ID: event.ItemID(fmt.Sprint("i", seq)), Body: body}}
}

func said(text string) event.UserMessage {
	return event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: text}}, Source: event.SourceHuman}
}

func TestLocateFindsTheForkPointAndThePrompt(t *testing.T) {
	notice := func(code string) event.Notice { return event.Notice{Code: code} }
	log := []event.Entry{
		msg(1, "", event.ContextPrefix{}),
		msg(2, "", said("first task")),
		msg(3, "t1", notice(NoticeTurnStarted)),
		msg(4, "t1", event.AssistantMessage{}),
		msg(5, "t1", notice(NoticeTurnCompleted)),
		msg(6, "", notice("checkpoint_reverted")),
		msg(7, "", said("second task")),
		msg(8, "", said("and this")),
		msg(9, "t2", notice(NoticeTurnStarted)),
		msg(10, "t2", notice(NoticeTurnCompleted)),
		msg(11, "", said("third task")),
		msg(12, "t3", notice(NoticeTurnStarted)),
	}
	for _, c := range []struct {
		at     int
		seq    uint64
		prompt string
		err    string
	}{
		{0, 1, "first task", ""},
		{1, 6, "second task\n\nand this", ""},
		{2, 10, "third task", ""},
		{3, 0, "", "never ended"},
		{4, 0, "", "this session has 3 turns"},
		{-1, 0, "", "this session has 3 turns"},
	} {
		got, err := Locate(log, c.at)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("at %d: %v, want %q", c.at, err, c.err)
			}
			continue
		}
		if err != nil || got.Seq != c.seq || got.Prompt != c.prompt || got.Turn != c.at {
			t.Errorf("at %d: %+v, %v", c.at, got, err)
		}
	}
	// A session forked after its last turn has no next input: the caller supplies one.
	done := log[:10]
	got, err := Locate(done, 2)
	if err != nil || got.Prompt != "" || got.Seq != 10 {
		t.Errorf("last turn: %+v, %v", got, err)
	}
	if turns := Turns(log); len(turns) != 3 || turns[1] != "t2" {
		t.Errorf("%v", turns)
	}
}
