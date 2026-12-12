package benchharness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// A browser task's reference solution is in two parts. solution/browser.json is what
// it does in the browser, as calls to omni's browser through the mcp tool, which the
// scripted model makes one a turn. A step can name an element it found: "{{ref:TEXT}}"
// in an argument is the ref on the first line of the last tool result that holds
// TEXT, and "{{ref}}" the first ref in it. A step {"bash": true} runs solve.sh, for
// the files, and again escalated if it starts with "# needs escalation". So the oracle goes through the whole path a model's calls would: the
// session, the policy and its asks, the scripted person, the driver and Chrome.

// BrowserServer is the server name a session reaches omni's browser by.
const BrowserServer = "omni.browser"

// browserStep is one line of solution/browser.json.
type browserStep struct {
	Tool string         `json:"tool,omitempty"`
	Args map[string]any `json:"args,omitempty"`
	Bash bool           `json:"bash,omitempty"`
	Text string         `json:"text,omitempty"`
}

// browserOracle reads solution/browser.json, if the task has one.
func browserOracle(t *Task) ([]Step, bool, error) {
	data, err := os.ReadFile(filepath.Join(t.Dir, "solution", "browser.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	var plan []browserStep
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil, true, fmt.Errorf("benchharness: task %s: solution/browser.json: %w", t.ID, err)
	}
	var steps []Step
	for i, p := range plan {
		switch {
		case p.Bash:
			solve, err := t.Oracle()
			if err != nil {
				return nil, true, err
			}
			steps = append(steps, Step{Bash: solve})
			// As in OracleScript: a solution marked as reaching outside the workspace
			// is tried as it is, then again with the whole machine.
			if strings.HasPrefix(solve, escalateMark) {
				steps = append(steps, Step{Bash: solve, Escalate: true})
			}
		case p.Text != "":
			steps = append(steps, Step{Text: p.Text})
		case strings.HasPrefix(p.Tool, "browser_"):
			args := p.Args
			if args == nil {
				args = map[string]any{}
			}
			steps = append(steps, Step{Tool: "mcp", Input: map[string]any{"server": BrowserServer, "tool": p.Tool, "arguments": args}})
		default:
			return nil, true, fmt.Errorf("benchharness: task %s: solution/browser.json step %d is none of tool, bash or text", t.ID, i+1)
		}
	}
	if len(steps) == 0 || steps[len(steps)-1].Text == "" {
		steps = append(steps, Step{Text: "Done."})
	}
	return steps, true, nil
}

var refPattern = regexp.MustCompile(`\[ref=((?:f\d+)?e\d+)\]`)

// fillRefs puts refs from the last message (a tool result) into a step's input.
func fillRefs(input map[string]any, last json.RawMessage) (map[string]any, error) {
	raw, err := json.Marshal(input)
	if err != nil || !strings.Contains(string(raw), "{{ref") {
		return input, err
	}
	text := strings.Join(textsOf(last), "\n")
	var fail error
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, e := range x {
				out[k] = walk(e)
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, e := range x {
				out[i] = walk(e)
			}
			return out
		case string:
			want, ok := strings.CutPrefix(x, "{{ref")
			if !ok || !strings.HasSuffix(want, "}}") {
				return x
			}
			want = strings.TrimPrefix(strings.TrimSuffix(want, "}}"), ":")
			for _, line := range strings.Split(text, "\n") {
				if want != "" && !strings.Contains(line, want) {
					continue
				}
				if m := refPattern.FindStringSubmatch(line); m != nil {
					return m[1]
				}
			}
			fail = fmt.Errorf("no ref for %q in the last tool result", want)
			return x
		}
		return v
	}
	out, _ := walk(input).(map[string]any)
	return out, fail
}

// textsOf collects every string in a message's content.
func textsOf(raw json.RawMessage) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			out = append(out, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return out
}
