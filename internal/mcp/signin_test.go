package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// signInSite is a practice site with a sign-in form, on loopback. It is never a real
// site, and its accounts are this test's.
type signInSite struct {
	pings
	srv  *httptest.Server
	mu   sync.Mutex
	who  map[string]string // session cookie -> username
	seen []string          // every form it was sent
}

func newSignInSite(t *testing.T) *signInSite {
	s := &signInSite{who: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *signInSite) url(path string) string { return s.srv.URL + path }

// at is the same site under localhost, which a browser keeps apart from 127.0.0.1.
func (s *signInSite) at(path string) string {
	return strings.Replace(s.srv.URL, "127.0.0.1", "localhost", 1) + path
}

func (s *signInSite) forms() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

func (s *signInSite) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	if name, ok := strings.CutPrefix(r.URL.Path, "/ping/"); ok {
		s.ping(name)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch r.URL.Path {
	case "/login":
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			s.mu.Lock()
			s.seen = append(s.seen, string(body))
			id := fmt.Sprintf("sid-%d", len(s.seen))
			s.mu.Unlock()
			vals, _ := parseForm(string(body))
			s.mu.Lock()
			s.who[id] = vals["username"]
			s.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: id, Path: "/", MaxAge: 3600, HttpOnly: true})
			http.Redirect(w, r, "/home", http.StatusSeeOther)
			return
		}
		io.WriteString(w, page("Sign in", `<main><h1>Sign in to Practice</h1><form action="/login" method="post">
<label>Username <input name="username" type="text" autocomplete="off"></label><br>
<label>Password <input name="password" type="password" autocomplete="off"></label><br>
<button type="submit">Sign in</button></form></main>`))
	case "/home":
		name := ""
		if c, err := r.Cookie("sid"); err == nil {
			s.mu.Lock()
			name = s.who[c.Value]
			s.mu.Unlock()
		}
		if name == "" {
			io.WriteString(w, page("Home", `<main><h1>Signed out</h1></main>`))
			return
		}
		io.WriteString(w, page("Home", `<main><h1>Welcome</h1><p>Signed in as `+name+`</p></main>`))
	case "/profile":
		// What a person types in Chrome's own window, which the daemon never sees: here
		// the page fills the field a moment after it loads, as their typing would.
		io.WriteString(w, page("Profile", `<main><h1>Profile</h1><label>Display name <input id="n" type="text" autocomplete="off"></label>
<script>setTimeout(() => { document.getElementById('n').value = 'window-typed-5521'; fetch('/ping/typed'); }, 600);</script></main>`))
	case "/seed":
		http.SetCookie(w, &http.Cookie{Name: "pref", Value: "dark", Path: "/", MaxAge: 3600})
		io.WriteString(w, page("Seeded", `<main><h1>Seeded</h1></main>`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func parseForm(body string) (map[string]string, error) {
	out := map[string]string{}
	for _, kv := range strings.Split(body, "&") {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = strings.ReplaceAll(v, "%40", "@")
	}
	return out, nil
}

// A person takes the browser over, signs in to a practice site, and hands it back
// (BR-12). Nothing they typed reaches the agent afterwards: not a read of the page
// that greets them by name, not a field they filled where omni couldn't see, not a
// session's log. The sign-in is then listed by site, with no cookie's name or value,
// and taken away for that site alone.
func TestAPersonSignsInAndTheAgentNeverSeesWhatTheyTyped(t *testing.T) {
	site := newSignInSite(t)
	l := newLive(t, newMockSite(t), filepath.Join(shortDir(t), "profile"), false)

	if out := l.text("browser_navigate", map[string]any{"url": site.url("/login")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	read := l.text("browser_read", map[string]any{})
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "textbox", "Username")}); !strings.Contains(out, "Now at") {
		t.Fatalf("click: %s", out)
	}

	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": true}); err != nil || !tabs.Held {
		t.Fatalf("hold: %+v %v", tabs, err)
	}
	// While the person has it, the agent gets nothing: no read, no picture.
	for _, tool := range []string{"browser_read", "browser_screenshot"} {
		if out := l.text(tool, map[string]any{}); !strings.Contains(out, "taken over the browser") {
			t.Fatalf("%s while the person held it: %.300s", tool, out)
		}
	}

	const user, pass = "alice-signin-4471", "pw-signin-9083"
	if _, err := paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{
		{"type": "text", "text": user},
		{"type": "keydown", "key": "Tab"}, {"type": "keyup", "key": "Tab"},
		{"type": "text", "text": pass},
		{"type": "keydown", "key": "Enter"}, {"type": "keyup", "key": "Enter"},
	}}); err != nil {
		t.Fatalf("input: %v", err)
	}
	waitFor(t, "the sign-in reaches the practice site", func() bool {
		for _, f := range site.forms() {
			if strings.Contains(f, "username="+user) && strings.Contains(f, "password="+pass) {
				return true
			}
		}
		return false
	})
	waitFor(t, "the practice site greets them", func() bool {
		tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
		return err == nil && len(tabs.Tabs) == 1 && strings.HasSuffix(tabs.Tabs[0].URL, "/home")
	})
	// They fill a field in a way omni can't see, as in Chrome's own window, and a
	// second site sets a cookie of its own.
	if _, err := paneDo(t, v, map[string]any{"op": "navigate", "url": site.url("/profile")}); err != nil {
		t.Fatal(err)
	}
	site.await(t, "typed")
	if _, err := paneDo(t, v, map[string]any{"op": "open", "url": site.at("/seed")}); err != nil {
		t.Fatal(err)
	}
	if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": false}); err != nil || tabs.Held {
		t.Fatalf("hand back: %+v %v", tabs, err)
	}

	// The agent, given the browser back, sees the field hidden and the greeting without
	// the name.
	l.servers.Close()
	back := l.next(t, "ses_back")
	if out := back.text("browser_navigate", map[string]any{"url": site.url("/profile")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	var profile string
	waitFor(t, "the page fills its field again", func() bool {
		profile = back.text("browser_read", map[string]any{"full": true})
		return strings.Contains(profile, "window-typed") || strings.Contains(profile, "[hidden by omni]")
	})
	if strings.Contains(profile, "window-typed-5521") || !strings.Contains(profile, "[hidden by omni]") {
		t.Fatalf("a field the person filled reached a read:\n%s", profile)
	}
	if out := back.text("browser_navigate", map[string]any{"url": site.url("/home")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	home := back.text("browser_read", map[string]any{"full": true})
	if !strings.Contains(home, "Signed in as") || !strings.Contains(home, "[hidden by omni]") || strings.Contains(home, user) {
		t.Fatalf("the agent's read of the signed-in page:\n%s", home)
	}
	if out := back.text("browser_find", map[string]any{"text": "alice"}); strings.Contains(out, user) {
		t.Fatalf("a find showed what the person typed: %s", out)
	}
	if out := back.text("browser_screenshot", map[string]any{}); !strings.Contains(out, "No screenshot was taken") {
		t.Fatalf("screenshot: %.300s", out)
	}
	for _, b := range []*bench{l.bench, back.bench} {
		b.log.mu.Lock()
		data, _ := json.Marshal(b.log.items)
		b.log.mu.Unlock()
		for _, secret := range []string{user, pass, "window-typed-5521"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s is in a session's log", secret)
			}
		}
	}

	// An address that carries it, as a search form's would, goes without it too. (The
	// call itself is this test's, standing in for a model that guessed it.)
	if out := back.text("browser_navigate", map[string]any{"url": site.url("/home?q=" + user)}); !strings.Contains(out, "Now at") || strings.Contains(out, user) {
		t.Fatalf("navigate with the typed text in the address: %s", out)
	}

	// The sign-ins, by cookie domain only: the daemon groups them into sites.
	raw, err := v.Do(context.Background(), map[string]any{"op": "signins"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sid") || strings.Contains(string(raw), "dark") {
		t.Fatalf("a cookie's name or value left the browser: %s", raw)
	}
	var listed struct {
		Cookies []struct {
			Domain string `json:"domain"`
		} `json:"cookies"`
		OSKeys bool `json:"osKeys"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil || listed.OSKeys {
		t.Fatalf("signins: %s %v", raw, err)
	}
	domains := map[string]bool{}
	for _, c := range listed.Cookies {
		domains[c.Domain] = true
	}
	if !domains["127.0.0.1"] || !domains["localhost"] {
		t.Fatalf("signins: %s", raw)
	}

	// Signing out of one site leaves the other.
	raw, err = v.Do(context.Background(), map[string]any{"op": "signout", "site": "127.0.0.1"})
	var out struct {
		Removed int `json:"removed"`
		Left    int `json:"left"`
	}
	if err != nil || json.Unmarshal(raw, &out) != nil || out.Removed != 1 || out.Left != 0 {
		t.Fatalf("signout: %s %v", raw, err)
	}
	raw, _ = v.Do(context.Background(), map[string]any{"op": "signins"})
	if strings.Contains(string(raw), `"127.0.0.1"`) || !strings.Contains(string(raw), `"localhost"`) {
		t.Fatalf("after signing out of 127.0.0.1: %s", raw)
	}
	if _, err := v.Do(context.Background(), map[string]any{"op": "signout", "site": "*.example"}); err == nil {
		t.Fatal("a site that isn't one was signed out of")
	}
	if out := back.text("browser_navigate", map[string]any{"url": site.url("/home")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	if home := back.text("browser_read", map[string]any{}); !strings.Contains(home, "Signed out") {
		t.Fatalf("still signed in after signing out:\n%s", home)
	}
}
