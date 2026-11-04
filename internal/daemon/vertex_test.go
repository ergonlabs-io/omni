package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/keyhelper"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// A native session on a Claude-on-Vertex model, against a mock Vertex: the address holds
// the project, the location and the model, the token from the helper goes as a bearer
// token, and the body has no model. Nothing here reaches Google, and no gcloud runs: the
// helper is a script that prints a fake token.
func TestANativeSessionRunsOnAVertexMock(t *testing.T) {
	type seen struct{ path, auth, body string }
	var (
		mu    sync.Mutex
		calls []seen
	)
	backend := replaybackend.Script(anthropicReply("", "echo hi"), anthropicReply(finished, ""))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, seen{r.URL.EscapedPath(), r.Header.Get("Authorization"), string(body)})
		mu.Unlock()
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	path, _ := fakeHelper(t, "echo "+helperKey)

	conf := "[native]\nbackend = \"gcp\"\n" + allowReal + "\n[backends.gcp]\napi_style = \"anthropic-vertex\"\n" +
		"base_url = \"" + upstream.URL + "\"\nvertex_project = \"demo-project-123\"\nvertex_location = \"us-east5\"\n" +
		"api_key_helper = [\"" + path + "\"]\n"
	m := modelsIn(t, conf)
	logs := &syncBuffer{}
	helpers(t, &m, keyhelper.Options{})
	run := runWithHelper(t, m, "", finished, logs)

	mu.Lock()
	defer mu.Unlock()
	if len(calls) < 2 {
		t.Fatalf("%d requests", len(calls))
	}
	for i, c := range calls {
		const want = "/v1/projects/demo-project-123/locations/us-east5/publishers/anthropic/models/claude-test:streamRawPredict"
		if c.path != want {
			t.Errorf("request %d went to %s", i, c.path)
		}
		if c.auth != "Bearer "+helperKey {
			t.Errorf("request %d sent a different token", i)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.body), &top); err != nil {
			t.Fatal(err)
		}
		if _, ok := top["model"]; ok || string(top["anthropic_version"]) != `"vertex-2023-10-16"` {
			t.Errorf("request %d has the wrong envelope", i)
		}
		if !strings.Contains(c.body, `"cache_control"`) {
			t.Errorf("request %d has no cache breakpoints", i)
		}
	}
	// Usage is on the log, and it is Anthropic's, priced at the first party's rates.
	for _, want := range []string{`"anthropic-vertex"`, `"provider":"anthropic"`, `"inputTokens":5`} {
		if !strings.Contains(run.logText, want) {
			t.Errorf("the session's files don't hold %s", want)
		}
	}
	for where, text := range map[string]string{"the session's files": run.logText, "the daemon's log": logs.String()} {
		if strings.Contains(text, helperKey) {
			t.Errorf("the token is in %s", where)
		}
	}
}
