package benchharness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

func postJSON(t *testing.T, url, body string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// streamed reads a Chat Completions stream the way a client does: it joins the
// pieces of a tool call's arguments and keeps the usage chunk.
type streamed struct {
	content, name, args, finish string
	usage                       map[string]any
	done                        bool
}

func readStream(t *testing.T, body string) streamed {
	t.Helper()
	var s streamed
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			s.done = true
			continue
		}
		var c struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Function struct{ Name, Arguments string }
					} `json:"tool_calls"`
				}
				FinishReason *string `json:"finish_reason"`
			}
			Usage map[string]any
		}
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			t.Fatalf("chunk %q: %v", data, err)
		}
		for _, ch := range c.Choices {
			s.content += ch.Delta.Content
			for _, tc := range ch.Delta.ToolCalls {
				s.name += tc.Function.Name
				s.args += tc.Function.Arguments
			}
			if ch.FinishReason != nil {
				s.finish = *ch.FinishReason
			}
		}
		if c.Usage != nil {
			s.usage = c.Usage
		}
	}
	return s
}

const chatPath = "/v1/chat/completions"

func TestScriptedOpenAIStreamsABashCall(t *testing.T) {
	srv := httptest.NewServer(&Scripted{Model: "m", Steps: []Step{{Bash: "echo fixed > code.txt", Escalate: true}, {Text: "Done."}}})
	defer srv.Close()
	req := `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"fix it"}]}`
	resp, body := postJSON(t, srv.URL+chatPath, req)
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content type %q", ct)
	}
	s := readStream(t, body)
	if s.name != "bash" || s.finish != "tool_calls" || !s.done {
		t.Fatalf("stream %+v", s)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(s.args), &args); err != nil || args["command"] != "echo fixed > code.txt" {
		t.Errorf("arguments %q (%v): the pieces didn't join into the call", s.args, err)
	}
	if strings.Contains(body, "escalate") {
		t.Error("omni's escalation leaked into another harness's tool call")
	}
	if s.usage == nil || s.usage["completion_tokens"].(float64) <= 0 {
		t.Errorf("usage %v", s.usage)
	}

	// The second turn has an assistant message behind it, so the script moves on.
	req = `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"fix it"},{"role":"assistant","content":null},{"role":"tool","content":"ok"}]}`
	_, body = postJSON(t, srv.URL+chatPath, req)
	s = readStream(t, body)
	if s.content != "Done." || s.finish != "stop" || s.name != "" {
		t.Errorf("second turn %+v", s)
	}
}

func TestScriptedOpenAIUsageOnlyWhenAsked(t *testing.T) {
	srv := httptest.NewServer(&Scripted{Model: "m", Steps: []Step{{Text: "hi"}}})
	defer srv.Close()
	_, body := postJSON(t, srv.URL+chatPath, `{"model":"m","stream":true,"messages":[{"role":"user","content":"x"}]}`)
	if s := readStream(t, body); s.usage != nil {
		t.Errorf("usage %v sent to a client that didn't ask, which OpenAI doesn't do", s.usage)
	}
}

func TestScriptedOpenAINotStreaming(t *testing.T) {
	srv := httptest.NewServer(&Scripted{Model: "m", Steps: []Step{{Bash: "ls"}}})
	defer srv.Close()
	_, body := postJSON(t, srv.URL+chatPath, `{"model":"m","messages":[{"role":"user","content":"x"}]}`)
	var got struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
			FinishReason string `json:"finish_reason"`
		}
		Usage struct {
			Prompt     int `json:"prompt_tokens"`
			Completion int `json:"completion_tokens"`
		}
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Choices) != 1 || got.Choices[0].FinishReason != "tool_calls" || got.Choices[0].Message.ToolCalls[0].Function.Name != "bash" {
		t.Fatalf("reply %s", body)
	}
	if got.Usage.Prompt == 0 || got.Usage.Completion == 0 {
		t.Errorf("usage %+v", got.Usage)
	}
}

func TestScriptedOpenAIRateLimitsInOpenAIShape(t *testing.T) {
	srv := httptest.NewServer(&Scripted{Model: "m", RateLimits: 1, RetryAfter: 3, Steps: []Step{{Text: "hi"}}})
	defer srv.Close()
	resp, body := postJSON(t, srv.URL+chatPath, `{"model":"m","messages":[]}`)
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "3" || !strings.Contains(body, "rate_limit_exceeded") {
		t.Errorf("limit: %d %v %s", resp.StatusCode, resp.Header, body)
	}
	if resp, _ = postJSON(t, srv.URL+chatPath, `{"model":"m","messages":[]}`); resp.StatusCode != 200 {
		t.Errorf("after the limit: %d", resp.StatusCode)
	}
}

func TestScriptedStyleServesOnlyItsOwnAPI(t *testing.T) {
	srv := httptest.NewServer(&Scripted{Model: "m", Style: StyleOpenAI, Steps: []Step{{Text: "hi"}}})
	defer srv.Close()
	if resp, _ := postJSON(t, srv.URL+"/v1/messages", `{"messages":[]}`); resp.StatusCode != 404 {
		t.Errorf("Messages on an OpenAI-only script: %d, want 404", resp.StatusCode)
	}
	if resp, _ := postJSON(t, srv.URL+chatPath, `{"messages":[]}`); resp.StatusCode != 200 {
		t.Errorf("Chat Completions: %d", resp.StatusCode)
	}
	// With no style set, both are served.
	both := httptest.NewServer(&Scripted{Model: "m", Steps: []Step{{Text: "hi"}}})
	defer both.Close()
	for _, p := range []string{"/v1/messages", chatPath} {
		if resp, _ := postJSON(t, both.URL+p, `{"messages":[]}`); resp.StatusCode != 200 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
}

// The ledger is what reads the wire in a real run, so the script's usage has to
// survive it: a stream and a plain reply both give tokens, with cache reads later.
func TestScriptedOpenAIUsageReadsBackThroughTheLedger(t *testing.T) {
	srv := httptest.NewServer(&Scripted{Model: "m", Steps: []Step{{Bash: "ls"}, {Text: "Done."}}})
	defer srv.Close()
	later := `,{"role":"assistant","content":null},{"role":"tool","content":"x"}`
	for name, req := range map[string]string{
		"stream": `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"` + strings.Repeat("a", 400) + `"}` + later + `]}`,
		"plain":  `{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("a", 400) + `"}` + later + `]}`,
	} {
		_, body := postJSON(t, srv.URL+chatPath, req)
		resp := ledger.Parse(strings.NewReader(body), ledger.ProviderOpenAI, 200)
		if resp.Output == nil || *resp.Output <= 0 {
			t.Errorf("%s: output %v from %s", name, resp.Output, body)
		}
		if resp.CacheRead == nil || *resp.CacheRead <= 0 {
			t.Errorf("%s: cache read %v, want the scripted hit on a later turn", name, resp.CacheRead)
		}
		if resp.Uncached == nil {
			t.Errorf("%s: uncached tokens unknown", name)
		}
	}
}

// opencode isn't installed here, so none of this has run against the real thing.
// What can be checked is what we hand it: the config, the command line and the
// path its traffic takes to the gate.
func TestOpencodeAdapterCommandAndConfig(t *testing.T) {
	conf, err := opencodeConfig("qwen3:4b", "http://127.0.0.1:18080")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		AutoUpdate bool           `json:"autoupdate"`
		Share      string         `json:"share"`
		Model      string         `json:"model"`
		Permission map[string]any `json:"permission"`
		Provider   map[string]struct {
			NPM     string `json:"npm"`
			Options struct {
				BaseURL string `json:"baseURL"`
				APIKey  string `json:"apiKey"`
			} `json:"options"`
			Models map[string]struct {
				ToolCall bool `json:"tool_call"`
			} `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(conf, &c); err != nil {
		t.Fatal(err)
	}
	p := c.Provider["bench"]
	switch {
	case c.AutoUpdate || c.Share != "disabled":
		t.Errorf("updates or sharing left on: %+v", c)
	case c.Model != "bench/qwen3:4b":
		t.Errorf("model %q", c.Model)
	case p.NPM != "@ai-sdk/openai-compatible":
		t.Errorf("provider package %q: it has to be the one that speaks Chat Completions", p.NPM)
	case p.Options.BaseURL != "http://127.0.0.1:18080/v1":
		t.Errorf("base URL %q, want the relay with /v1 so calls land on %s", p.Options.BaseURL, chatPath)
	case p.Options.APIKey == "" || strings.Contains(string(conf), "sk-"):
		t.Errorf("api key %q: opencode wants one set, and it must not be real", p.Options.APIKey)
	case !p.Models["qwen3:4b"].ToolCall:
		t.Error("the model isn't declared tool-capable")
	}
	if !modelPaths[chatPath] {
		t.Errorf("the gate doesn't pass %s, so opencode could never reach the model", chatPath)
	}

	// And the command line, through the engine it runs on.
	engine := &recordingEngine{}
	scratch := t.TempDir()
	task := &Task{Instruction: "fix the bug"}
	stage := &Stage{Engine: engine, Container: "c1", Model: "qwen3:4b", ModelURL: "http://127.0.0.1:18080", WorkDir: "/app", Scratch: scratch, Task: task}
	stage.Log = new(bytes.Buffer)
	if err := (Opencode{}).Start(t.Context(), stage); err != nil {
		t.Fatal(err)
	}
	if _, err := (Opencode{}).Run(t.Context(), stage); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(scratch, "opencode.json")); err != nil {
		t.Errorf("config not written: %v", err)
	}
	if engine.copied[0] != benchDir+"/opencode.json" {
		t.Errorf("config copied to %v", engine.copied)
	}
	got := engine.execs[0]
	want := []string{opencodeBin, "run", "--model", "bench/qwen3:4b", "fix the bug"}
	if strings.Join(got.Argv, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("argv %q, want %q", got.Argv, want)
	}
	env := strings.Join(got.Env, " ")
	for _, w := range []string{"OPENCODE_CONFIG=" + benchDir + "/opencode.json", "OPENCODE_DISABLE_AUTOUPDATE=1"} {
		if !strings.Contains(env, w) {
			t.Errorf("env %q lacks %s", env, w)
		}
	}
	if got.Dir != "/app" {
		t.Errorf("runs in %q", got.Dir)
	}
	if (Opencode{}).Version() != "1.19.5" {
		t.Errorf("version %s: the pin moved", Opencode{}.Version())
	}
}

// recordingEngine notes what a harness asks of its container and does none of it.
type recordingEngine struct {
	Engine
	copied []string
	execs  []ExecSpec
}

func (e *recordingEngine) CopyIn(_ context.Context, _, _, dst string) error {
	e.copied = append(e.copied, dst)
	return nil
}

func (e *recordingEngine) Exec(_ context.Context, _ string, s ExecSpec) (int, error) {
	e.execs = append(e.execs, s)
	return 0, nil
}
