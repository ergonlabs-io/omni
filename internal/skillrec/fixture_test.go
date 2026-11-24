package skillrec

// The practice sites these tests record on. Every request that isn't a GET or HEAD is
// counted as a mutation: that count is the check on the interceptor in record mode,
// which must let every one through.

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	accountID    = "BRK-4821-7731"
	accountLabel = "Brokerage ••4821"
	otherID      = "IRA-5512-0042"
	otherLabel   = "Retirement ••5512"
	// siblingBalance is shown only in the other account's row, which no step touches.
	siblingBalance = "98,765.43"
	ownBalance     = "12,345.67"
)

// broker is TEACH-00a's mock broker, as its imperfect trace went through it: a promo
// page, the account list, an account with Holdings and Activity tabs, and holdings with
// an As of form, a summary, a table that comes late, and a field that saves itself.
type broker struct {
	mu        sync.Mutex
	mutations int
	bodies    []string
	// twin is a second account shown by the same masked label.
	twin bool
}

func (b *broker) page(w http.ResponseWriter, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title><style>body{font:16px sans-serif;margin:16px} td,th{padding:4px 12px}</style></head><body>
<header><p>Practice Broker</p></header>%s</body></html>`, title, body)
}

func (b *broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		data, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		b.mu.Lock()
		b.mutations++
		b.bodies = append(b.bodies, string(data))
		b.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p := r.URL.Path
	label := func(id string) string {
		if id == otherID {
			if b.twin {
				return accountLabel
			}
			return otherLabel
		}
		return accountLabel
	}
	nav := func(id string) string {
		return fmt.Sprintf(`<nav aria-label="Account"><a href="/accounts/%s/holdings">Holdings</a> | <a href="/accounts/%s/activity">Activity</a></nav>`, id, id)
	}
	switch {
	case p == "/promo/holdings":
		b.page(w, "Your holdings", `<main><h1>Your holdings, at a glance</h1><p>Everything in one place.</p><p><a href="/accounts">See your accounts</a></p></main>`)
	case p == "/accounts":
		b.page(w, "Accounts", fmt.Sprintf(`<main><h1>Accounts</h1>
<table aria-label="Accounts"><thead><tr><th>Account</th><th>Balance</th></tr></thead><tbody>
<tr><td><a href="/accounts/%s">%s</a></td><td>$%s</td></tr>
<tr><td><a href="/accounts/%s">%s</a></td><td>$%s</td></tr>
</tbody></table></main>`, accountID, accountLabel, ownBalance, otherID, label(otherID), siblingBalance))
	case strings.HasPrefix(p, "/accounts/"):
		parts := strings.Split(strings.TrimPrefix(p, "/accounts/"), "/")
		id := parts[0]
		switch {
		case len(parts) == 1:
			b.page(w, label(id), fmt.Sprintf(`<main><h1>%s</h1>%s<p>Choose a tab.</p></main>`, label(id), nav(id)))
		case parts[1] == "activity":
			b.page(w, "Activity", fmt.Sprintf(`<main><h1>Activity</h1>%s<p>Nothing new.</p></main>`, nav(id)))
		case parts[1] == "holdings":
			asOf := r.URL.Query().Get("as_of")
			if asOf == "" {
				asOf = "2026-11-14"
			}
			b.page(w, "Holdings", fmt.Sprintf(`<main><h1>Holdings</h1>%s
<form method="get" action="/accounts/%s/holdings"><label>As of <input name="as_of" value=""></label> <button>Show</button></form>
<section aria-label="Summary"><p>Prices as of %s</p><p>All values in USD</p><dl><dt>Total value</dt><dd>$%s</dd></dl></section>
<div id="late"></div>
<script>setTimeout(function(){document.getElementById('late').innerHTML='<table aria-label="Holdings"><thead><tr><th>Symbol</th><th>Value</th></tr></thead><tbody><tr><td>AAPL</td><td>$1,900.00</td></tr></tbody></table>'},800)</script>
<div style="height:1400px"></div>
<p><label>Nickname <input id="nick" name="nickname"></label></p>
<script>var t;document.getElementById('nick').addEventListener('input',function(){clearTimeout(t);t=setTimeout(function(){fetch('/accounts/%s/nickname',{method:'POST',body:document.getElementById('nick').value})},100)})</script>
</main>`, nav(id), id, asOf, ownBalance, id))
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func (b *broker) mutationCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mutations
}

const (
	plantedEmail    = "pat.planted@example.com"
	plantedPassword = "Hunter2-PLANTED-pw"
	plantedOTP      = "493817"
	plantedUser     = "pat-planted-user"
	// plantedAccount is shown only in a row no step touches, in every way a page can
	// draw it.
	plantedAccount = "4111 2222 3333 4444"
)

// signin is a mock sign-in, identifier first: an email page with no password field,
// then a password page, then six one-character code boxes with no label, then home.
type signin struct {
	broker
	// digits counts the code boxes the page has taken a digit into and moved on from.
	digits atomic.Int64
}

func (s *signin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
		s.mu.Lock()
		s.mutations++
		s.mu.Unlock()
		next := map[string]string{"/signin/password": "/signin/code", "/signin/code": "/home"}[r.URL.Path]
		if next == "" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	switch r.URL.Path {
	case "/signin/digit":
		s.digits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	case "/signin":
		s.page(w, "Sign in", `<main><h1>Sign in</h1><form method="get" action="/signin/password"><label>Email <input type="email" name="email"></label> <button>Continue</button></form></main>`)
	case "/signin/password":
		s.page(w, "Sign in", `<main><h1>Enter your password</h1><form method="post" action="/signin/password"><label>Password <input type="password" name="pw"></label> <button>Sign in</button></form></main>`)
	case "/signin/code":
		boxes := strings.Repeat(`<input maxlength="1" inputmode="numeric" style="width:2em">`, 6)
		s.page(w, "Check", `<main><h1>Check your phone</h1><form method="post" action="/signin/code"><div class="code">`+boxes+`</div> <button>Verify</button></form>
<script>document.querySelectorAll('.code input').forEach(function(b){b.addEventListener('input',function(){if(b.value&&b.nextElementSibling)b.nextElementSibling.focus();if(b.value)fetch('/signin/digit')})})</script></main>`)
	case "/stepup":
		// Two fields, so no identifier-first page; a password field appears on the same
		// page after Next.
		s.page(w, "Workspace", `<main><h1>Open your workspace</h1><p><label>Workspace <input name="ws"></label></p><p><label>Username <input name="user"></label></p>
<p><button type="button" id="next">Next</button></p><div id="pw"></div>
<script>document.getElementById('next').addEventListener('click',function(){document.getElementById('pw').innerHTML='<label>Password <input type="password" name="pw"></label>'})</script></main>`)
	case "/home":
		s.page(w, "Home", `<main><h1>Welcome back</h1><p><a href="/statements">Statements</a></p></main>`)
	case "/statements":
		s.page(w, "Statements", `<main><h1>Statements</h1></main>`)
	default:
		http.NotFound(w, r)
	}
}

// payees is a table whose first row has a button with only a picture in it, which a
// locator can't describe, so the step gets a keyframe. The row right under it shows an
// account number in red: as text, a picture, SVG text, canvas, CSS content and a frame
// from another origin. The target's own picture is red too.
type payees struct{ frame string }

const redPNG = "data:image/svg+xml;utf8,<svg xmlns='http://www.w3.org/2000/svg' width='16' height='16'><rect width='16' height='16' fill='red'/></svg>"

func (p *payees) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.URL.Path == "/frame" {
		fmt.Fprintf(w, `<!doctype html><body style="margin:0;color:#f00;font:14px sans-serif">%s</body>`, plantedAccount)
		return
	}
	if r.URL.Path != "/payees" {
		http.NotFound(w, r)
		return
	}
	fmt.Fprintf(w, `<!doctype html><html><head><title>Payees</title><style>
body{font:14px sans-serif;margin:16px;color:#222;background:#fff}
table{border-collapse:collapse} td{padding:0 8px;height:22px;vertical-align:middle}
.go{background:#ddd;border:0;width:40px;height:20px;padding:0}
.red{color:#f00}
.after::after{content:"%s";color:#f00}
iframe{border:0;width:160px;height:20px}
</style></head><body><main><h1>Payees</h1>
<table aria-label="Payees"><tbody>
<tr><td>Electric Co</td><td><button class="go"><img src="%s" width="12" height="12"></button></td></tr>
<tr><td class="red">%s</td><td><img src="%s" width="20" height="18"></td>
<td><svg width="160" height="20"><text x="0" y="15" fill="red">%s</text></svg></td>
<td><canvas id="c" width="160" height="20"></canvas></td><td class="after"></td>
<td><iframe src="%s/frame"></iframe></td></tr>
</tbody></table><p id="done"></p></main>
<script>var c=document.getElementById('c').getContext('2d');c.fillStyle='#f00';c.font='14px sans-serif';c.fillText('%s',0,15);
document.querySelector('.go').addEventListener('click',function(){document.getElementById('done').textContent='Chosen'})</script>
</body></html>`, plantedAccount, redPNG, plantedAccount, redPNG, plantedAccount, p.frame, plantedAccount)
}

// lab is pages that try the recorder: one that hunts for the recorder's binding and
// forges steps with it, one with buttons whose boxes show digits or have something
// drawn over them, one with a button in a frame, and one whose button sends a change
// and then 600 GETs.
type lab struct {
	broker
	gets int
	// found is what the forging page said it found of the recorder.
	found []string
}

func (l *lab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/report":
		l.mu.Lock()
		l.found = append(l.found, r.URL.Query().Get("found"))
		l.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	case "/ping":
		l.mu.Lock()
		l.gets++
		l.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	case "/save":
		l.broker.ServeHTTP(w, r)
		return
	case "/forge":
		// The page looks for anything of the recorder's on window, calls what it finds
		// with forged steps, and dispatches clicks of its own.
		l.page(w, "Forge", `<main><h1>Forge</h1><button id="real">Real</button><p id="out"></p></main><script>
var found=[];for(var k in window){if(/omni|rec_/i.test(k))found.push(k)}
Object.getOwnPropertyNames(window).forEach(function(k){if(/omni|rec_/i.test(k)&&found.indexOf(k)<0)found.push(k)});
found.forEach(function(k){try{for(var i=0;i<200;i++)window[k](JSON.stringify({k:'click',at:Date.now(),top:true,abs:true,point:{x:5,y:5},box:{x:0,y:0,w:9,h:9},sx:0,sy:0,facts:{href:'x'},cred:{}}))}catch(e){}});
for(var i=0;i<50;i++)document.getElementById('real').dispatchEvent(new MouseEvent('click',{bubbles:true}));
fetch('/report?found='+encodeURIComponent(found.join(',')||'none'));
</script>`)
	case "/boxes":
		// Two buttons named alike (so each is under-described): one shows an account
		// number in its own text, the other has a tooltip drawn over it. And one plain.
		l.page(w, "Boxes", `<main><h1>Boxes</h1><style>section{position:relative;margin:8px 0}.t{position:absolute;left:4px;top:4px;background:#ffd;padding:2px;pointer-events:none}</style>
<section aria-label="One"><button aria-label="Open">Acct 4821-7731</button></section>
<section aria-label="Two"><button aria-label="Open" style="width:120px;height:30px"></button><div class="t">Acct 5512-0042</div></section>
<section aria-label="Three"><button aria-label="Open" style="width:60px;height:30px"></button></section></main>`)
	case "/framed":
		l.page(w, "Framed", `<main><h1>Framed</h1><iframe src="/inner" style="width:300px;height:80px;border:0"></iframe></main>`)
	case "/inner":
		fmt.Fprint(w, `<!doctype html><body style="margin:0;font:14px sans-serif"><button style="width:40px;height:20px;background:#ccc;border:0"></button><button>A</button><button>B</button></body>`)
	case "/burst":
		l.page(w, "Burst", `<main><h1>Burst</h1><button id="go">Save</button></main><script>
document.getElementById('go').addEventListener('click',function(){fetch('/save',{method:'POST',body:'x'}).then(function(){for(var i=0;i<600;i++)fetch('/ping?i='+i)})})</script>`)
	default:
		http.NotFound(w, r)
	}
}
