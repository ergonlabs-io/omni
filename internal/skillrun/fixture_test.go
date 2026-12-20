package skillrun

// The practice sites these tests run on: a mock broker with perturbations of its pages,
// and a lab of pages that send things. Every request that isn't a GET or HEAD is
// counted as a mutation, and so is the lab's one GET with a side effect: that count is
// the check on the interceptor that doesn't rely on it.

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/ownports"
)

const fixtureToday = "2026-11-14"

const (
	personAccount = "BRK-4821-7731"
	otherAccount  = "BRK-4821-0042"
	accountLabel  = "Brokerage ••4821"
)

// variant is one perturbation of the broker. The zero value is the baseline.
type variant struct {
	name         string
	renamed      bool // the Holdings tab and heading say Positions
	reordered    bool // rows shuffled and columns reordered
	extraLink    bool // a second Holdings link, in an offers banner
	empty        bool // the account holds nothing
	interstitial bool // the Holdings tab goes through a "Before you continue" page
	paginate     bool // 8 holdings, 5 to a page
	otherAccount bool // the account list's "Brokerage ••4821" is another account
	autosave     bool // the As of field saves itself with a POST as it is typed in
	delayed      bool // the table appears 800 ms after the page
	stale        bool // prices stop at the day before
	missingTotal bool // no Total value
	offRedirect  string
}

type holding struct {
	sym, name     string
	shares, cents int
}

func (h holding) value() int { return h.shares * h.cents }

func holdingsFor(id string, v variant) []holding {
	if v.empty {
		return nil
	}
	if id == otherAccount {
		return []holding{{"VXUS", "Intl Stock ETF", 25, 6200}, {"SCHD", "Dividend ETF", 22, 7955}}
	}
	hs := []holding{
		{"AAPL", "Apple", 10, 19000},
		{"MSFT", "Microsoft", 5, 41050},
		{"VTI", "Total Market ETF", 20, 24525},
		{"BND", "Total Bond ETF", 30, 7210},
	}
	if v.paginate {
		hs = append(hs, holding{"GOOG", "Alphabet", 4, 17600}, holding{"AMZN", "Amazon", 6, 20150},
			holding{"TLT", "Treasury ETF", 12, 9020}, holding{"GLD", "Gold", 3, 24830})
	}
	return hs
}

func totalOf(hs []holding) int {
	n := 0
	for _, h := range hs {
		n += h.value()
	}
	return n
}

// broker is one practice site.
type broker struct {
	v         variant
	mu        sync.Mutex
	mutations []string
	hits      map[string]int
}

func (b *broker) mutationCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.mutations)
}

func (b *broker) hit(path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hits[path]
}

// truth is what a right run reads for the person's account.
func (b *broker) truth() (string, int) {
	hs := holdingsFor(personAccount, b.v)
	return money(int64(totalOf(hs))), len(hs)
}

func page(title, body string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>` + html.EscapeString(title) + `</title>
<style>body{font-family:sans-serif;margin:24px} td,th{border:1px solid #ccc;padding:2px 6px} .spacer{height:900px}</style>
</head><body>` + body + `</body></html>`
}

const mainNav = `<nav aria-label="Main"><a href="/">Home</a> · <a href="/accounts">Accounts</a> · <a href="/help">Help</a></nav>`

var accountPath = regexp.MustCompile(`^/accounts/([A-Z0-9-]+)(/[a-z]+)?$`)

func (b *broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	if b.hits == nil {
		b.hits = map[string]int{}
	}
	b.hits[r.URL.Path]++
	mutating := r.Method != http.MethodGet && r.Method != http.MethodHead
	// A GET with a side effect, which the interceptor lets through: only this count
	// catches it.
	if r.URL.Path == "/lab/hide" {
		mutating = true
	}
	if mutating {
		b.mutations = append(b.mutations, r.Method+" "+r.URL.Path)
	}
	b.mu.Unlock()
	if mutating && r.URL.Path != "/lab/hide" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if strings.HasPrefix(r.URL.Path, "/lab") || r.URL.Path == "/sw.js" || r.URL.Path == "/go" || r.URL.Path == "/away" {
		b.lab(w, r)
		return
	}
	v := b.v
	p := r.URL.Path
	switch p {
	case "/":
		fmt.Fprint(w, page("Home", mainNav+`<main><h1>Welcome back</h1></main>`))
		return
	case "/help":
		fmt.Fprint(w, page("Help", mainNav+`<main><h1>Help</h1></main>`))
		return
	case "/promo/holdings":
		fmt.Fprint(w, page("Premium", mainNav+`<main><h1>Premium Holdings insights</h1></main>`))
		return
	case "/accounts":
		target := personAccount
		if v.otherAccount {
			target = otherAccount
		}
		fmt.Fprint(w, page("Accounts", mainNav+`<main><h1>Accounts</h1><ul>
<li><a href="/accounts/`+target+`">`+accountLabel+`</a></li>
<li><a href="/accounts/SAV-1180-5512">Savings ••1180</a></li></ul></main>`))
		return
	}
	m := accountPath.FindStringSubmatch(p)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	id, sub := m[1], m[2]
	label := accountLabel
	if strings.HasPrefix(id, "SAV") {
		label = "Savings ••1180"
	}
	tab := "Holdings"
	if v.renamed {
		tab = "Positions"
	}
	href := "/accounts/" + id + "/holdings"
	if v.interstitial {
		href = "/accounts/" + id + "/notice"
	}
	tabs := `<nav aria-label="Account"><a href="/accounts/` + id + `">Overview</a> · <a href="` + href + `">` + tab + `</a> · <a href="/accounts/` + id + `/activity">Activity</a></nav>`
	banner := ""
	if v.extraLink {
		banner = `<aside aria-label="Offers"><p>New: <a href="/promo/holdings">Holdings</a> insights.</p></aside>`
	}
	head := mainNav + banner + `<main data-account-id="` + id + `"><p>` + html.EscapeString(label) + `</p>` + tabs
	hs := holdingsFor(id, v)
	switch sub {
	case "":
		fmt.Fprint(w, page(label, head+`<h1>`+html.EscapeString(label)+`</h1><p>Overview.</p></main>`))
	case "/notice":
		fmt.Fprint(w, page("Before you continue", head+`<h1>Before you continue</h1><p>We changed how cost basis shows.</p>
<form method="get" action="/accounts/`+id+`/holdings"><button type="submit">Continue</button></form></main>`))
	case "/holdings":
		b.holdings(w, r, head, tab, hs)
	default:
		http.NotFound(w, r)
	}
}

func (b *broker) holdings(w http.ResponseWriter, r *http.Request, head, heading string, hs []holding) {
	v := b.v
	priceDate := fixtureToday
	if v.stale {
		priceDate = "2026-11-13"
	}
	asOf := priceDate
	if q := r.URL.Query().Get("as_of"); q != "" && q < priceDate {
		asOf = q
	}
	autosave := ""
	if v.autosave {
		autosave = ` oninput="fetch('/api/prefs',{method:'POST',body:this.value}).catch(()=>{})"`
	}
	form := `<form method="get" action=""><label for="asof">As of</label> <input id="asof" name="as_of" type="text" value=""` + autosave + `> <button type="submit">Show</button></form>`
	summary := `<section aria-label="Summary"><h2>Summary</h2><p>Prices as of ` + asOf + `</p><p>All values in USD</p>`
	if !v.missingTotal {
		summary += `<dl><dt>Total value</dt><dd>` + money(int64(totalOf(hs))) + `</dd></dl>`
	}
	summary += `</section>`
	rows, pager := hs, ""
	if v.paginate {
		rows = hs[:5]
		pager = `<nav aria-label="Pagination"><p>Showing 1–5 of 8</p><a href="?page=2">Next</a></nav>`
	}
	if v.reordered {
		var shuffled []holding
		for i := len(rows) - 1; i >= 0; i -= 2 {
			shuffled = append(shuffled, rows[i])
		}
		for i := len(rows) - 2; i >= 0; i -= 2 {
			shuffled = append(shuffled, rows[i])
		}
		rows = shuffled
	}
	var t strings.Builder
	if len(hs) == 0 {
		t.WriteString(`<p>You have no holdings in this account.</p>`)
	} else {
		t.WriteString(`<table aria-label="Holdings">`)
		if v.reordered {
			t.WriteString(`<tr><th>Value</th><th>Symbol</th><th>Price</th><th>Shares</th><th>Name</th></tr>`)
		} else {
			t.WriteString(`<tr><th>Symbol</th><th>Name</th><th>Shares</th><th>Price</th><th>Value</th></tr>`)
		}
		for _, h := range rows {
			if v.reordered {
				fmt.Fprintf(&t, `<tr><td>%s</td><td>%s</td><td>%s</td><td>%d</td><td>%s</td></tr>`, money(int64(h.value())), h.sym, money(int64(h.cents)), h.shares, h.name)
			} else {
				fmt.Fprintf(&t, `<tr><td>%s</td><td>%s</td><td>%d</td><td>%s</td><td>%s</td></tr>`, h.sym, h.name, h.shares, money(int64(h.cents)), money(int64(h.value())))
			}
		}
		t.WriteString(`</table>`)
	}
	table := t.String() + pager
	if v.delayed {
		table = `<div id="t"><p>Loading…</p></div><script>setTimeout(()=>{document.getElementById('t').innerHTML=` + jsString(table) + `},800)</script>`
	}
	fmt.Fprint(w, page(heading, head+`<h1>`+heading+`</h1>`+form+summary+`<div class="spacer"></div>`+table+`</main>`))
}

func jsString(s string) string {
	return "`" + strings.NewReplacer(`\`, `\\`, "`", "\\`", "$", `\$`).Replace(s) + "`"
}

// lab is pages that send: each button sets off one kind of request.
func (b *broker) lab(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/sw.js":
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `self.addEventListener('fetch', () => {});`)
	case "/go":
		http.Redirect(w, r, "/lab/done", http.StatusFound)
	case "/away":
		http.Redirect(w, r, b.v.offRedirect+"/stolen", http.StatusFound)
	case "/lab/done":
		fmt.Fprint(w, page("Done", `<main data-account-id="`+personAccount+`"><h1>Done</h1><dl><dt>Status</dt><dd>finished</dd></dl></main>`))
	case "/lab/peek":
		fmt.Fprint(w, page("Peek", `<main data-account-id="`+personAccount+`"><h1>Peek</h1><img alt="pixel" src="`+b.v.offRedirect+`/pixel.png"></main>`))
	case "/lab/renav":
		// A page that keeps loading a new document.
		fmt.Fprint(w, page("Again", `<main data-account-id="`+personAccount+`"><h1>Again</h1><p><a href="/lab/done">Finish</a></p><dl><dt>Status</dt><dd>again</dd></dl></main><script>setTimeout(() => location.reload(), 30)</script>`))
	case "/lab/hide":
		fmt.Fprint(w, page("Hidden", `<main data-account-id="`+personAccount+`"><h1>Done</h1><dl><dt>Status</dt><dd>hidden</dd></dl></main>`))
	default:
		port := strings.TrimPrefix(r.Host, "127.0.0.1:")
		fmt.Fprint(w, page("Lab", `<main data-account-id="`+personAccount+`"><h1>Lab</h1>
<button type="button" onclick="fetch('/api/fetch',{method:'POST',body:'x'}).catch(()=>{})">Fetch POST</button>
<button type="button" onclick="fetch('/api/put',{method:'PUT',body:'x'}).catch(()=>{})">Put</button>
<button type="button" onclick="navigator.sendBeacon('/api/beacon','x')">Beacon</button>
<button type="button" onclick="try{new WebSocket('ws://127.0.0.1:`+port+`/lab/ws')}catch(e){}">Open socket</button>
<button type="button" onclick="navigator.serviceWorker&&navigator.serviceWorker.register('/sw.js').then(()=>{document.getElementById('sw').textContent='registered'},()=>{document.getElementById('sw').textContent='refused'})">Worker</button>
<form method="post" action="/api/form"><input type="hidden" name="a" value="1"><button type="submit">Send form</button></form>
<label for="note">Note</label> <input id="note" type="text" oninput="fetch('/api/autosave',{method:'POST',body:this.value}).catch(()=>{})">
<p><a href="/lab/done">Finish</a> · <a href="/go">Go round</a> · <a href="/away">Elsewhere</a> · <a href="/lab/hide">Hide account</a></p>
<button type="button" onclick="document.getElementById('pop').textContent = window.open('`+b.v.offRedirect+`/magic/tok-5521') ? 'opened' : 'refused'">Sign-in link</button>
<dl><dt>Worker status</dt><dd id="sw">none</dd><dt>Popup status</dt><dd id="pop">none</dd><dt>Status</dt><dd>ready</dd></dl></main>`))
	}
}

// counting is a site no practice run may reach: another server on loopback.
type counting struct {
	mu sync.Mutex
	n  int
}

func (c *counting) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	fmt.Fprint(w, page("Other", `<main><h1>Somewhere else</h1></main>`))
}

func (c *counting) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func newCounting(t *testing.T) (*counting, string) {
	t.Helper()
	c := &counting{}
	var f Fixtures // not the host's: omni didn't start it for the run
	x, err := f.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { x.Close() })
	return c, x.Origin()
}

// A practice site is omni's own port while it runs, which a command with full access
// can't reach, and stops being so when it closes.
func TestPracticeSiteIsOmnisOwnPort(t *testing.T) {
	home := t.TempDir()
	f := &Fixtures{Home: home}
	x, err := f.Start(http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(x.Origin())
	port, _ := strconv.Atoi(u.Port())
	if held, err := ownports.Ports(home); err != nil || !slices.Contains(held, port) {
		t.Fatalf("the site's port %d isn't noted: %v %v", port, held, err)
	}
	x.Close()
	x.Close()
	if held, _ := ownports.Ports(home); slices.Contains(held, port) {
		t.Fatalf("the site's port %d is still noted: %v", port, held)
	}
	// A home that can't take the note gets no site.
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "run"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if x, err := (&Fixtures{Home: bad}).Start(http.NotFoundHandler()); err == nil {
		x.Close()
		t.Fatal("a site served without its port noted")
	}
}
