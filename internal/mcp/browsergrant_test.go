package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestOnlyWholeRunsOfThePersonsWordsAreTheirs(t *testing.T) {
	t.Parallel()
	said := []string{"Fill in a repair request: the zip on my bag broke, at 7 Moss Walk. Name Ari Lane."}
	for text, want := range map[string]bool{
		"the zip on my bag broke":  true,
		"7 Moss Walk":              true,
		"Ari Lane":                 true,
		" Ari Lane ":               false, // the space isn't theirs
		"Ari":                      true,
		"Ar":                       false, // too short to be more than a letter's choice
		"he zip on my bag":         false, // not at a word's edge
		"the zip on my bag brok":   false,
		"Moss Walk. Name Ari Lane": true,
		"secret from a file":       false,
		"":                         false,
	} {
		if got := ownWords(text, said); got != want {
			t.Errorf("ownWords(%q) = %v, want %v", text, got, want)
		}
	}
	// Character by character, nothing is the person's: each run is under the minimum.
	// Space around the person's words is not theirs: it could spell a file out.
	for _, padded := range []string{"Ari Lane ", " Ari Lane", "Ari Lane\t\u00a0\u2003", "Ari Lane\n"} {
		if ownWords(padded, said) {
			t.Errorf("ownWords(%q) took padding as the person's", padded)
		}
	}
	if ownWords("a", said) || ownWords("ip on m", said) {
		t.Error("a short run counted")
	}
	// A run found first inside a word, and again at a word's edge, counts.
	if !ownWords("Walking home", []string{"Moss Walking home and Walking home"}) {
		t.Error("a later occurrence at a word's edge wasn't found")
	}
}

func TestAFrontPageCarriesNothingButItsSite(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{
		"https://museum.example":        true,
		"https://museum.example/":       true,
		"https://museum.example/?":      false,
		"https://museum.example/?q=1":   false,
		"https://museum.example/#x":     false,
		"https://museum.example/hours":  false,
		"https://user@museum.example/":  false,
		"https://museum.example:8443/":  true,
		"https://a.b.c.museum.example/": true,
		"javascript:alert(1)":           false,
	} {
		if got := frontPage(raw); got != want {
			t.Errorf("frontPage(%q) = %v", raw, got)
		}
	}
	if shortHost("https://" + strings.Repeat("a", 30) + ".evil.example") {
		t.Error("a long label was short")
	}
	if !shortHost("https://www.portlandartmuseum.org") {
		t.Error("an ordinary host wasn't short")
	}
}

// The browser and the daemon hold the same names for a notice's close button, and
// the tools offered to the model are the browser's, by name and by arguments.
func TestTheBrowserAndTheDaemonAgree(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile(filepath.Join("firstparty", "driver", "server", "browser.js"))
	if err != nil {
		t.Fatal(err)
	}
	js := string(src)
	m := regexp.MustCompile(`const DISMISS = \[([^\]]*)\]`).FindStringSubmatch(js)
	if m == nil {
		t.Fatal("no DISMISS in browser.js")
	}
	var names []string
	for _, q := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(m[1], -1) {
		names = append(names, q[1])
	}
	if !slices.Equal(names, dismissNames) {
		t.Errorf("browser %q, daemon %q", names, dismissNames)
	}
	tools := js[strings.Index(js, "const TOOLS = ["):strings.Index(js, "// PRACTICE_TOOLS")]
	var offered []string
	for _, n := range regexp.MustCompile(`name: '(browser_[a-z_]+)'`).FindAllStringSubmatch(tools, -1) {
		offered = append(offered, n[1])
	}
	var ours []string
	for _, s := range browserSpecs {
		ours = append(ours, s.name)
		var schema struct {
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal([]byte(s.schema), &schema); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		start := strings.Index(tools, "name: '"+s.name+"'")
		if start < 0 {
			continue
		}
		def := tools[start:]
		if end := strings.Index(def[1:], "name: 'browser_"); end > 0 {
			def = def[:end]
		}
		for p := range schema.Properties {
			if !strings.Contains(def, p+":") {
				t.Errorf("%s offers %s, which the browser doesn't take", s.name, p)
			}
		}
	}
	slices.Sort(offered)
	slices.Sort(ours)
	if !slices.Equal(offered, ours) {
		t.Errorf("the browser has %q, the model is offered %q", offered, ours)
	}
}

// asked is how many questions a step put to the person.
func (l *live) asked(tool string, args any) (int, string) {
	l.t.Helper()
	before := l.gate.count()
	out := l.text(tool, args)
	return l.gate.count() - before, out
}

func TestAYesToASiteCoversItsOwnWordsAndLinks(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string { return []string{"Look up the opening hours, then check the other site too."} }
	l.text("browser_navigate", map[string]any{"url": site.url("/banner")})
	l.text("browser_read", map[string]any{})
	if !l.servers.opts.Tainted() {
		t.Fatal("reading didn't taint")
	}
	// Having gone there before anything was read grants nothing. An address the
	// question would cut is asked in its own words, and grants nothing.
	l.gate.answer = event.RejectOnce
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.url("/zq?plan=1")}); n != 1 {
		t.Fatal("a site gone to while clean was taken as granted")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != "" {
		t.Fatalf("an address with a query offered the site: %+v", c)
	}
	// One the model wrote, shown whole, asks the site, and says what it may carry.
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.url("/zq/plan")}); n != 1 {
		t.Fatal("a written address on a new site didn't ask")
	}
	if req := l.gate.last(); req.Subject.Consequence == nil || req.Subject.Consequence.Grants != event.GrantSite || !strings.Contains(req.Title, "can't be taken back") {
		t.Fatalf("a written address's site question: %q %+v", req.Title, req.Subject.Consequence)
	}
	l.gate.answer = event.AllowOnce
	// A step a grant would cover asks about the site, once, as a site for the task,
	// with the address quoted.
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.url("/")}); n != 1 {
		t.Fatal("the front page of a site not yet granted didn't ask")
	}
	req := l.gate.last()
	if c := req.Subject.Consequence; c == nil || c.Grants != event.GrantSite || !strings.Contains(req.Title, "for this task") || len(c.Values) == 0 || !strings.Contains(c.Values[0].Value, site.url("/")) {
		t.Fatalf("the site's question: %q %+v", req.Title, c)
	}
	if n, out := l.asked("browser_navigate", map[string]any{"url": site.url("/")}); n != 0 {
		t.Fatalf("its front page asked after a yes: %s", out)
	}
	if a := l.lastAction(); a.Flow != event.FlowNone || l.lastQuery().Grant != policy.GrantSite {
		t.Errorf("front page judged %+v, grant %q", a, l.lastQuery().Grant)
	}
	l.text("browser_read", map[string]any{})
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.url("/catalog")}); n != 0 {
		t.Fatal("an offered link asked")
	}
	// An address in the site's own words, or the person's, goes too.
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.url("/orders/opening-hours")}); n != 0 {
		t.Fatal("an address of the site's and the person's words asked")
	}
	// Any other address the model wrote there asks as it always did, and offers nothing.
	l.gate.answer = event.RejectOnce
	for _, u := range []string{"/catalog?q=secret", "/catalog/sk-planted"} {
		if n, _ := l.asked("browser_navigate", map[string]any{"url": site.url(u)}); n != 1 {
			t.Fatalf("%s didn't ask", u)
		}
		if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != "" {
			t.Errorf("%s offered a grant: %+v", u, c)
		}
	}
	// Another site, gone to from this one's page, is asked about on its own: the page
	// may have chosen it, so the question offers nothing.
	l.gate.answer = event.AllowOnce
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.other.URL + "/"}); n != 1 {
		t.Fatal("a new site didn't ask")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != "" {
		t.Fatalf("leaving the site's page offered the other: %+v", c)
	}
	// On it, the site is asked about as a site for the task, and a no grants nothing.
	l.gate.answer = event.RejectOnce
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.other.URL + "/"}); n != 1 {
		t.Fatal("the other site's own step didn't ask")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != event.GrantSite {
		t.Fatalf("the other site's question: %+v", c)
	}
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.other.URL + "/"}); n != 1 {
		t.Fatal("a no granted the site")
	}
	l.gate.answer = event.AllowOnce
	l.asked("browser_navigate", map[string]any{"url": site.other.URL + "/"})
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.other.URL + "/"}); n != 0 {
		t.Fatal("a yes didn't cover the site's front page")
	}
	// With the other site read too, the first site's links still go: a job that reads
	// three sites mustn't ask at each.
	l.text("browser_read", map[string]any{})
	l.text("browser_navigate", map[string]any{"url": site.url("/")})
	l.text("browser_read", map[string]any{})
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.url("/catalog")}); n != 0 {
		t.Fatal("an offered link asked after another site was read")
	}
	// With a file among what marked the session, they ask again.
	l.servers.opts.TaintedBy = func() []event.TaintKind { return []event.TaintKind{event.TaintPage, event.TaintFile} }
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.url("/orders")}); n != 1 {
		t.Fatal("an offered link didn't ask after a file was read")
	}
	if hits := site.hits(); len(hits) != 0 {
		t.Errorf("posted: %v", hits)
	}
}

// A form filled from the person's own words takes one question, the site's: its
// fields, boxes and options go after it. A send asks, whatever it is called, and so
// does a box once other text was typed.
func TestAFormOfThePersonsWordsTakesOneQuestion(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string {
		return []string{"Fill in the pizza form: name Test Person, a medium with mushroom, thick crust, at 19:30. Don't submit it."}
	}
	l.text("browser_navigate", map[string]any{"url": site.url("/pizza")})
	read := l.text("browser_read", map[string]any{})
	if !l.servers.opts.Tainted() {
		t.Fatal("reading didn't taint")
	}
	// The tabs, before anything is typed, are the site's question, then go.
	if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Menu")}); n != 1 {
		t.Fatal("a tab on a new site didn't ask the site")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != event.GrantSite {
		t.Fatalf("the tab's question: %+v", c)
	}
	if n, out := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Delivery")}); n != 0 {
		t.Fatalf("a tab asked on a granted site: %s", out)
	}
	steps := []struct {
		tool string
		args map[string]any
	}{
		{"browser_type", map[string]any{"ref": ref(t, read, "Name"), "text": "Test Person"}},
		{"browser_type", map[string]any{"ref": ref(t, read, "Time"), "text": "19:30"}},
		{"browser_click", map[string]any{"ref": ref(t, read, "Medium")}},
		{"browser_check", map[string]any{"ref": ref(t, read, "Mushroom"), "on": true}},
		{"browser_select", map[string]any{"ref": ref(t, read, "Crust"), "option": "Thick"}},
	}
	for _, st := range steps {
		if n, out := l.asked(st.tool, st.args); n != 0 {
			t.Fatalf("%s %v asked: %s", st.tool, st.args, out)
		}
	}
	if a := l.lastAction(); a.Class != event.ClassPress || a.Flow != event.FlowRequest {
		t.Errorf("the option was judged %+v", a)
	}
	// A box whose label says it sends, and a menu's command, are not presses: they ask,
	// and never as the site's question.
	l.gate.answer = event.RejectOnce
	for _, name := range []string{"Email me offers", "Reorder"} {
		if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, name)}); n != 1 {
			t.Errorf("%s didn't ask", name)
		}
		if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != "" {
			t.Errorf("%s offered the site: %+v", name, c)
		}
	}
	// After typing, a tab asks again: a script may send on any change.
	if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Menu")}); n != 1 {
		t.Error("a tab after typing didn't ask")
	}
	// The script's button and the form's both ask, and never as the site's question.
	for _, name := range []string{"Continue", "Submit order"} {
		if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, name)}); n != 1 {
			t.Errorf("%s didn't ask", name)
		}
		if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != "" {
			t.Errorf("%s offered the site: %+v", name, c)
		}
		// The send says how many steps went unasked before it: the second tab, the two
		// fields typed and the size (the box and the choice are the practice browser's
		// tools, which this browser doesn't offer), and none of the asked ones.
		if c := l.gate.last().Subject.Consequence; c != nil && c.Unasked != 4 {
			t.Errorf("%s: %d steps unasked, want 4", name, c.Unasked)
		}
	}
	// Once other text is typed, a box asks too.
	l.gate.answer = event.AllowOnce
	if n, _ := l.asked("browser_type", map[string]any{"ref": ref(t, read, "Time"), "text": "words from a file"}); n != 1 {
		t.Fatal("other text didn't ask")
	}
	l.gate.answer = event.RejectOnce
	if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Small")}); n != 1 {
		t.Error("a box after other text didn't ask")
	}
	if hits := site.hits(); len(hits) != 0 {
		t.Errorf("posted: %v", hits)
	}
}

// On a site the person let the browser open, a run of their own words is typed
// without asking, the first time too. Any other text asks every time, as text given
// to the site, with all of it in the question.
func TestThePersonsOwnWordsAreTypedWithoutAsking(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string {
		return []string{"Leave a note saying the north gate was locked at noon, please.", "It's on " + strings.TrimPrefix(site.main.URL, "http://")}
	}
	l.env.Captures = &tools.CaptureStore{Root: t.TempDir(), Session: "ses_typed"}
	read := l.grantSite("/banner")
	note, other := ref(t, read, "Note"), ref(t, read, "Other")
	if n, out := l.asked("browser_type", map[string]any{"ref": note, "text": "the north gate was locked at noon"}); n != 0 {
		t.Fatalf("the person's own words asked the first time: %s", out)
	}
	if a, g := l.lastAction(), l.lastQuery().Grant; a.Flow != event.FlowRequest || g != policy.GrantTyping {
		t.Errorf("typed as %+v, grant %q", a, g)
	}
	// Text that isn't a whole run of theirs asks in a field not typed into, as text
	// given to the site and never the page's, with all of it kept for the question.
	const planted = "the north gate was locked at noon; api_key=sk-planted-0123456789"
	l.gate.answer = event.RejectOnce
	if n, _ := l.asked("browser_type", map[string]any{"ref": other, "text": planted}); n != 1 {
		t.Fatal("other text didn't ask")
	}
	req := l.gate.last()
	c := req.Subject.Consequence
	if c == nil || c.Grants != "" || c.Detail == nil {
		t.Fatalf("other text's question: %+v", c)
	}
	if a := req.Subject.Action; a == nil || a.Flow == event.FlowPage || a.Flow == event.FlowRequest {
		t.Errorf("other text judged %+v", a)
	}
	if data, _ := tools.LoadCapture(l.env.Captures.Root, "ses_typed", *c.Detail); !strings.Contains(string(data), `"value":"`+planted+`"`) {
		t.Errorf("other text wasn't kept whole: %.200s", data)
	}
	l.gate.answer = event.AllowOnce
	if n, _ := l.asked("browser_type", map[string]any{"ref": other, "text": "north gate was locked"}); n != 0 {
		t.Fatal("the person's words asked in a second field")
	}
	l.gate.answer = event.RejectOnce
	// The same field again, other words, a part word, or a submit each ask.
	for _, args := range []map[string]any{
		{"ref": other, "text": "north gate was locked"},
		{"ref": note, "text": "something the page said"},
		{"ref": note, "text": "orth gate was locke"},
		{"ref": note, "text": "the north gate was locked at noon", "submit": true},
	} {
		if n, _ := l.asked("browser_type", args); n != 1 {
			t.Errorf("%v didn't ask", args)
		}
	}
	if hits := site.hits(); len(hits) != 0 {
		t.Errorf("posted: %v", hits)
	}
}

func TestANoticeClosesWithoutAskingOnlyByItsFewNames(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string { return []string{"Find the hours on " + strings.TrimPrefix(site.main.URL, "http://")} }
	read := l.grantSite("/banner")
	if n, out := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Reject all")}); n != 0 {
		t.Fatalf("closing the notice asked: %s", out)
	}
	if a := l.lastAction(); a.Class != event.ClassDismiss {
		t.Errorf("judged %+v", a)
	}
	read = l.text("browser_read", map[string]any{})
	if strings.Contains(read, "Reject all") {
		t.Error("the notice is still there")
	}
	l.gate.answer = event.RejectOnce
	if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Send")}); n != 1 {
		t.Error("a form's button didn't ask")
	}
	// A page with many buttons by those names gets no such pass.
	l.gate.answer = event.AllowOnce
	l.text("browser_navigate", map[string]any{"url": site.url("/closes")})
	read = l.text("browser_read", map[string]any{})
	l.gate.answer = event.RejectOnce
	if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Close")}); n != 1 {
		t.Error("one of three Close buttons didn't ask")
	}
	// Nor one whose read showed few, where the page as the click lands shows many.
	l.gate.answer = event.AllowOnce
	l.text("browser_navigate", map[string]any{"url": site.url("/closes-hidden")})
	// On a loaded machine a ref can take longer to find than the click waits, and the
	// click says to read again. That is no answer here, so it reads again and retries.
	var out string
	for range 3 {
		read = l.text("browser_read", map[string]any{})
		if strings.Count(read, `"Close"`) != 1 {
			t.Fatalf("the read showed the hidden buttons:\n%s", read)
		}
		if out = l.text("browser_click", map[string]any{"ref": ref(t, read, "Close")}); !strings.Contains(out, "isn't on the page any more") {
			break
		}
	}
	if !strings.Contains(out, "wasn't taken") {
		t.Errorf("a Close among three the page shows went unasked: %s", out)
	}
}

// grantSite has the person say yes to the mock site, after reading its front page,
// and reads path there.
func (l *live) grantSite(path string) string {
	l.t.Helper()
	l.text("browser_navigate", map[string]any{"url": l.site.url("/")})
	l.text("browser_read", map[string]any{})
	if n, _ := l.asked("browser_navigate", map[string]any{"url": l.site.url("/")}); n != 1 {
		l.t.Fatal("the site wasn't asked about")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != event.GrantSite {
		l.t.Fatalf("the site's question offered %+v", c)
	}
	l.text("browser_navigate", map[string]any{"url": l.site.url(path)})
	return l.text("browser_read", map[string]any{})
}

// lastQuery is the policy's last question.
func (l *live) lastQuery() policy.Query {
	l.t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.queries) == 0 {
		l.t.Fatal("no step was judged")
	}
	return l.queries[len(l.queries)-1]
}

// On a site the person let the browser use, a menu button or an accordion only opens
// what it controls, and goes unasked while nothing has been typed there. One asked is
// asked as what it is, with what the page calls it, never only a ref; and one a notice
// covers is refused before anyone is asked, not after their yes.
func TestMenusAndAccordionsOnAGrantedSiteAreClicks(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string { return []string{"Find the nearest station to the museum."} }
	read := l.grantSite("/museum")
	for _, name := range []string{"Main menu", "By Underground"} {
		if n, out := l.asked("browser_click", map[string]any{"ref": ref(t, read, name)}); n != 0 {
			t.Fatalf("%s asked on a granted site: %s", name, out)
		}
		if a := l.lastAction(); a.Class != event.ClassPress || a.Flow != event.FlowNone {
			t.Errorf("%s judged %+v", name, a)
		}
	}
	if read = l.text("browser_read", map[string]any{}); !strings.Contains(read, `button "By Underground" [expanded]`) || !strings.Contains(read, "Plan your visit") {
		t.Fatalf("the menu and the accordion didn't open:\n%s", read)
	}
	// A disclosure named for adding to a bag, or inside a form, asks: as a click, with
	// the page's name for it, and never as the site's question.
	l.gate.answer = event.RejectOnce
	for _, name := range []string{"Add to bag", "More options"} {
		if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, name)}); n != 1 {
			t.Fatalf("%s didn't ask", name)
		}
		c := l.gate.last().Subject.Consequence
		if c == nil || c.Grants != "" || strings.HasPrefix(c.Summary, "Type into") {
			t.Fatalf("%s was asked as %+v", name, c)
		}
		if !slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool {
			return v.Label == event.ValueControl && strings.Contains(v.Value, `"`+name+`"`)
		}) {
			t.Errorf("%s's question doesn't say what the page calls it: %+v", name, c.Values)
		}
	}
	// Once other text is typed on the site, an accordion asks, as a click that may
	// send it, and shows what was typed.
	l.gate.answer = event.AllowOnce
	if n, _ := l.asked("browser_type", map[string]any{"ref": ref(t, read, "Search"), "text": "words from a page"}); n != 1 {
		t.Fatal("other text didn't ask")
	}
	l.gate.answer = event.RejectOnce
	if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, "By Underground")}); n != 1 {
		t.Fatal("an accordion after other typing didn't ask")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || !slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool { return v.Label == event.ValueTypedBefore }) {
		t.Errorf("the accordion's question doesn't show what was typed: %+v", c)
	}
	// Covered by a notice: refused before asking, then fine once it is closed.
	l.gate.answer = event.AllowOnce
	l.text("browser_navigate", map[string]any{"url": site.url("/covered")})
	read = l.text("browser_read", map[string]any{})
	n, out := l.asked("browser_click", map[string]any{"ref": ref(t, read, "By Underground")})
	if n != 0 || !strings.Contains(out, "covered by something else on the page") {
		t.Fatalf("a covered accordion: %d asks, %s", n, out)
	}
	l.text("browser_click", map[string]any{"ref": ref(t, read, "Reject all")})
	read = l.text("browser_read", map[string]any{})
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "By Underground")}); strings.Contains(out, "covered by") {
		t.Fatalf("still covered after the notice closed: %s", out)
	}
	if hits := site.hits(); len(hits) != 0 {
		t.Errorf("posted: %v", hits)
	}
}

// A press is what it is when it runs, not only when it was asked about: a section's
// button renamed for adding to a bag while the person is asked is refused.
func TestAPressThatChangesWhileAskedIsRefused(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string { return []string{"Find the opening times."} }
	read := l.grantSite("/swap-press")
	// Other text typed on the site, so the button is asked about.
	l.text("browser_type", map[string]any{"ref": ref(t, read, "Search"), "text": "words from a page"})
	l.gate.before = func(event.ApprovalRequest) {
		site.flip.Store(true)
		site.await(t, "pressflip")
	}
	n, out := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Opening times")})
	l.gate.before = nil
	if n != 1 || !strings.Contains(out, "element changed after this step was approved") {
		t.Fatalf("%d asks: %s", n, out)
	}
}

// A frame of another site is that site's page: a press in it is judged as that site's,
// named with the page around it, and never goes unasked on the page's grant. A
// srcdoc frame has no site of its own, and is the page's.
func TestAPressInAnotherSitesFrameIsThatSitesAndAsks(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string { return []string{"Find the hours on " + strings.TrimPrefix(site.main.URL, "http://")} }
	read := l.grantSite("/hidden")
	l.gate.answer = event.RejectOnce
	if n, out := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Cross frame button")}); n != 1 {
		t.Fatalf("a press in another site's frame went unasked on the page's grant: %s", out)
	}
	asked := l.gate.last()
	if a := asked.Subject.Action; a == nil || a.Origin != site.other.URL {
		t.Errorf("asked as %+v, want the frame's site %s", a, site.other.URL)
	}
	c := asked.Subject.Consequence
	if c == nil || c.Site != site.other.URL || c.Inside != site.main.URL || c.Grants != "" {
		t.Fatalf("asked with %+v", c)
	}
	if !strings.Contains(asked.Title, "inside a page of “"+site.main.URL+"”") {
		t.Errorf("the question doesn't name the page: %s", asked.Title)
	}
	read = l.text("browser_read", map[string]any{})
	if n, _ := l.asked("browser_click", map[string]any{"ref": ref(t, read, "Frame button")}); n != 1 {
		t.Fatal("a button in the srcdoc frame wasn't asked about as a submit")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || c.Site != site.main.URL || c.Inside != "" {
		t.Errorf("the srcdoc frame asked as %+v", c)
	}
}

// A frame of another site that leaves for an address that names no site stays that
// site's, or can't be told and isn't pressed: a blob is of the site that made it, and
// data or about:blank say nothing. A page of the granted site, framed by another site,
// is that site's choice, and rides no grant either.
func TestAFrameThatHidesItsSiteRidesNoGrant(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string { return []string{"Find the hours on " + strings.TrimPrefix(site.main.URL, "http://")} }
	l.grantSite("/hidden")
	l.text("browser_navigate", map[string]any{"url": site.url("/moved-frames")})
	// The frames move and one is written into after it loads, which on a loaded
	// machine takes longer than a fixed number of reads.
	var read string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		read = l.text("browser_read", map[string]any{})
		if strings.Contains(read, "Blob button") && strings.Contains(read, "Data button") && strings.Contains(read, "Blank button") && strings.Contains(read, "Own page button") {
			break
		}
	}
	l.gate.answer = event.RejectOnce
	for _, name := range []string{"Blob button", "Own page button"} {
		if n, out := l.asked("browser_click", map[string]any{"ref": ref(t, read, name)}); n != 1 {
			t.Fatalf("%s went unasked on the page's grant: %s", name, out)
		}
		if c := l.gate.last().Subject.Consequence; c == nil || c.Site != site.other.URL || c.Inside != site.main.URL || c.Grants != "" {
			t.Errorf("%s asked with %+v", name, c)
		}
		read = l.text("browser_read", map[string]any{})
	}
	for _, name := range []string{"Data button", "Blank button"} {
		if n, out := l.asked("browser_click", map[string]any{"ref": ref(t, read, name)}); n != 0 || !strings.Contains(out, "couldn't tell which site") {
			t.Errorf("%s: asked %d, %s", name, n, out)
		}
		read = l.text("browser_read", map[string]any{})
	}
}

// Leaving a page of one site for another's front page, or for an address the page
// shows, is asked on its own and never offers the other site: the page chose it. The
// site's own next step offers it.
func TestLeavingASitesPageNeverOffersTheNextSite(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Said = func() []string { return []string{"Find the hours"} }
	l.grantSite("/hidden")
	l.gate.answer = event.AllowOnce
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.other.URL + "/"}); n != 1 {
		t.Fatal("another site's front page went unasked")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != "" {
		t.Fatalf("leaving the page offered %+v", c)
	}
	// On that site now, its own front page is the question the site is asked by.
	l.text("browser_read", map[string]any{})
	if n, _ := l.asked("browser_navigate", map[string]any{"url": site.other.URL + "/"}); n != 1 {
		t.Fatal("the site's own step wasn't asked")
	}
	if c := l.gate.last().Subject.Consequence; c == nil || c.Grants != event.GrantSite {
		t.Errorf("the site's own step offered %+v", c)
	}
}

// A rich-text editor in a frame with no address of its own can't be told apart from
// another site's frame that went to about:blank, so a step in it is refused: fail
// closed, measured here so a change to it is seen.
func TestAnEditorInABlankFrameIsRefused(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/editor")})
	var read string
	for range 50 {
		if read = l.text("browser_read", map[string]any{}); strings.Contains(read, "Message body") {
			break
		}
	}
	if !strings.Contains(read, "Message body") {
		t.Fatalf("the editor isn't read:\n%s", read)
	}
	n, out := l.asked("browser_type", map[string]any{"ref": ref(t, read, "Message body"), "text": "hello"})
	if n != 0 || !strings.Contains(out, "couldn't tell which site") {
		t.Errorf("asked %d: %s", n, out)
	}
}
