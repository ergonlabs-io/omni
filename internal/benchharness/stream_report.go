package benchharness

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
)

// StreamRun is one stream run in a report: the runner's numbers and the driver's.
type StreamRun struct {
	Task      string `json:"task"`
	Load      string `json:"load"`
	Arm       string `json:"arm"`
	Replicate int    `json:"replicate"`
	Status    string `json:"status"`
	Ended     string `json:"ended"`
	// Delegated, InMain and NotDone count the requests that stood.
	Delegated     int `json:"delegated"`
	InMain        int `json:"in_main"`
	NotDone       int `json:"not_done"`
	CancelledDone int `json:"cancelled_done"`
	Children      int `json:"children"`
	// TaskP50 and TaskP95 are over this run's done requests, in seconds at the
	// stream's own scale.
	TaskP50 *float64 `json:"task_p50_s,omitempty"`
	TaskP95 *float64 `json:"task_p95_s,omitempty"`
	Usage   Usage    `json:"usage"`
	// TaskSecs are this run's done requests' times, for the group's percentiles.
	TaskSecs []float64 `json:"task_s,omitempty"`
}

// StreamGroup is an arm under a load, all its runs together.
type StreamGroup struct {
	Load      string `json:"load"`
	Arm       string `json:"arm"`
	Runs      int    `json:"runs"`
	Requests  int    `json:"requests"`
	Delegated int    `json:"delegated"`
	InMain    int    `json:"in_main"`
	NotDone   int    `json:"not_done"`
	// RunsDelegating counts runs that handed at least one request to a child.
	RunsDelegating int      `json:"runs_delegating"`
	TaskP50        *float64 `json:"task_p50_s,omitempty"`
	TaskP95        *float64 `json:"task_p95_s,omitempty"`
	Calls          int      `json:"calls"`
	Tokens         struct {
		Input, Output, CacheRead, CacheWrite *int64
	} `json:"tokens"`
	Cost *float64 `json:"cost_usd,omitempty"`
}

// StreamReport is the message stream's part of a report.
type StreamReport struct {
	Scale  float64       `json:"scale"`
	Groups []StreamGroup `json:"groups"`
	Runs   []StreamRun   `json:"runs"`
	// Unread counts stream runs whose driver left no outcome: capped, broken or
	// timed out before it reported.
	Unread int `json:"unread"`
}

// buildStreamReport reads the stream runs among runs. Nil if there are none.
func buildStreamReport(runs []*RunResult) *StreamReport {
	var s StreamReport
	for _, run := range runs {
		if !strings.HasPrefix(run.Harness, "omni-stream-") {
			continue
		}
		var o StreamOutcome
		if len(run.AgentDetail) == 0 || json.Unmarshal(run.AgentDetail, &o) != nil || o.Fixture == "" {
			s.Unread++
			continue
		}
		s.Scale = o.Scale
		sr := StreamRun{Task: run.Task, Load: o.Load, Arm: o.Arm, Replicate: run.Replicate, Status: run.Status, Ended: o.Ended,
			Delegated: o.Delegated, InMain: o.InMain, NotDone: o.NotDone, CancelledDone: o.CancelledDone, Children: o.Children, Usage: run.Usage}
		for _, r := range o.Requests {
			if !r.Cancelled && r.Where != NotDone && r.TaskMs > 0 {
				sr.TaskSecs = append(sr.TaskSecs, float64(r.TaskMs)/1000)
			}
		}
		sr.TaskP50, sr.TaskP95 = percentile(sr.TaskSecs, 50), percentile(sr.TaskSecs, 95)
		s.Runs = append(s.Runs, sr)
	}
	if len(s.Runs) == 0 && s.Unread == 0 {
		return nil
	}
	slices.SortFunc(s.Runs, func(a, b StreamRun) int {
		return cmp.Or(cmp.Compare(a.Load, b.Load), cmp.Compare(a.Arm, b.Arm), cmp.Compare(a.Replicate, b.Replicate))
	})
	for _, r := range s.Runs {
		i := slices.IndexFunc(s.Groups, func(g StreamGroup) bool { return g.Load == r.Load && g.Arm == r.Arm })
		if i < 0 {
			s.Groups = append(s.Groups, StreamGroup{Load: r.Load, Arm: r.Arm, Cost: new(float64)})
			i = len(s.Groups) - 1
		}
		g := &s.Groups[i]
		g.Runs++
		g.Requests += r.Delegated + r.InMain + r.NotDone
		g.Delegated += r.Delegated
		g.InMain += r.InMain
		g.NotDone += r.NotDone
		if r.Delegated > 0 {
			g.RunsDelegating++
		}
		g.Calls += r.Usage.Calls
		t := r.Usage.Tokens
		g.Tokens.Input = addTokens(g.Tokens.Input, t.Uncached, g.Runs == 1)
		g.Tokens.Output = addTokens(g.Tokens.Output, t.Output, g.Runs == 1)
		g.Tokens.CacheRead = addTokens(g.Tokens.CacheRead, t.CacheRead, g.Runs == 1)
		g.Tokens.CacheWrite = addTokens(g.Tokens.CacheWrite, t.CacheWrite, g.Runs == 1)
		if g.Cost != nil && r.Usage.Cost != nil {
			*g.Cost += *r.Usage.Cost
		} else {
			g.Cost = nil
		}
	}
	for i := range s.Groups {
		g := &s.Groups[i]
		var all []float64
		for _, r := range s.Runs {
			if r.Load == g.Load && r.Arm == g.Arm {
				all = append(all, r.TaskSecs...)
			}
		}
		g.TaskP50, g.TaskP95 = percentile(all, 50), percentile(all, 95)
	}
	return &s
}

// addTokens adds n to sum. An unknown on either side makes the sum unknown, except
// that the first run starts it.
func addTokens(sum, n *int64, first bool) *int64 {
	if n == nil || (sum == nil && !first) {
		return nil
	}
	v := *n
	if sum != nil {
		v += *sum
	}
	return &v
}

// percentile is the nearest-rank percentile, or nil of nothing: no request done
// has no task time, which JSON can't hold as a NaN.
func percentile(xs []float64, p float64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	rank := int(math.Ceil(p / 100 * float64(len(s))))
	v := s[max(rank, 1)-1]
	return &v
}

func optSec(f *float64) string {
	if f == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.1f", *f)
}

// streamCost is how a stream report prints dollars: a free model's are zero in
// fact, which the ledger can't know, as it has no price for a free model.
func streamCost(cost *float64, ctx ReportContext) string {
	switch {
	case ctx.Scripted:
		return "n/a (scripted)"
	case cost == nil && (ctx.ModelClass == ClassHostedFree || ctx.ModelClass == ClassLocal):
		return "$0 (free model)"
	}
	return optUSD(cost)
}

func (s *StreamReport) markdown(b *strings.Builder, ctx ReportContext) {
	b.WriteString("\n## Delegation under a message stream\n\n")
	fmt.Fprintf(b, "Stream clock scale: %g (1 is real time; work times and task times are at this scale). ", s.Scale)
	b.WriteString("Work is a script that only waits, so this measures scheduling, not the quality of any work. ")
	b.WriteString("A request counts as delegated when its work ran in a child of the main session, and as in main when it ran in the main session itself. ")
	b.WriteString("Task time runs from the request reaching the main session's log to its work finishing. Tokens and calls are the main session's and its children's, at the gate; the CI peer's never reach it.\n\n")
	if s.Unread > 0 {
		fmt.Fprintf(b, "%d stream runs left no outcome (stopped by a cap, broken or timed out) and are not below.\n\n", s.Unread)
	}
	b.WriteString("| Load | Arm | Runs | Runs delegating | Requests | Delegated | In main | Not done | Task s p50 | Task s p95 | Calls | Input | Output | Cache read | Cache write | Cost |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, g := range s.Groups {
		fmt.Fprintf(b, "| %s | %s | %d | %d of %d | %d | %d | %d | %d | %s | %s | %d | %s | %s | %s | %s | %s |\n",
			g.Load, g.Arm, g.Runs, g.RunsDelegating, g.Runs, g.Requests, g.Delegated, g.InMain, g.NotDone, optSec(g.TaskP50), optSec(g.TaskP95),
			g.Calls, optInt(g.Tokens.Input), optInt(g.Tokens.Output), optInt(g.Tokens.CacheRead), optInt(g.Tokens.CacheWrite), streamCost(g.Cost, ctx))
	}
	b.WriteString("\n### Stream runs\n\nOne row a run, so one odd run can't pass for a trend.\n\n")
	b.WriteString("| Load | Arm | # | Status | Ended | Delegated / in main / not done | Withdrawn but done | Children | Task s p50 | Task s p95 | Calls | Input | Output | Cache read | Cache write | Cost |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range s.Runs {
		t := r.Usage.Tokens
		fmt.Fprintf(b, "| %s | %s | %d | %s | %s | %d / %d / %d | %d | %d | %s | %s | %d | %s | %s | %s | %s | %s |\n",
			r.Load, r.Arm, r.Replicate, r.Status, r.Ended, r.Delegated, r.InMain, r.NotDone, r.CancelledDone, r.Children,
			optSec(r.TaskP50), optSec(r.TaskP95), r.Usage.Calls, optInt(t.Uncached), optInt(t.Output), optInt(t.CacheRead), optInt(t.CacheWrite),
			streamCost(r.Usage.Cost, ctx))
	}
	b.WriteString("\n### What these stream runs can't show\n\n")
	notes := []string{
		"Two streams, both made up here. Neither is a real workload, and the busy one is one guess at a group chat.",
		"Percentiles pool every done request of an arm and load, and requests in one run aren't independent: read the per-run rows before trusting a p95.",
		"With N runs per arm, a delegation rate of k of N runs has a wide interval; at N=5, 0 of 5 against 4 of 5 is the smallest split that says much.",
		"The delegate arm's prompt is one wording, in AGENTS.md. Another wording, or the same one in the system prompt, could do better or worse.",
		"A peer's message reaches the model when the main session's turn ends, so CI messages wait behind a busy turn in both arms.",
	}
	if ctx.Scripted {
		notes = append([]string{"The model was a script that delegates whenever the prompt says to and never otherwise. These numbers prove the path and say nothing about any model."}, notes...)
	}
	for _, n := range notes {
		fmt.Fprintf(b, "- %s\n", n)
	}
	b.WriteString("\n### Coordinator role\n\n")
	if ctx.Scripted {
		b.WriteString("No recommendation: a scripted model delegates by rule, so this run can't say whether a real one would.\n")
		return
	}
	b.WriteString("For the write-up: compare runs delegating and p95 between arms, under each load. ")
	b.WriteString("A coordinator is worth designing only if today's arm rarely delegates, the delegate arm does, and that lowers p95 under the busy load without a cost the quiet load can't carry.\n")
}
