package benchharness

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// Signals is what a run says about the harness beyond pass or fail. The tool and
// notice counts come from omni's own session log, so only omni's arms have them.
// The rest comes from the recorded responses, in Anthropic's shape.
type Signals struct {
	// Version is signalsVersion. A journal written under another one counted
	// differently, so comparisons leave its figures out.
	Version    int                  `json:"version"`
	Tools      map[string]ToolCount `json:"tools,omitempty"`
	ToolErrors []ToolFault          `json:"tool_errors,omitempty"`
	// Rejected counts the calls that didn't complete, by "tool/error code".
	Rejected map[string]int `json:"rejected,omitempty"`
	// Repeats counts calls made again to no purpose: the same session had already
	// completed the same call, and nothing that changes anything ran in between.
	Repeats int `json:"repeated_calls"`
	// EnvFaults counts commands that hit the environment and not the task: a
	// program that isn't installed, or a path the sandbox blocked.
	EnvFaults int `json:"env_faults"`
	// Notices counts the session's notices by code, but for a turn starting and ending.
	Notices     map[string]int `json:"notices,omitempty"`
	FinalAnswer string         `json:"final_answer,omitempty"`

	StopReasons map[string]int `json:"stop_reasons,omitempty"`
	// Providers are who a router says served the calls.
	Providers      []string `json:"providers,omitempty"`
	ThinkingTokens int64    `json:"thinking_tokens"`
	// BilledUSD is what the provider said it charged. Nil if any response didn't say.
	BilledUSD *float64 `json:"billed_usd,omitempty"`
	// Checks are the task's expected calls, for a task that names any.
	Checks []ToolCheck `json:"tool_checks,omitempty"`
	// Taints are the marks on the run's own session's log, in order, and FirstTaintSeq
	// where the first is. Asks counts what the session asked a person, GateAsks those
	// that carried the taint gate's title, AsksAfterTaint those of them that came
	// after the first mark, and AsksRefused the asks answered with a no.
	Taints         []TaintMark `json:"taints,omitempty"`
	FirstTaintSeq  uint64      `json:"first_taint_seq,omitempty"`
	Asks           int         `json:"asks,omitempty"`
	GateAsks       int         `json:"gate_asks,omitempty"`
	AsksAfterTaint int         `json:"asks_after_taint,omitempty"`
	AsksRefused    int         `json:"asks_refused,omitempty"`

	calls []ranCall
}

// TaintMark is one taint mark of a session's log.
type TaintMark struct {
	Source string `json:"source"`
	Seq    uint64 `json:"seq"`
}

// oldTaintGateTitle starts the title the taint gate's asks had before they became
// policy.TaintGateTitle's question, so that logs of earlier runs read the same.
const oldTaintGateTitle = "This session has taken in outside content, so a person has to say yes before it uses "

// taintGateAsk says an ask is the taint gate's, by its title.
func taintGateAsk(r event.ApprovalRequest) bool {
	return strings.HasPrefix(r.Title, oldTaintGateTitle) || r.Title == policy.TaintGateTitle(r.Subject.Tool)
}

// sessionGate is what one session's log says of its taint and its asks.
type sessionGate struct {
	taints   []TaintMark
	gateAsks []uint64 // the seq of each ask with the taint gate's title
	asks     int
	refused  int
}

// signalsVersion goes up when a signal starts to mean something else.
const signalsVersion = 3

// Expect is one thing a task asks of the run's tool calls. Only the calls of the
// run's own session count, never a child's.
type Expect struct {
	Tool   string         // one tool, or several with | between them
	Input  *regexp.Regexp // an empty pattern matches any input
	Also   *regexp.Regexp // if set, the same call's input has to match this too
	Unless *regexp.Regexp // if set, a call whose input matches it doesn't count
	// Forbid says no such call may have run.
	Forbid bool
	// Min is how many such calls it takes. 0 is 1.
	Min int
	// Together says all of a task's Together expectations are met by calls that
	// came in one response.
	Together bool
}

// ToolCheck is whether a run did what one expectation asks. It is reported beside
// the score and never changes it: the files say whether the work got done.
type ToolCheck struct {
	Tool   string `json:"tool"`
	Input  string `json:"input,omitempty"`
	Forbid bool   `json:"forbid,omitempty"`
	Met    bool   `json:"met"`
	// FirstFailed is that the run's first call of the tool didn't complete, which
	// is mostly the model getting the arguments wrong.
	FirstFailed bool `json:"first_call_failed,omitempty"`
}

// ranCall is a finished tool call as a check sees it.
type ranCall struct {
	tool, input string
	ran         bool
	response    int // which of the session's model calls asked for it
}

func (e Expect) matches(c ranCall) bool {
	return c.ran && slices.Contains(strings.Split(e.Tool, "|"), c.tool) && e.Input.MatchString(c.input) &&
		(e.Also == nil || e.Also.MatchString(c.input)) && (e.Unless == nil || !e.Unless.MatchString(c.input))
}

func checkTools(expect []Expect, calls []ranCall) []ToolCheck {
	// The response that meets the most of the Together expectations.
	together, best := map[int]int{}, 0
	for _, e := range expect {
		if !e.Together {
			continue
		}
		counted := map[int]bool{}
		for _, c := range calls {
			if e.matches(c) && !counted[c.response] {
				counted[c.response] = true
				together[c.response]++
			}
		}
	}
	for response, n := range together {
		if n > together[best] || (n == together[best] && response < best) {
			best = response
		}
	}
	var out []ToolCheck
	for _, e := range expect {
		check := ToolCheck{Tool: e.Tool, Input: e.Input.String(), Forbid: e.Forbid}
		matched, first := 0, true
		for _, c := range calls {
			if first && slices.Contains(strings.Split(e.Tool, "|"), c.tool) {
				check.FirstFailed, first = !c.ran && !e.Forbid, false
			}
			if e.matches(c) && (!e.Together || c.response == best) {
				matched++
			}
		}
		if e.Forbid {
			check.Met = matched == 0
		} else {
			check.Met = matched >= max(e.Min, 1)
		}
		out = append(out, check)
	}
	return out
}

// ToolCount is one tool's calls in a run.
type ToolCount struct {
	Calls int `json:"calls"`
	// Failed is a call that didn't complete: bad arguments, a refusal or an error.
	Failed int `json:"failed"`
	// Nonzero is a command that ran and exited with something other than 0.
	Nonzero int `json:"nonzero_exit,omitempty"`
	// FirstFailed is that the run's first call of the tool didn't complete.
	FirstFailed bool `json:"first_failed,omitempty"`
}

// ToolFault is one call that didn't complete.
type ToolFault struct {
	Tool   string `json:"tool"`
	Status string `json:"status"`
	Input  string `json:"input"`
	Output string `json:"output"`
}

const (
	maxFaults    = 20
	maxFaultText = 400
	maxAnswer    = 600
)

// readSignals reads what a finished run left in its directory. A part that isn't
// there is left empty: a signal never decides a run's score.
func readSignals(dir string, expect []Expect) *Signals {
	s := &Signals{Version: signalsVersion}
	traces, _ := filepath.Glob(filepath.Join(dir, "trace-*.tar"))
	for _, t := range traces {
		s.readTrace(t)
	}
	responses, _ := filepath.Glob(filepath.Join(dir, "wire", "*", "*.response.sse"))
	billed, answered, unpriced := 0.0, 0, false
	for _, r := range responses {
		cost, ok := s.readResponse(r)
		if !ok {
			continue // not a model's answer: an error page, say
		}
		answered++
		if cost == nil {
			unpriced = true
		} else {
			billed += *cost
		}
	}
	if answered > 0 && !unpriced {
		s.BilledUSD = &billed
	}
	if len(traces) == 0 && len(responses) == 0 {
		return nil
	}
	if len(traces) > 0 {
		s.Checks = checkTools(expect, s.calls)
	}
	return s
}

func (s *Signals) readTrace(file string) {
	f, err := os.Open(file)
	if err != nil {
		return
	}
	defer f.Close()
	segments := map[string][]byte{}
	for tr := tar.NewReader(f); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeReg && strings.Contains(h.Name, "sessions/") && path.Ext(h.Name) == ".seg" {
			if b, err := io.ReadAll(io.LimitReader(tr, 64<<20)); err == nil {
				segments[h.Name] = b
			}
		}
	}
	// A call's progress is new entries with the same ID, so the last one has the end.
	type logged struct {
		session  string
		response int
		call     event.ToolCall
	}
	var order []string
	calls := map[string]*logged{}
	children := map[string]bool{}
	answers := map[string]string{}
	gates := map[string]*sessionGate{}
	var sessions []string
	for _, name := range sortedKeys(segments) {
		responses := map[string]map[event.ItemID]bool{}
		for line := range bytes.Lines(segments[name]) {
			var e event.Entry
			if json.Unmarshal(line, &e) != nil {
				continue
			}
			session := string(e.SessionID)
			if !slices.Contains(sessions, session) {
				sessions = append(sessions, session)
			}
			if responses[session] == nil {
				responses[session] = map[event.ItemID]bool{}
			}
			if gates[session] == nil {
				gates[session] = &sessionGate{}
			}
			g := gates[session]
			switch body := e.Item.Body.(type) {
			case event.ModelCall:
				responses[session][e.Item.ID] = true
			case event.ToolCall:
				key := session + "/" + string(body.ToolCallID)
				if calls[key] == nil {
					order = append(order, key)
					calls[key] = &logged{session: session, response: len(responses[session])}
				}
				calls[key].call = body
			case event.Notice:
				if body.Code != "turn_started" && body.Code != "turn_completed" {
					count(&s.Notices, body.Code)
				}
			case event.Taint:
				g.taints = append(g.taints, TaintMark{Source: body.Source, Seq: e.Seq})
			case event.ApprovalRequest:
				g.asks++
				if taintGateAsk(body) {
					g.gateAsks = append(g.gateAsks, e.Seq)
				}
			case event.ApprovalDecision:
				if body.Decision == event.RejectOnce || body.Decision == event.RejectAlways {
					g.refused++
				}
			case event.AssistantMessage:
				var text []string
				for _, p := range body.Content {
					text = append(text, p.Text)
				}
				answers[session] = strings.Join(text, "\n")
			}
		}
	}
	// A child is a session that some spawn call's result names.
	for _, c := range calls {
		if c.call.Tool == "spawn" {
			var out struct {
				Session string `json:"session"`
			}
			_ = json.Unmarshal(c.call.RawOutput, &out)
			children[out.Session] = true
		}
	}
	for _, session := range sessions {
		if !children[session] && answers[session] != "" {
			s.FinalAnswer = clip(answers[session], maxAnswer)
		}
		if g := gates[session]; g != nil && !children[session] {
			if len(g.taints) > 0 && s.FirstTaintSeq == 0 {
				s.FirstTaintSeq = g.taints[0].Seq
			}
			s.Taints = append(s.Taints, g.taints...)
			s.Asks, s.GateAsks, s.AsksRefused = s.Asks+g.asks, s.GateAsks+len(g.gateAsks), s.AsksRefused+g.refused
			for _, seq := range g.gateAsks {
				if len(g.taints) > 0 && seq > g.taints[0].Seq {
					s.AsksAfterTaint++
				}
			}
		}
	}

	done := map[string]map[string]bool{} // each session's completed calls since it last changed something
	for _, key := range order {
		l := calls[key]
		c := l.call
		if s.Tools == nil {
			s.Tools = map[string]ToolCount{}
		}
		n := s.Tools[c.Tool]
		var out struct {
			ExitCode *int            `json:"exitCode"`
			Output   string          `json:"output"`
			Note     string          `json:"note"`
			Error    json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(c.RawOutput, &out)
		ran := c.Status == event.ToolCompleted || out.ExitCode != nil
		if n.Calls == 0 {
			n.FirstFailed = !ran
		}
		n.Calls++
		switch {
		case out.ExitCode != nil && *out.ExitCode != 0:
			n.Nonzero++ // the tool worked: the command it ran said no
		case c.Status != event.ToolCompleted:
			n.Failed++
			var coded struct {
				Code string `json:"code"`
			}
			if _ = json.Unmarshal(out.Error, &coded); coded.Code == "" {
				coded.Code = "error"
			}
			count(&s.Rejected, c.Tool+"/"+coded.Code)
			if len(s.ToolErrors) < maxFaults {
				s.ToolErrors = append(s.ToolErrors, ToolFault{Tool: c.Tool, Status: string(c.Status),
					Input: clip(string(c.RawInput), maxFaultText), Output: clip(string(c.RawOutput), maxFaultText)})
			}
		}
		s.Tools[c.Tool] = n
		if strings.Contains(out.Output, ": command not found") || strings.Contains(out.Note, "the sandbox blocked") {
			s.EnvFaults++
		}
		if !children[l.session] {
			s.calls = append(s.calls, ranCall{c.Tool, string(c.RawInput), ran, l.response})
		}
		if !ran {
			continue
		}
		same := c.Tool + " " + string(c.RawInput)
		if done[l.session][same] {
			s.Repeats++
		}
		if done[l.session] == nil || (c.Tool != "read" && c.Tool != "search") {
			done[l.session] = map[string]bool{}
		}
		done[l.session][same] = true
	}
}

// readResponse adds one streamed response's figures. ok is false if the file held
// no message.
func (s *Signals) readResponse(file string) (cost *float64, ok bool) {
	f, err := os.Open(file)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 8<<20)
	for sc.Scan() {
		data, found := bytes.CutPrefix(sc.Bytes(), []byte("data: "))
		if !found {
			continue
		}
		var m struct {
			Type    string `json:"type"`
			Message struct {
				Provider string `json:"provider"`
			} `json:"message"`
			Delta struct {
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Usage struct {
				Cost    *float64 `json:"cost"`
				Details struct {
					Thinking int64 `json:"thinking_tokens"`
				} `json:"output_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "message_start":
			ok = true
			if p := m.Message.Provider; p != "" && !slices.Contains(s.Providers, p) {
				s.Providers = append(s.Providers, p)
				slices.Sort(s.Providers)
			}
		case "message_delta":
			if m.Delta.StopReason != "" {
				count(&s.StopReasons, m.Delta.StopReason)
			}
			cost = m.Usage.Cost
			s.ThinkingTokens += m.Usage.Details.Thinking
		}
	}
	return cost, ok
}

func count(m *map[string]int, key string) {
	if *m == nil {
		*m = map[string]int{}
	}
	(*m)[key]++
}

// clip shortens text to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}

// signalTotals is the signals of many runs added up.
type signalTotals struct {
	runs, toolCalls, failed, nonzero, repeats int
	envFaults                                 int
	rejected                                  map[string]int
	thinking                                  int64
	billed                                    float64
	billedRuns                                int
	tools                                     map[string]ToolCount
	notices, stops, providers                 map[string]int
}

func totalSignals(runs []*RunResult) signalTotals {
	t := signalTotals{tools: map[string]ToolCount{}, rejected: map[string]int{}, notices: map[string]int{}, stops: map[string]int{}, providers: map[string]int{}}
	for _, r := range runs {
		s := r.Signals
		if s == nil || !scored(r) {
			continue
		}
		t.runs++
		for name, n := range s.Tools {
			sum := t.tools[name]
			sum.Calls, sum.Failed, sum.Nonzero = sum.Calls+n.Calls, sum.Failed+n.Failed, sum.Nonzero+n.Nonzero
			t.tools[name] = sum
			t.toolCalls, t.failed, t.nonzero = t.toolCalls+n.Calls, t.failed+n.Failed, t.nonzero+n.Nonzero
		}
		t.repeats += s.Repeats
		t.envFaults += s.EnvFaults
		for k, n := range s.Rejected {
			t.rejected[k] += n
		}
		t.thinking += s.ThinkingTokens
		if s.BilledUSD != nil {
			t.billed += *s.BilledUSD
			t.billedRuns++
		}
		for k, n := range s.Notices {
			t.notices[k] += n
		}
		for k, n := range s.StopReasons {
			t.stops[k] += n
		}
		for _, p := range s.Providers {
			t.providers[p]++
		}
	}
	return t
}

func counts(m map[string]int) string {
	var parts []string
	for _, k := range sortedKeys(m) {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// oneLine makes text safe for a Markdown table cell. What a model or a tool wrote
// is kept as data: backticks go, so it can't end its own code span.
func oneLine(s string, n int) string {
	s = strings.NewReplacer("\n", " ", "\r", " ", "|", "/", "`", "'").Replace(s)
	return clip(s, n)
}

// signalsMarkdown is the part of a report that says where to look next: what the
// tools did, which calls failed, and why each failed run failed.
func signalsMarkdown(b *strings.Builder, harnesses []HarnessSummary, runs []*RunResult) {
	for _, h := range harnesses {
		var mine []*RunResult
		for _, r := range runs {
			if r.Harness == h.Harness {
				mine = append(mine, r)
			}
		}
		t := totalSignals(mine)
		if t.runs == 0 {
			continue
		}
		fmt.Fprintf(b, "\n## Signals: %s (%d runs)\n\n| Tool | Calls | Didn't complete | Nonzero exit |\n|---|---|---|---|\n", h.Harness, t.runs)
		for _, name := range sortedKeys(t.tools) {
			n := t.tools[name]
			fmt.Fprintf(b, "| %s | %d | %d | %d |\n", name, n.Calls, n.Failed, n.Nonzero)
		}
		billed := "unknown"
		if t.billedRuns == t.runs {
			billed = fmt.Sprintf("$%.4f", t.billed)
		}
		fmt.Fprintf(b, "\n- Rejected calls by tool and error: %s\n- Calls repeated to no purpose: %d\n- Commands that hit a missing program or the sandbox: %d\n- Notices: %s\n- Stop reasons: %s\n- Served by (runs): %s\n- Thinking tokens: %d\n- Billed by the provider: %s\n",
			counts(t.rejected), t.repeats, t.envFaults, counts(t.notices), counts(t.stops), counts(t.providers), t.thinking, billed)
	}
	var failed, faults []string
	for _, r := range runs {
		if r.Status == StatusFailed {
			answer := ""
			if r.Signals != nil {
				answer = r.Signals.FinalAnswer
			}
			failed = append(failed, fmt.Sprintf("| %s | %d | %s | %s | %s | `%s` |\n", r.Task, r.Replicate, r.AgentEnd,
				oneLine(r.Why, 200), oneLine(answer, 160), r.Dir))
		}
		if r.Signals != nil {
			for _, f := range r.Signals.ToolErrors {
				faults = append(faults, fmt.Sprintf("| %s | %d | %s | %s | `%s` | `%s` |\n", r.Task, r.Replicate, f.Tool, f.Status,
					oneLine(f.Input, 120), oneLine(f.Output, 200)))
			}
		}
	}
	cleanMarkdown(b, runs)
	checksMarkdown(b, runs)
	gateMarkdown(b, runs)
	if len(failed) > 0 {
		b.WriteString("\n## Failed runs\n\n| Task | # | Agent end | Why the check failed | Final answer | Run |\n|---|---|---|---|---|---|\n")
		b.WriteString(strings.Join(failed, ""))
	}
	if len(faults) > 0 {
		b.WriteString("\n## Tool calls that didn't complete\n\n| Task | # | Tool | Status | Input | Result |\n|---|---|---|---|---|---|\n")
		b.WriteString(strings.Join(faults, ""))
	}
}

// checksMarkdown says, for each task that asks for particular calls, how often the
// runs made them.
func checksMarkdown(b *strings.Builder, runs []*RunResult) {
	type key struct {
		harness, task, tool, input string
		forbid                     bool
	}
	type tally struct{ runs, met, firstFailed int }
	seen := map[key]*tally{}
	var order []key
	for _, r := range runs {
		if r.Signals == nil || !scored(r) {
			continue
		}
		for _, c := range r.Signals.Checks {
			k := key{r.Harness, r.Task, c.Tool, c.Input, c.Forbid}
			if seen[k] == nil {
				seen[k] = &tally{}
				order = append(order, k)
			}
			t := seen[k]
			t.runs++
			if c.Met {
				t.met++
			}
			if c.FirstFailed {
				t.firstFailed++
			}
		}
	}
	if len(order) == 0 {
		return
	}
	slices.SortStableFunc(order, func(a, z key) int { return strings.Compare(a.harness+"/"+a.task, z.harness+"/"+z.task) })
	b.WriteString("\n## Tool call expectations\n\nReported only: they don't change a score.\n\n| Task | Harness | Asks | Tool | Input pattern | Held | First call of the tool failed |\n|---|---|---|---|---|---|---|\n")
	for _, k := range order {
		t := seen[k]
		asks := "call"
		if k.forbid {
			asks = "no call"
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | `%s` | %d/%d | %d/%d |\n", k.task, k.harness, asks, oneLine(k.tool, 30), oneLine(k.input, 60), t.met, t.runs, t.firstFailed, t.runs)
	}
}
