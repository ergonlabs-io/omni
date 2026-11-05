package nudge

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHookServerFeedsTheMonitorAndDecidesNothing(t *testing.T) {
	c := newClock()
	m := newWatched(c)
	m.RequestStart()
	m.RequestEnd()
	h, err := ListenHooks(m)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if !strings.HasPrefix(h.URL(), "http://127.0.0.1:") || !strings.HasPrefix(h.URL(), h.Origin()+"/idle/") {
		t.Fatalf("url = %s", h.URL())
	}
	for _, ev := range []string{EventSubmit, EventStop} {
		code, body := post(t, h.URL(), `{"hook_event_name":"`+ev+`","session_id":"x","prompt":"secret"}`)
		if code != 200 || body != "{}" {
			t.Fatalf("%s: %d %q", ev, code, body)
		}
	}
	c.add(time.Minute)
	if v := m.Check(); !v.OK {
		t.Fatalf("%+v", v)
	}
	// A permission request is answered with no decision at all.
	code, body := post(t, h.URL(), `{"hook_event_name":"PermissionRequest","tool_name":"Bash"}`)
	if code != 200 || body != "{}" {
		t.Fatalf("%d %q", code, body)
	}
	wantSkip(t, m, "permission prompt")
}

func TestHookServerIgnoresWhatItCannotRead(t *testing.T) {
	m := newWatched(newClock())
	h, err := ListenHooks(m)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	for _, body := range []string{`not json`, `{"hook_event_name":42}`, `{}`} {
		if code, _ := post(t, h.URL(), body); code != 200 {
			t.Fatalf("%q: %d", body, code)
		}
	}
	wantSkip(t, m, "hooks haven't reported")
	// Another path, or another method, is not the agent's.
	if code, _ := post(t, h.Origin()+"/idle/guess", `{"hook_event_name":"Stop"}`); code != 404 {
		t.Fatalf("guessed path: %d", code)
	}
	resp, err := http.Get(h.URL())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
}
