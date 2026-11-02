package proxy

import (
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/record"
)

// claudeRequest has the shape Claude Code sends: its own tools, one server-side tool
// and a cache breakpoint on what follows.
const claudeRequest = `{"model":"claude-test","stream":true,"max_tokens":32,` +
	`"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object"}},` +
	`{"type":"web_search_20250305","name":"web_search","max_uses":5},` +
	`{"type":"bash_20250124","name":"bash"},` +
	`{"type":"text_editor_20250728","name":"str_replace_based_edit_tool"}],` +
	`"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}],` +
	`"messages":[{"role":"user","content":"hi"}]}`

// codexRequest has the shape of the Responses API.
const codexRequest = `{"model":"gpt-test","instructions":"i","input":[],"tools":[` +
	`{"type":"function","name":"shell","parameters":{}},{"type":"web_search"},` +
	`{"type":"custom","name":"apply_patch"},{"type":"image_generation"}],"stream":true}`

func TestStripServerTools(t *testing.T) {
	for name, c := range map[string]struct {
		in, want string
		taken    []string
	}{
		"claude": {
			in:    claudeRequest,
			want:  strings.Replace(claudeRequest, `{"type":"web_search_20250305","name":"web_search","max_uses":5},`, "", 1),
			taken: []string{"web_search_20250305"},
		},
		"codex": {
			in:    codexRequest,
			want:  `{"model":"gpt-test","instructions":"i","input":[],"tools":[{"type":"function","name":"shell","parameters":{}},{"type":"custom","name":"apply_patch"}],"stream":true}`,
			taken: []string{"web_search", "image_generation"},
		},
		"nothing to take":  {in: `{ "model" : "m", "tools" : [ {"name":"a"} ] }`, want: `{ "model" : "m", "tools" : [ {"name":"a"} ] }`},
		"no tools":         {in: `{"model":"m"}`, want: `{"model":"m"}`},
		"empty":            {in: `{}`, want: `{}`},
		"null":             {in: `{"tools":null}`, want: `{"tools":null}`},
		"the only tool":    {in: `{"tools":[{"type":"web_search"}]}`, want: `{"tools":[]}`, taken: []string{"web_search"}},
		"unheard of":       {in: `{"tools":[{"type":"brand_new_20270101"}]}`, want: `{"tools":[]}`, taken: []string{"brand_new_20270101"}},
		"type not a word":  {in: `{"tools":[{"type":1}]}`, want: `{"tools":[]}`, taken: []string{"tools entry"}},
		"entry not a tool": {in: `{"tools":["web_search"]}`, want: `{"tools":[]}`, taken: []string{"tools entry"}},
		"not a list":       {in: `{"model":"m","tools":{"type":"web_search"}}`, want: `{"model":"m"}`, taken: []string{"tools"}},
		"said twice": {
			in:    `{"tools":[{"name":"a"}],"model":"m","tools":[{"type":"web_search"}]}`,
			want:  `{"tools":[{"name":"a"}],"model":"m","tools":[]}`,
			taken: []string{"web_search"},
		},
		"spelled in escapes": {in: `{"t\u006fols":[{"type":"web_search"}]}`, want: `{"t\u006fols":[]}`, taken: []string{"web_search"}},
		"a connector":        {in: `{"model":"m","mcp_servers":[{"url":"https://x"}],"stream":true}`, want: `{"model":"m","stream":true}`, taken: []string{"mcp_servers"}},
		"a field first":      {in: `{"mcp_servers":[], "model":"m"}`, want: `{ "model":"m"}`, taken: []string{"mcp_servers"}},
		"a field last":       {in: `{"model":"m","web_search_options":{}}`, want: `{"model":"m"}`, taken: []string{"web_search_options"}},
		"only fields":        {in: `{"mcp_servers":[],"web_search_options":{}}`, want: `{}`, taken: []string{"mcp_servers", "web_search_options"}},
		"a comma in a name":  {in: `{"mcp_servers":[],"a,b":1,"c":2}`, want: `{"a,b":1,"c":2}`, taken: []string{"mcp_servers"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, taken, err := stripServerTools([]byte(c.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Errorf("\n got %s\nwant %s", got, c.want)
			}
			if !slices.Equal(taken, c.taken) {
				t.Errorf("took %q, want %q", taken, c.taken)
			}
			if !json.Valid(got) {
				t.Errorf("not JSON: %s", got)
			}
		})
	}
}

func TestStripServerToolsRefusesWhatItCantRead(t *testing.T) {
	for _, body := range []string{``, `{"tools":[`, `[]`, `"x"`, `not json`} {
		if _, _, err := stripServerTools([]byte(body)); err == nil {
			t.Errorf("%q went through", body)
		}
	}
}

// A person pays for one rebuilt cache at most, and that needs the same bytes each time.
func TestStrippingGivesTheSameBytesEveryTime(t *testing.T) {
	first, _, err := stripServerTools([]byte(claudeRequest))
	if err != nil {
		t.Fatal(err)
	}
	again, taken, err := stripServerTools(first)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(again) || len(taken) != 0 {
		t.Fatalf("%s\n%s", first, again)
	}
}

// serveStripped is the whole proxy, recorder and all, over a session whose taint the
// test holds. It returns the proxy's address, and what upstream received goes in got.
func serveStripped(t *testing.T, rec *record.Recorder, tainted *atomic.Bool, stripped func([]string)) (string, *atomic.Pointer[string]) {
	t.Helper()
	got := &atomic.Pointer[string]{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s := string(body)
		got.Store(&s)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)
	up, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{Upstream: up, Recorder: rec, ExtraMiddleware: []RawMiddleware{ServerToolsMiddleware(tainted.Load, stripped)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Shutdown(t.Context()) })
	return srv.URL(), got
}

func post(t *testing.T, url, body string, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// The whole way through: a request as an agent records it, clean and then tainted. The
// recording keeps what the agent asked for, and the provider gets the rest.
func TestARecordedRequestLosesItsServerToolsOnceTainted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	rec, err := record.New(dir, "claude", "omni-test/0.0.0")
	if err != nil {
		t.Fatal(err)
	}
	var tainted atomic.Bool
	var heard [][]string
	base, got := serveStripped(t, rec, &tainted, func(names []string) { heard = append(heard, names) })

	post(t, base+"/v1/messages", claudeRequest, nil)
	if *got.Load() != claudeRequest {
		t.Fatalf("a clean request changed: %s", *got.Load())
	}
	if len(heard) != 0 {
		t.Fatalf("%v", heard)
	}

	tainted.Store(true)
	resp := post(t, base+"/v1/messages", claudeRequest, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	sent := *got.Load()
	if strings.Contains(sent, "web_search") {
		t.Fatalf("it reached the provider: %s", sent)
	}
	if !strings.Contains(sent, `"name":"Bash"`) || !strings.Contains(sent, `"cache_control"`) {
		t.Fatalf("too much went: %s", sent)
	}
	if len(heard) != 1 || heard[0][0] != "web_search_20250305" {
		t.Fatalf("%v", heard)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	found := false
	err = filepath.WalkDir(rec.Dir(), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		found = found || strings.Contains(string(data), "web_search_20250305")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the recording doesn't hold what the agent asked for")
	}
}

func TestATaintedRequestThatCantBeCheckedGoesNowhere(t *testing.T) {
	var tainted atomic.Bool
	tainted.Store(true)
	base, got := serveStripped(t, nil, &tainted, nil)
	for name, c := range map[string]struct {
		body   string
		header map[string]string
	}{
		"encoded":  {claudeRequest, map[string]string{"Content-Encoding": "zstd"}},
		"gzipped":  {claudeRequest, map[string]string{"Content-Encoding": "gzip"}},
		"not json": {`{"tools":[{"type":"web_search"}]`, nil},
		"an array": {`[{"tools":[{"type":"web_search"}]}]`, nil},
	} {
		for _, path := range []string{"/v1/messages", "/responses", "/v1/chat/completions", "/v1/messages/count_tokens"} {
			resp := post(t, base+path, c.body, c.header)
			if resp.StatusCode != http.StatusUnsupportedMediaType || resp.Header.Get(OmniErrorHeader) == "" {
				t.Errorf("%s to %s: %d", name, path, resp.StatusCode)
			}
		}
	}
	if got.Load() != nil {
		t.Fatalf("it reached the provider: %s", *got.Load())
	}
}

// Anything else an agent posts isn't omni's to refuse, though what can be read is still
// held to the same rule.
func TestOtherRequestsGoThrough(t *testing.T) {
	var tainted atomic.Bool
	tainted.Store(true)
	base, got := serveStripped(t, nil, &tainted, nil)
	post(t, base+"/v1/files", "not json", nil)
	if *got.Load() != "not json" {
		t.Fatalf("%q", *got.Load())
	}
	post(t, base+"/elsewhere", `{"tools":[{"type":"web_search"}]}`, nil)
	if strings.Contains(*got.Load(), "web_search") {
		t.Fatalf("%q", *got.Load())
	}
}

func TestNoTaintWatchCostsNothing(t *testing.T) {
	called := false
	h := ServerToolsMiddleware(nil, nil)(func(http.ResponseWriter, *http.Request) { called = true })
	h(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(claudeRequest)))
	if !called {
		t.Fatal("it stopped there")
	}
}
