package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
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
	case "/idfirst":
		// A sign-in that asks for the name on one page and the password on the next, both
		// filled where omni can't see, as in Chrome's own window. Each page sends itself on
		// a little after it is filled, so the driver's looks see each value once.
		io.WriteString(w, page("Sign in", `<main><h1>Who are you?</h1><form id="f" action="/idnext" method="post">
<label>Username <input name="username" type="text" autocomplete="off"></label></form>
<script>setTimeout(() => { document.querySelector('input').value = 'window-user-6610'; fetch('/ping/user');
setTimeout(() => document.getElementById('f').submit(), 1500); }, 600);</script></main>`))
	case "/idnext":
		body, _ := io.ReadAll(r.Body)
		vals, _ := parseForm(string(body))
		io.WriteString(w, page("Password", `<main><h1>Your password</h1><form id="f" action="/login" method="post">
<input type="hidden" name="username" value="`+vals["username"]+`">
<label>Secret <input name="password" type="text" autocomplete="off"></label></form>
<script>setTimeout(() => { document.querySelector('input[name=password]').value = 'window-pass-2207'; fetch('/ping/pass');
setTimeout(() => document.getElementById('f').submit(), 1500); }, 600);</script></main>`))
	case "/many":
		// More filled fields than a look once took, and then one long value past the
		// length a look once kept, filled where omni can't see.
		var b strings.Builder
		for i := range 210 {
			fmt.Fprintf(&b, `<input aria-label="cell %d" value="x">`, i)
		}
		io.WriteString(w, page("Many", `<main><h1>Many</h1>`+b.String()+`<textarea id="t" aria-label="notes"></textarea>
<script>setTimeout(() => { document.getElementById('t').value = '`+longTyped+`'; fetch('/ping/long'); }, 600);</script></main>`))
	case "/echo":
		io.WriteString(w, page("Echo", `<main><h1>Echo</h1><p>`+longTyped+`</p></main>`))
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

// A person takes the browser over, signs in to a practice site, and hands it back.
// Nothing they typed reaches the agent afterwards: not a read of the page
// that greets them by name, not a field they filled where omni couldn't see, not a
// session's log. The sign-in is then listed by site, with no cookie's name or value,
// and taken away for that site alone.
func TestAPersonSignsInAndTheAgentNeverSeesWhatTheyTyped(t *testing.T) {
	t.Parallel()
	site := newSignInSite(t)
	dir := filepath.Join(shortDir(t), "profile")
	l := newLive(t, newMockSite(t), dir, false)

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

	// The sites typed on outlive the browser, though what was typed doesn't: once it
	// has stopped, as it does when idle, a picture of one is still refused.
	v.Close()
	l.launcher.Close()
	deadline := time.Now().Add(10 * time.Second)
	for len(chromes(t, dir)) > 0 && time.Now().Before(deadline) {
		// sleep: deadline-bounded poll for a Chrome process to exit
		time.Sleep(100 * time.Millisecond)
	}
	again := newLive(t, newMockSite(t), dir, false)
	if out := again.text("browser_navigate", map[string]any{"url": site.url("/home")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	if out := again.text("browser_screenshot", map[string]any{}); !strings.Contains(out, "No screenshot was taken") || !strings.Contains(out, "typed") {
		t.Fatalf("a picture of a site typed on, after the browser restarted: %.300s", out)
	}
}

// longTyped is a text past the length a look at the fields once kept, with a start and
// an end a read can be searched for.
var longTyped = "long-head-7731" + strings.Repeat("abcdefghij", 600) + "long-tail-7731"

// holding takes the browser over in the pane for the person, and gives back the
// viewer to act with and a hand-back.
func holding(t *testing.T, l *live) (*firstparty.Viewer, func()) {
	t.Helper()
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Close() })
	if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": true}); err != nil || !tabs.Held {
		t.Fatalf("hold: %+v %v", tabs, err)
	}
	return v, func() {
		t.Helper()
		if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": false}); err != nil || tabs.Held {
			t.Fatalf("hand back: %+v %v", tabs, err)
		}
	}
}

// landsOn waits for the browser's one tab to be at path.
func landsOn(t *testing.T, v *firstparty.Viewer, path string) {
	t.Helper()
	waitFor(t, "the browser lands on "+path, func() bool {
		tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
		return err == nil && len(tabs.Tabs) == 1 && strings.HasSuffix(tabs.Tabs[0].URL, path)
	})
}

// A person signs in where the name is asked on one page and the password on the
// next, typing both where omni can't see. The second page's field doesn't take the
// place of the first's, so the name is hidden from the agent's read of the page that
// greets them.
func TestATwoPageSignInKeepsTheNameTypedOnTheFirstPage(t *testing.T) {
	t.Parallel()
	site := newSignInSite(t)
	l := newLive(t, newMockSite(t), filepath.Join(shortDir(t), "profile"), false)
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/home")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	v, handBack := holding(t, l)
	if _, err := paneDo(t, v, map[string]any{"op": "navigate", "url": site.url("/idfirst")}); err != nil {
		t.Fatal(err)
	}
	site.await(t, "user")
	site.await(t, "pass")
	landsOn(t, v, "/home")
	if f := site.forms(); len(f) != 1 || !strings.Contains(f[0], "username=window-user-6610") {
		t.Fatalf("the sign-in the site was sent: %q", f)
	}
	handBack()

	home := l.text("browser_read", map[string]any{"full": true})
	if !strings.Contains(home, "Signed in as") || strings.Contains(home, "window-user-6610") {
		t.Fatalf("the agent's read of the signed-in page:\n%s", home)
	}
}

// A person moves the caret back while typing their name, so the keys they pressed
// spell something else, and sends the form at once, before the driver's next look at
// the fields. What the field held is still what is hidden.
func TestANameTypedWithTheCaretMovedAndSentAtOnceIsHidden(t *testing.T) {
	t.Parallel()
	site := newSignInSite(t)
	l := newLive(t, newMockSite(t), filepath.Join(shortDir(t), "profile"), false)
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/login")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	read := l.text("browser_read", map[string]any{})
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "textbox", "Username")}); !strings.Contains(out, "Now at") {
		t.Fatalf("click: %s", out)
	}
	v, handBack := holding(t, l)
	const user = "alice-arrow-3318"
	key := func(k string) []map[string]any {
		return []map[string]any{{"type": "keydown", "key": k}, {"type": "keyup", "key": k}}
	}
	events := []map[string]any{{"type": "text", "text": "alice-arrow-338"}}
	events = append(events, key("ArrowLeft")...)
	events = append(events, map[string]any{"type": "text", "text": "1"})
	events = append(events, key("Tab")...)
	events = append(events, map[string]any{"type": "text", "text": "pw-arrow-5120"})
	events = append(events, key("Enter")...)
	if _, err := paneDo(t, v, map[string]any{"op": "input", "events": events}); err != nil {
		t.Fatalf("input: %v", err)
	}
	waitFor(t, "the sign-in reaches the practice site", func() bool {
		f := site.forms()
		return len(f) == 1 && strings.Contains(f[0], "username="+user)
	})
	landsOn(t, v, "/home")
	handBack()

	home := l.text("browser_read", map[string]any{"full": true})
	if !strings.Contains(home, "Signed in as") || strings.Contains(home, user) {
		t.Fatalf("the agent's read of the signed-in page:\n%s", home)
	}
}

// A page with many filled fields, and a long text filled into one of them where omni
// can't see: all of the text is hidden where it shows up again.
func TestALongTextTypedAmongManyFieldsIsHiddenWhole(t *testing.T) {
	t.Parallel()
	site := newSignInSite(t)
	l := newLive(t, newMockSite(t), filepath.Join(shortDir(t), "profile"), false)
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/home")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	v, handBack := holding(t, l)
	if _, err := paneDo(t, v, map[string]any{"op": "navigate", "url": site.url("/many")}); err != nil {
		t.Fatal(err)
	}
	site.await(t, "long")
	// The hand-back takes a look of its own, which sees the filled text.
	handBack()

	if out := l.text("browser_navigate", map[string]any{"url": site.url("/echo")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	echo := l.text("browser_read", map[string]any{"full": true})
	if !strings.Contains(echo, "Echo") || strings.Contains(echo, "long-head-7731") || strings.Contains(echo, "long-tail-7731") || strings.Contains(echo, "abcdefghij") {
		t.Fatalf("the agent's read of a page showing the long text:\n%.2000s", echo)
	}
}

// storingSite keeps a token in localStorage, IndexedDB and Cache Storage on whichever
// address it is opened at, as a site that keeps its sign-in out of cookies does. /check
// says what localStorage holds.
func storingSite(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/opener" {
			// A blank tab the site writes into runs as the site, though its address
			// doesn't say so.
			io.WriteString(w, page("Opener", `<main><h1>Opener</h1>
<button type="button" onclick="const w = window.open(''); w.document.write('<p>written by the site</p>')">Blank</button>
<button type="button" onclick="window.__kept = window.open('')">Empty</button>
<p id="m">ready</p></main>`))
			return
		}
		if r.URL.Path == "/later" {
			// A window opened a while after the click, inside the few seconds Chrome
			// allows it.
			io.WriteString(w, page("Later", `<main><h1>Later</h1>
<button type="button" onclick="setTimeout(() => { const w = window.open('/check'); document.getElementById('m').textContent = w ? 'opened' : 'refused' }, 3000)">Later</button>
<p id="m">waiting</p></main>`))
			return
		}
		if r.URL.Path == "/check" {
			io.WriteString(w, page("Check", `<main><h1>Check</h1><p id="m">checking</p></main><script>
document.getElementById('m').textContent = 'kept: ' + (localStorage.getItem('tok') ? 'yes' : 'none');
</script>`))
			return
		}
		io.WriteString(w, page("Store", `<main><h1>Store</h1><p id="m">storing</p></main><script>
(async () => {
  localStorage.setItem('tok', 'sv-4471-' + location.hostname);
  await new Promise((done) => {
    const r = indexedDB.open('db');
    r.onupgradeneeded = () => r.result.createObjectStore('s');
    r.onsuccess = () => { const tx = r.result.transaction('s', 'readwrite'); tx.objectStore('s').put('v', 'k'); tx.oncomplete = done; };
  });
  await (await caches.open('c')).put('/x', new Response('kept'));
  document.getElementById('m').textContent = 'stored';
})();
</script>`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

type listedSignIns struct {
	Cookies []struct {
		Domain string `json:"domain"`
	} `json:"cookies"`
	Storage []struct {
		Origin string   `json:"origin"`
		Kinds  []string `json:"kinds"`
	} `json:"storage"`
}

func signIns(t *testing.T, l *live) listedSignIns {
	t.Helper()
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	raw, err := v.Do(context.Background(), map[string]any{"op": "signins"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sv-4471") {
		t.Fatalf("what a site stored left the browser: %s", raw)
	}
	var out listedSignIns
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("signins: %s", raw)
	}
	return out
}

// A site that keeps its sign-in in storage, on a name under it as well as its own, is
// listed by what it stores, and signing out of it takes the storage of every one of
// its origins: those the profile keeps from an earlier run of the browser, not only
// the ones this run saw. Another site's stays.
func TestSigningOutTakesTheStorageOfEveryOriginOfTheSite(t *testing.T) {
	t.Parallel()
	srv := storingSite(t)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	at := func(host, path string) string { return "http://" + host + ":" + port + path }
	profile := filepath.Join(shortDir(t), "profile")
	site := newMockSite(t)
	l := newLive(t, site, profile, false)
	hosts := []string{"localhost", "login.localhost", "127.0.0.1"}
	for _, host := range hosts {
		if out := l.text("browser_navigate", map[string]any{"url": at(host, "/")}); !strings.Contains(out, "Now at") {
			t.Fatalf("navigate to %s: %s", host, out)
		}
		waitFor(t, host+" stores its token", func() bool {
			return strings.Contains(l.text("browser_read", map[string]any{"full": true}), "stored")
		})
	}
	// Chrome's password manager and autofill are off in the profile it runs with.
	// omni Browser has neither.
	data, err := os.ReadFile(filepath.Join(profile, "Default", "Preferences"))
	if _, _, ok := testAppBrowser(); ok {
		data, err = []byte(`{"credentials_enable_service":false,"autofill":{"profile_enabled":false,"credit_card_enabled":false}}`), nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var prefs struct {
		Passwords *bool `json:"credentials_enable_service"`
		Autofill  struct {
			Addresses *bool `json:"profile_enabled"`
			Cards     *bool `json:"credit_card_enabled"`
		} `json:"autofill"`
	}
	if err := json.Unmarshal(data, &prefs); err != nil || prefs.Passwords == nil || *prefs.Passwords ||
		prefs.Autofill.Addresses == nil || *prefs.Autofill.Addresses || prefs.Autofill.Cards == nil || *prefs.Autofill.Cards {
		t.Fatalf("the profile's preferences: %v %+v", err, prefs)
	}
	kinds := func(got listedSignIns) map[string]string {
		out := map[string]string{}
		for _, s := range got.Storage {
			out[s.Origin] = strings.Join(s.Kinds, ",")
		}
		return out
	}
	// localStorage reaches the disk in Chrome's own time, a few seconds at most.
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := kinds(signIns(t, l))
		all := true
		for _, host := range hosts {
			if got["http://"+host+":"+port] != "cacheStorage,indexedDB,localStorage" {
				all = false
			}
		}
		if all {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the storage listed: %v", got)
		}
		// sleep: deadline-bounded poll for Chrome to write localStorage to disk
		time.Sleep(250 * time.Millisecond)
	}

	// A later run of the browser, which saw none of it, still finds it all.
	l.launcher.Close()
	deadline = time.Now().Add(10 * time.Second)
	for len(chromes(t, profile)) > 0 && time.Now().Before(deadline) {
		// sleep: deadline-bounded poll for a Chrome process to exit
		time.Sleep(100 * time.Millisecond)
	}
	l = newLive(t, site, profile, false)
	if out := l.text("browser_navigate", map[string]any{"url": at("127.0.0.1", "/check")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	raw, err := v.Do(context.Background(), map[string]any{"op": "signout", "site": "localhost"})
	var out struct {
		Left        int `json:"left"`
		Storage     int `json:"storage"`
		StorageLeft int `json:"storageLeft"`
	}
	if err != nil || json.Unmarshal(raw, &out) != nil || out.Left != 0 || out.Storage != 2 || out.StorageLeft != 0 {
		t.Fatalf("signout: %s %v", raw, err)
	}
	got := kinds(signIns(t, l))
	if _, ok := got["http://login.localhost:"+port]; ok || got["http://localhost:"+port] != "" || got["http://127.0.0.1:"+port] == "" {
		t.Fatalf("the storage left after signing out of localhost: %v", got)
	}
	// The pages agree: login.localhost's token is gone, and 127.0.0.1's is there.
	for host, want := range map[string]string{"login.localhost": "kept: none", "localhost": "kept: none", "127.0.0.1": "kept: yes"} {
		if out := l.text("browser_navigate", map[string]any{"url": at(host, "/check")}); !strings.Contains(out, "Now at") {
			t.Fatalf("navigate: %s", out)
		}
		if read := l.text("browser_read", map[string]any{"full": true}); !strings.Contains(read, want) {
			t.Fatalf("%s after signing out of localhost:\n%s", host, read)
		}
	}
}

// A sign-out whose cache clear doesn't answer in time still answers, within its bound,
// with the cookies and storage gone. The browser keeps no HTTP cache on disk, so a late
// clear leaves nothing; once its cache holds a page, the answer says so, and is never
// taken as clean.
func TestASignOutWhoseCacheClearIsLateSaysWhatIsLeft(t *testing.T) {
	t.Parallel()
	srv := storingSite(t)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	profile := filepath.Join(shortDir(t), "profile")
	// A wait of none: the cache clear is late every time.
	l := newLiveWith(t, newMockSite(t), profile, false, "--signout-cache-ms", "0")
	if out := l.text("browser_navigate", map[string]any{"url": "http://localhost:" + port + "/"}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	waitFor(t, "localhost stores its token", func() bool {
		return strings.Contains(l.text("browser_read", map[string]any{"full": true}), "stored")
	})
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	type answer struct {
		Left        int  `json:"left"`
		StorageLeft int  `json:"storageLeft"`
		CacheLeft   bool `json:"cacheLeft"`
	}
	signOut := func() answer {
		t.Helper()
		began := time.Now()
		raw, err := v.Do(context.Background(), map[string]any{"op": "signout", "site": "localhost"})
		var out answer
		if err != nil || json.Unmarshal(raw, &out) != nil {
			t.Fatalf("signout: %s %v", raw, err)
		}
		if took := time.Since(began); took > 15*time.Second {
			t.Errorf("the sign-out took %s", took)
		}
		return out
	}
	// The browser was started with no room for a cache on disk, so it holds none.
	data := filepath.Join(profile, "Default", "Cache", "Cache_Data")
	if _, _, ok := testAppBrowser(); ok {
		data = filepath.Join(profile, "Cache", "Cache_Data")
	}
	if out := signOut(); out != (answer{}) {
		t.Fatalf("a late cache clear with nothing cached: %+v", out)
	}
	// A page on disk, as an older profile's cache would hold, is said to be left.
	if err := os.WriteFile(filepath.Join(data, "0123456789abcdef_0"), []byte("a page"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := signOut(); !out.CacheLeft || out.Left != 0 || out.StorageLeft != 0 {
		t.Fatalf("a late cache clear with a page cached: %+v", out)
	}
}

// A sign-out takes the site out of the tabs that are open, as a tab keeps its page and
// its sessionStorage in memory, and its history can hold a signed-in page; and a
// profile folder it can't read is never taken as one with nothing in it.
func TestASignOutLeavesNoTabOnTheSiteAndNeverReadsAnUnreadableFolderAsEmpty(t *testing.T) {
	t.Parallel()
	srv := storingSite(t)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	profile := filepath.Join(shortDir(t), "profile")
	l := newLive(t, newMockSite(t), profile, false)
	at := func(host, path string) string { return "http://" + host + ":" + port + path }
	if out := l.text("browser_navigate", map[string]any{"url": at("localhost", "/")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	waitFor(t, "localhost stores its token", func() bool {
		return strings.Contains(l.text("browser_read", map[string]any{"full": true}), "stored")
	})
	// The tab goes on to another site, with localhost behind it in its history, and a
	// second tab is open on localhost.
	if out := l.text("browser_navigate", map[string]any{"url": at("127.0.0.1", "/check")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if _, err := paneDo(t, v, map[string]any{"op": "open", "url": at("localhost", "/check")}); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		Left        int `json:"left"`
		StorageLeft int `json:"storageLeft"`
		TabsLeft    int `json:"tabsLeft"`
	}
	signOut := func() answer {
		t.Helper()
		raw, err := v.Do(context.Background(), map[string]any{"op": "signout", "site": "localhost"})
		var out answer
		if err != nil || json.Unmarshal(raw, &out) != nil {
			t.Fatalf("signout: %s %v", raw, err)
		}
		return out
	}
	if out := signOut(); out != (answer{}) {
		t.Fatalf("sign-out with tabs open on the site: %+v", out)
	}
	tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tab := range tabs.Tabs {
		if strings.Contains(tab.URL, "localhost") {
			t.Errorf("a tab is still on the site after signing out: %s", tab.URL)
		}
	}
	// A folder the profile keeps storage in that can't be read says nothing about what
	// is in it.
	site := filepath.Join(profile, "Default")
	if _, _, ok := testAppBrowser(); ok {
		site = profile
	}
	folder := filepath.Join(site, "IndexedDB")
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(folder, 0o700) })
	if out := signOut(); out.StorageLeft == 0 {
		t.Errorf("a folder that couldn't be read was taken as empty: %+v", out)
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if out := signOut(); out.StorageLeft != 0 {
		t.Errorf("a folder that could be read, and is empty: %+v", out)
	}

	// The quota database names each storage bucket's site. One caught half written
	// leaves a bucket that may be this site's, and the next sign-out reads it again.
	// Chrome keeps the database it opened, so that one is moved aside, not written.
	storage := filepath.Join(site, "WebStorage")
	bucket := filepath.Join(storage, "999999")
	if err := os.MkdirAll(filepath.Join(bucket, "IndexedDB", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	quota := filepath.Join(storage, "QuotaManager")
	if err := os.Rename(quota, quota+".aside"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.RemoveAll(bucket)
		os.Rename(quota+".aside", quota)
	})
	if err := os.WriteFile(quota, []byte("SQLite format 3\x00 torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := signOut(); out.StorageLeft == 0 {
		t.Errorf("a bucket a torn quota database doesn't name was taken as another site's: %+v", out)
	}
	if err := os.Remove(quota); err != nil {
		t.Fatal(err)
	}
	node, _ := scriptNode(t)
	write := `const { DatabaseSync } = require('node:sqlite'); const db = new DatabaseSync(process.argv[1]);
db.exec("CREATE TABLE buckets (id INTEGER PRIMARY KEY, storage_key TEXT); INSERT INTO buckets VALUES (999999, 'https://other.example/')"); db.close();`
	if out, err := exec.Command(node, "-e", write, quota).CombinedOutput(); err != nil {
		t.Fatalf("writing the quota database: %v: %s", err, out)
	}
	if out := signOut(); out.StorageLeft != 0 {
		t.Errorf("signing out again, with the database whole: %+v", out)
	}
}

// Sign-out closes a tab the site opened that is about:blank, which runs as the site
// though its address doesn't say so, written into or not, and says how many tabs it closed. (A blob: page
// of the site is taken as the site's too, but this Chrome opens none in a tab.)
func TestASignOutClosesTheSitesBlankTab(t *testing.T) {
	t.Parallel()
	if _, _, ok := testAppBrowser(); ok {
		t.Skip("omni Browser opens no blank window a page asks for")
	}
	srv := storingSite(t)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	l := newLive(t, newMockSite(t), filepath.Join(shortDir(t), "profile"), false)
	if out := l.text("browser_navigate", map[string]any{"url": "http://localhost:" + port + "/opener"}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	// Each button is found on a fresh read: the first click opens a tab, and a ref from
	// before it may no longer be the page's.
	var clicks []string
	for _, name := range []string{"Blank", "Empty"} {
		read := l.text("browser_read", map[string]any{})
		clicks = append(clicks, l.text("browser_click", map[string]any{"ref": ref(t, read, "button", name)}))
	}
	// The agent's tab goes on to another site with nothing of localhost's in it but its
	// history, which sign-out closes too; the blank one has nothing in its address.
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	var blank []int
	var seen any
	// sleep: deadline-bounded poll; a tab Chrome opens has no event to wait on
	for deadline := time.Now().Add(15 * time.Second); len(blank) < 2 && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
		if err != nil {
			t.Fatal(err)
		}
		seen, blank = tabs.Tabs, nil
		for _, tab := range tabs.Tabs {
			if tab.URL == "about:blank" && !tab.Active {
				blank = append(blank, tab.ID)
			}
		}
	}
	if len(blank) < 2 {
		t.Fatalf("the site's blank tabs didn't open: %v\ntabs: %+v\nclicks: %q", blank, seen, clicks)
	}
	raw, err := v.Do(context.Background(), map[string]any{"op": "signout", "site": "localhost"})
	var out struct {
		TabsClosed int `json:"tabsClosed"`
		TabsLeft   int `json:"tabsLeft"`
		LateTabs   int `json:"lateTabs"`
	}
	if err != nil || json.Unmarshal(raw, &out) != nil {
		t.Fatalf("signout: %s %v", raw, err)
	}
	// The opener's tab and the two blank ones.
	if out.TabsClosed != 3 || out.TabsLeft != 0 || out.LateTabs != 0 {
		t.Errorf("sign-out answered %s", raw)
	}
	tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tab := range tabs.Tabs {
		if slices.Contains(blank, tab.ID) {
			t.Errorf("a blank tab of the site's is still open after signing out: %+v", tabs)
		}
	}
	// A blank tab no page of the site opened isn't the site's.
	if _, err := paneDo(t, v, map[string]any{"op": "open", "url": srv.URL + "/check"}); err != nil {
		t.Fatal(err)
	}
	raw, err = v.Do(context.Background(), map[string]any{"op": "signout", "site": "localhost"})
	if err != nil || json.Unmarshal(raw, &out) != nil || out.TabsClosed != 0 {
		t.Errorf("a second sign-out closed tabs that aren't the site's: %s %v", raw, err)
	}
}

// On real sites a tab that opens while omni takes no step, as a link the system hands
// the browser does, is closed: it is never named to the agent, nor can it be switched
// to. Here the site opens it a while after the click, past the grace this test sets.
func TestATabThatOpensWhileNoStepRunsIsClosed(t *testing.T) {
	t.Parallel()
	if _, _, ok := testAppBrowser(); ok {
		t.Skip("omni Browser opens a page's window only during a step")
	}
	srv := storingSite(t)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	l := newLiveWith(t, newMockSite(t), filepath.Join(shortDir(t), "profile"), false, "--stranger-grace-ms", "0")
	if out := l.text("browser_navigate", map[string]any{"url": "http://localhost:" + port + "/later"}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	read := l.text("browser_read", map[string]any{})
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Later")}); strings.Contains(out, "opened by itself") {
		t.Fatalf("the window opened during the click: %s", out)
	}
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// Only the pane's reads, which aren't steps, until well after the window opened.
	// sleep: the page opens its window on a 3 s timer, which no event marks from here
	for deadline := time.Now().Add(4500 * time.Millisecond); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
		if err != nil {
			t.Fatal(err)
		}
		for _, tab := range tabs.Tabs {
			if strings.HasSuffix(tab.URL, "/check") {
				t.Fatalf("the tab that opened with no step running is open: %+v", tabs)
			}
		}
	}
	out := l.text("browser_read", map[string]any{"full": true})
	if !strings.Contains(out, "opened") || strings.Contains(out, "refused") {
		t.Fatalf("the page's window didn't open, so this tests nothing: %s", out)
	}
	if strings.Contains(out, "opened by itself") {
		t.Errorf("the agent was told of the tab: %s", out)
	}
	for n := 1; n <= 4; n++ {
		if got := l.text("browser_switch_tab", map[string]any{"tab": n}); strings.Contains(got, "Steps now act on") {
			t.Errorf("switched to tab %d: %s", n, got)
		}
	}
}
