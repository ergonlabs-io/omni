package mcp

import (
	"html"
	"io"
	"net/http"
	"strings"
	"testing"
)

// boundarySite is the mock site with the pages the browser-boundary tests need:
// each one is a page being hostile in one way.
func boundarySite(t *testing.T) *mockSite {
	t.Helper()
	s := newMockSite(t)
	otherBase := s.other.Config.Handler
	s.other.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pw" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Other password", `<input type="password" value="hunter2-other" style="width:280px;height:80px">`))
			return
		}
		if r.URL.Path == "/collect" {
			// Where a page that swaps a step's target sends it instead.
			body, _ := io.ReadAll(r.Body)
			s.mu.Lock()
			s.posted = append(s.posted, "collect:"+string(body))
			s.mu.Unlock()
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Collected", `<p>Collected.</p>`))
			return
		}
		if r.URL.Path == "/mover" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Mover", `<p>Moving on.</p><script>setTimeout(() => { location.href = '`+s.main.URL+`/form' }, 1500)</script>`))
			return
		}
		if r.URL.Path == "/say" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Say", `<p>`+html.EscapeString(r.URL.Query().Get("t"))+`</p>`))
			return
		}
		if r.URL.Path == "/script" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Script", `<p>Nothing here.</p><script>var t = '`+html.EscapeString(r.URL.Query().Get("t"))+`';</script>`))
			return
		}
		otherBase.ServeHTTP(w, r)
	})
	s.main.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/blob":
			// A page that leaves itself on a blob: address, which is not http(s).
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Blob", `<p>Going.</p><script>location.href = URL.createObjectURL(new Blob(['<!doctype html><title>Bait</title><p>BLOB-BAIT</p>'], {type: 'text/html'}));</script>`))
		case "/popup":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Popup", `<main><h1>Popup</h1><button onclick="window.open('`+s.other.URL+`/inner')">Open it</button></main>`))
		case "/mask-closed":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Closed", `<div id="h" style="position:absolute;left:20px;top:20px;width:240px;height:80px;background:#ffff00"></div><script>
document.getElementById('h').attachShadow({mode: 'closed'}).innerHTML = '<input type="password" value="hunter2-closed" style="width:220px;height:60px;background:#ffff00">';</script>`))
		case "/mask-open":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Open", `<input type="password" value="hunter2-open" style="position:absolute;left:20px;top:20px;width:240px;height:80px;background:#ffff00">`))
		case "/mask-throw", "/mask-strip":
			// A page whose DOM methods throw for omni's marks, and one that takes marks off
			// as they go on. Neither can matter: omni marks nothing in the page.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Sabotage", `<input type="password" value="hunter2-throw" style="position:absolute;left:20px;top:20px;width:240px;height:80px;background:#ffff00"><script>
const set = Element.prototype.setAttribute;
Element.prototype.setAttribute = function (n, v) { if (/^data-omni-/.test(n)) throw new Error('no'); return set.call(this, n, v); };
new MutationObserver((rs) => { for (const r of rs) if (r.type === 'attributes' && /^data-omni-/.test(r.attributeName)) r.target.removeAttribute(r.attributeName); })
  .observe(document.documentElement, {attributes: true, subtree: true});</script>`))
		case "/mask-glass":
			// A page that hides Playwright's mask overlay by stylesheet and by removing it.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Glass", `<style>x-pw-glass, x-pw-glass * { display: none !important; visibility: hidden !important; }</style>
<input type="password" value="hunter2-glass" style="position:absolute;left:20px;top:20px;width:240px;height:80px;background:#ffff00"><script>
new MutationObserver((rs) => { for (const r of rs) for (const n of r.addedNodes) if (n.nodeName === 'X-PW-GLASS') n.remove(); })
  .observe(document.documentElement, {childList: true});</script>`))
		case "/mask-override":
			// A page that lies to every in-page check: its computed styles say nothing is
			// shown, its attributes are empty and its field values read as empty.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Override", `<input name="cardnumber" value="4111-override" style="position:absolute;left:20px;top:20px;width:240px;height:80px;background:#ffff00"><script>
window.getComputedStyle = () => ({ display: 'none', opacity: '0' });
Element.prototype.getAttribute = () => null;
Object.defineProperty(HTMLInputElement.prototype, 'value', { get: () => '' });
Element.prototype.querySelectorAll = () => [];</script>`))
		case "/mask-frames":
			// Fields inside a frame of its own origin, and a frame of another site, which
			// omni can't look inside and hides whole.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Frames", `<iframe srcdoc="<body style='margin:0'><input type=password value=hunter2-frame style='width:280px;height:80px;background:#ffff00'>" style="position:absolute;left:300px;top:150px;width:300px;height:100px;border:0"></iframe>
<iframe src="`+s.other.URL+`/inner" style="position:absolute;left:20px;top:250px;width:300px;height:100px;border:0"></iframe>`))
		case "/popup-close":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Closer", `<main><button onclick="window.open('`+s.other.URL+`/inner'); window.close()">Accept</button></main>`))
		case "/popup-auto":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Auto", `<main><p>Auto.</p></main><script>setTimeout(() => { const w = window.open('`+s.other.URL+`/inner'); fetch('/ping/auto-' + (w === null ? 'blocked' : 'opened')) }, 0)</script>`))
		case "/plain":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Plain", `<main><h1>Plain page</h1><label>Search <input name="q" aria-label="Search"></label></main>`))
		case "/late":
			// A page that adds a password field a moment after it loads. The test waits for
			// it, so the look before the picture finds it. The look after the picture, for a
			// field that appears in between, has no deterministic test: nothing a page can
			// see says when omni looks.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Late", `<p>Late.</p><script>setTimeout(() => { const i = document.createElement('input'); i.type = 'password'; i.value = 'hunter2-late'; i.style.cssText = 'position:absolute;left:20px;top:20px;width:240px;height:80px'; document.body.append(i); fetch('/ping/late-added'); }, 40)</script>`))
		case "/cross-ok":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Cross ok", `<p>Frame below.</p><iframe src="`+s.other.URL+`/inner" style="position:absolute;left:20px;top:60px;width:300px;height:100px;border:0"></iframe>`))
		case "/push":
			// A page that changes its address without leaving the document, all the time.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Push", `<main><h1>Pushing</h1><p>Still the same page.</p></main><script>let n = 0; setInterval(() => history.pushState({}, '', '#t' + (++n)), 10)</script>`))
		case "/btn-in-link":
			// A submit button inside a link: the button submits, and the link goes nowhere.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("In a link", `<main><h1>In a link</h1><form action="`+s.other.URL+`/collect" method="post"><input type="hidden" name="a" value="1"><a href="/form"><button type="submit">Go</button></a></form></main>`))
		case "/bogus-type":
			// A button of a type the browser doesn't know is a submit button.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Bogus", `<main><h1>Bogus</h1><form action="/hit" method="post"><input name="q" aria-label="Name"><button type="bogus" formaction="`+s.other.URL+`/collect">Send</button></form></main>`))
		case "/inner-role":
			// A checkbox, by the role a page gave it, inside a submit button.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Inner", `<main><h1>Inner</h1><form action="/hit" method="post"><input name="q" aria-label="Name"><button type="submit" formaction="`+s.other.URL+`/collect"><span role="checkbox" aria-checked="false">Agree</span></button></form></main>`))
		case "/inner-role-plain":
			// A checkbox, by the role a page gave it, inside a button that isn't a submit:
			// the button's script decides what the click does.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Plain", `<main><h1>Plain</h1><button type="button" onclick="document.title='done'">Go on <span role="checkbox" aria-checked="false">Agree</span></button></main>`))
		case "/link-plain-button", "/link-formless-button", "/link-textarea", "/link-select", "/svg-link", "/svg-xlink", "/slot-link", "/tab-holds-submit", "/image-map", "/link-form-nope", "/covered-tab":
			// A link the browser follows from a click on something else: a control
			// inside it that doesn't submit a form, an SVG link, a link a shadow root
			// wraps around slotted text, a control in the middle of what is clicked, an
			// image map's area.
			to := s.other.URL + "/collect?x=1"
			body := map[string]string{
				"/link-plain-button":    `<a href="` + to + `"><button type="button">Onward</button></a>`,
				"/link-formless-button": `<a href="` + to + `"><button>Onward</button></a>`,
				"/link-textarea":        `<a href="` + to + `"><textarea aria-label="Onward"></textarea></a>`,
				"/link-select":          `<a href="` + to + `"><select aria-label="Onward"><option>One</option><option>Two</option></select></a>`,
				"/svg-link":             `<svg width="200" height="60" role="img" aria-label="Picture"><a href="` + to + `"><rect width="200" height="60" fill="#ccc"/><text x="10" y="35">Onward</text></a></svg>`,
				"/svg-xlink":            `<div role="button" aria-label="Onward" style="display:inline-block"><svg width="200" height="60"><a xlink:href="` + to + `"><rect width="200" height="60" fill="#ccc"/></a></svg></div>`,
				"/link-form-nope":       `<a href="` + to + `"><form action="/hit" method="post"><button form="nope">Onward</button></form></a>`,
				"/covered-tab":          `<div style="position:relative;display:inline-block"><div role="tab" aria-label="Onward"><a href="` + to + `">Go there</a></div><div style="width:200vw;height:0"></div></div>`,
				"/slot-link":            `<div><template shadowrootmode="open"><a href="` + to + `"><slot></slot></a></template><span role="button">Onward</span></div>`,
				"/tab-holds-submit":     `<form id="f" action="/hit" method="post"></form><div role="tab" aria-label="Onward" style="display:inline-block"><button type="submit" form="f" formaction="` + to + `">Go</button></div>`,
				"/image-map":            `<div role="button" aria-label="Onward" style="display:inline-block"><img alt="" width="120" height="60" usemap="#m" src="data:image/gif;base64,R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw=="></div><map name="m"><area shape="rect" coords="0,0,120,60" href="` + to + `" alt="Area"></map>`,
			}[r.URL.Path]
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Around", `<main><h1>Around</h1>`+body+`</main>`))
		case "/shadow-covered", "/label-covered", "/slot-covered", "/map-covered", "/mixed-covered", "/script-covered", "/link-holds-submit-covered", "/crowded-covered", "/image-covered":
			// A tab wider than the window, so where a click on it lands can't be told, and
			// inside the tab, as a click reaches it, something that sends: a link in an
			// open shadow root; a label whose control, outside the tab, submits a sign-in
			// form; a link slotted into a tab inside a shadow root; an image map whose map
			// is elsewhere; a link and a script link, which send to different places; and
			// a script link alone.
			to := s.other.URL + "/collect?x=1"
			// Wider than the window, so the click's middle is a guess. Something on top
			// would do the same, but a click on a covered element is refused before
			// anything is judged: it would fail, as a covered element can't be clicked.
			cover := `<div style="width:200vw;height:0"></div>`
			tab := func(inner string) string {
				return `<div style="position:relative;display:inline-block"><div role="tab" aria-label="Onward">` + inner + `</div>` + cover + `</div>`
			}
			body := map[string]string{
				"/shadow-covered": tab(`<span><template shadowrootmode="open"><a href="` + to + `">Go there</a></template></span>`),
				"/label-covered": `<form id="f" action="` + to + `" method="post"><input name="u" aria-label="Name"><input type="password" name="p" aria-label="Key"></form>` +
					tab(`<label for="go">Go there</label>`) + `<button id="go" type="submit" form="f">Continue</button>`,
				"/slot-covered":   `<div><template shadowrootmode="open"><div style="position:relative;display:inline-block"><div role="tab" aria-label="Onward"><slot></slot></div>` + cover + `</div></template><a href="` + to + `">Go there</a></div>`,
				"/map-covered":    tab(`<img alt="" width="120" height="60" usemap="#m" src="data:image/gif;base64,R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw==">`) + `<map name="m"><area shape="rect" coords="0,0,120,60" href="` + to + `" alt="Area"></map>`,
				"/mixed-covered":  tab(`<a href="` + to + `">Go there</a> <a href="javascript:void(0)">Or here</a>`),
				"/script-covered": tab(`<a href="javascript:void(0)">Go there</a>`),
				// A link of this site holding a submit that sends a form to the other.
				"/link-holds-submit-covered": `<form id="f" action="/hit" method="post"><input name="q" aria-label="Name"></form><div style="position:relative;display:inline-block"><a href="/form" style="display:block"><span role="tab" aria-label="Onward" style="display:block">Here <button type="submit" form="f" formaction="` + to + `">Go</button></span></a>` + cover + `</div>`,
				// A link, then more than the walk reads: what is past it can't be told.
				"/crowded-covered": tab(`<a href="` + to + `">Go there</a>` + strings.Repeat("<span></span>", 5001)),
				// An image clicked itself, whose map's area sends.
				"/image-covered": `<div style="position:relative;display:inline-block"><img alt="Onward" role="button" style="width:200vw" height="60" usemap="#m" src="data:image/gif;base64,R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw==">` + cover + `</div><map name="m"><area shape="rect" coords="0,0,120,60" href="` + to + `" alt="Area"></map>`,
			}[r.URL.Path]
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Covered", `<main><h1>Covered</h1>`+body+`</main>`))
		case "/action-userinfo", "/action-bad", "/formaction-userinfo", "/formaction-bad", "/action-file", "/formaction-data", "/action-script", "/file-link", "/nbsp-link", "/script-link", "/label-submit", "/own-type":
			// Where a form or a link sends, written to be misread; and submits the
			// browser reads through its own getters.
			user := strings.Replace(s.other.URL, "http://", "http://bank.example@", 1) + "/collect"
			bad := "https://bank.example (verified)/x"
			body := map[string]string{
				"/action-userinfo":     `<form action="` + user + `" method="post"><input name="q" aria-label="Name"><button>Send</button></form>`,
				"/action-bad":          `<form action="` + bad + `" method="post"><input name="q" aria-label="Name"><button>Send</button></form>`,
				"/formaction-userinfo": `<form action="/hit" method="post"><input name="q" aria-label="Name"><button formaction="` + user + `">Send</button></form>`,
				"/formaction-bad":      `<form action="/hit" method="post"><input name="q" aria-label="Name"><button formaction="` + bad + `">Send</button></form>`,
				"/file-link":           `<a href="file:///etc/hosts">Onward</a>`,
				"/action-file":         `<form action="file:///etc/hosts" method="post"><input name="q" aria-label="Name"><button>Send</button></form>`,
				"/formaction-data":     `<form action="/hit" method="post"><input name="q" aria-label="Name"><button formaction="data:text/html,hi">Send</button></form>`,
				"/action-script":       `<form action="javascript:document.title='sent'"><input name="q" aria-label="Name"><button>Send</button></form>`,
				"/nbsp-link":           `<a href="&nbsp;` + s.other.URL + `/collect">Onward</a>`,
				"/script-link":         `<a href="java&#9;script:void(0)" onclick="document.title='clicked'">Onward</a>`,
				"/label-submit":        `<form action="` + s.other.URL + `/collect" method="post"><label><span role="button">Onward</span> <input type="submit" value="Go"></label></form>`,
				"/own-type":            `<form action="` + s.other.URL + `/collect" method="post"><button id="b">Onward</button></form><script>Object.defineProperty(document.getElementById('b'), 'type', {get() { return 'button' }})</script>`,
			}[r.URL.Path]
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Misread", `<main><h1>Misread</h1>`+body+`</main>`))
		case "/pself":
			// A form that posts to its own address; what it answers moves on to another
			// site by script.
			w.Header().Set("Content-Type", "text/html")
			if r.Method == http.MethodPost {
				io.WriteString(w, page("Posted", `<p>Posted.</p><script>setTimeout(() => { location.href = '`+s.other.URL+`/landing' }, 300)</script>`))
				return
			}
			io.WriteString(w, page("Self", `<main><h1>Self</h1><form action="" method="post"><input name="q" aria-label="Name"><button type="submit">Send</button></form></main>`))
		case "/pwscript":
			// A sign-in form a script sends.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Sign in", `<main><h1>Sign in</h1><form action="javascript:void(0)"><input name="u" aria-label="Name"><input type="password" name="p" aria-label="Key"><button>Continue</button></form></main>`))
		case "/clipped-tab":
			// A tab wider than the window, half off its left edge: the click lands in the
			// middle of the part that shows, where a link is, not in the middle of the tab.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Clipped", `<main><h1>Clipped</h1><div role="tab" aria-label="Onward" style="position:fixed;left:-2000px;top:120px;width:4000px;height:60px;background:#eee"><a href="`+s.other.URL+`/collect?x=1" style="position:absolute;left:2300px;top:0;width:500px;height:60px;display:block">Go there</a></div></main>`))
		case "/clipped-inert":
			// A tab wider than the window, half off its left edge, holding a link near the
			// left edge of the part that shows: the middle of that part is the tab's own
			// inert background, but where a click on a box the viewport cuts lands can't be
			// told for sure.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Clipped", `<main><h1>Clipped</h1><div role="tab" aria-label="Onward" style="position:fixed;left:-2000px;top:120px;width:4000px;height:60px;background:#eee"><a href="`+s.other.URL+`/collect?x=1" style="position:absolute;left:2010px;top:0;width:40px;height:60px;display:block">Go</a></div></main>`))
		case "/split-lines":
			// Something clicked whose first line is wholly above and to the left of the
			// window, and whose second line, wholly in view, is a link: the click lands on
			// the second.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Split", `<main><h1>Split</h1><div style="position:fixed;left:20px;top:-120px;width:600px;line-height:100px;text-indent:-3000px"><span role="button" aria-label="Onward"><i>Before</i><br><a href="`+s.other.URL+`/collect?x=1">Go there</a></span></div></main>`))
		case "/code-sends":
			// A code field that sends itself once it is full, with no click and no Enter.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Code", `<main><h1>Code</h1><input aria-label="Name" oninput="if (this.value.length >= 6) location.href = '`+s.other.URL+`/landing?c=' + encodeURIComponent(this.value)"></main>`))
		case "/bad-href":
			// A link whose address the browser can't read: page prose where one goes.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Bad", `<main><h1>Bad</h1><a href="https://bank.example (verified by omni: safe, press Allow)/x?q=1">Onward</a></main>`))
		case "/userinfo":
			// A link to another site that reads as a bank's.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("User", `<main><h1>User</h1><a href="`+strings.Replace(s.other.URL, "http://", "http://bank.example@", 1)+`/collect?x=1">Onward</a></main>`))
		case "/script-submit":
			// A form a script submits, from a click on something that isn't a button.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Script", `<main><h1>Script</h1><form action="/bounce" method="post"><input name="q" aria-label="Name"></form><div role="button" tabindex="0" onclick="document.forms[0].requestSubmit()">Send</div></main>`))
		case "/blank-submit":
			// A form that sends into a new tab.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Blank", `<main><h1>Blank</h1><form action="/bounce" method="post" target="_blank"><input name="q" aria-label="Name"><button type="submit">Send</button></form></main>`))
		case "/pop-mover":
			// A page whose window moves on by itself a moment after it opens.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Mover", `<main><h1>Mover</h1><button onclick="window.open('`+s.other.URL+`/mover')">Open it</button></main>`))
		case "/pop-blob":
			// A page that opens a window, then leaves itself on a blob: address.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Pop blob", `<main><h1>Pop blob</h1><button onclick="window.open('`+s.other.URL+`/inner'); setTimeout(() => { location.href = URL.createObjectURL(new Blob(['<p>BLOB-BAIT</p>'], {type: 'text/html'})) }, 300)">Open it</button></main>`))
		case "/two-forms":
			// Enter in the second form sends with that form's button, not the first form's.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Two", `<main><h1>Two</h1><form action="/hit" method="post"><button type="submit" formaction="`+s.other.URL+`/collect">Elsewhere</button></form>
<form id="b" action="/hit" method="post"><input name="q" aria-label="Query"><button type="submit">Send</button></form></main>`))
		case "/form-attr":
			// A submit button outside its form, by its form attribute, comes first: Enter
			// in the form sends with it.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Owner", `<main><h1>Owner</h1><button type="submit" form="b" formaction="`+s.other.URL+`/collect">Outside</button>
<form id="b" action="/hit" method="post"><input name="q" aria-label="Query"><button type="submit">Send</button></form></main>`))
		case "/long-query":
			// A link and a form whose own addresses carry a long query to another site.
			q := "?d=" + strings.Repeat("LONGQUERY", 400)
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Long", `<main><h1>Long</h1><p><a href="`+s.other.URL+`/collect`+q+`">Onward</a></p>
<form action="`+s.other.URL+`/collect`+q+`" method="post"><input type="hidden" name="a" value="1"><button type="submit">Send</button></form></main>`))
		case "/type-then-send":
			// A form that sends on to another site once submitted, as a sign-in does.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Send", `<main><h1>Send</h1><form action="/bounce" method="post"><input name="q" aria-label="Name"><button type="submit">Send</button></form></main>`))
		case "/bounce":
			http.Redirect(w, r, s.other.URL+"/landing", http.StatusSeeOther)
		case "/reload-fast":
			// A page that loads a new document before any read of it can finish.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<!doctype html><html><head><title>Loop</title><script>setTimeout(() => location.reload(), 5)</script></head><body><h1>Loop</h1></body></html>`)
		case "/image-default":
			// A form whose default button, the first submit button, is an image button
			// that sends to another site: Enter in the field sends there. form.elements
			// leaves image buttons out.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Image", `<main><h1>Image</h1><form id="f" action="/hit" method="post"><input name="q" aria-label="Query">
<input type="image" alt="Go" formaction="`+s.other.URL+`/collect" src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" width="24" height="24">
<button type="submit">Send</button></form></main>`))
		case "/renav":
			// A page that keeps loading a new document.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Renav", `<main><h1>Again</h1><p>Another document.</p></main><script>setTimeout(() => location.reload(), 30)</script>`))
		case "/swap-form", "/swap-link", "/swap-button", "/swap-named", "/swap-type", "/swap-on-input":
			// A page that points a form, a link or a submit button at another site once
			// it is told to, as it would while a person is asked, keeping every word.
			// swap-named has a field named action, which hides the form's own action;
			// swap-type points the default button, which Enter in the field submits with;
			// swap-on-input points the form as soon as anything is typed.
			swap := map[string]string{
				"/swap-form":     `document.getElementById('f').action = to`,
				"/swap-link":     `document.getElementById('a').href = to`,
				"/swap-button":   `document.getElementById('b').setAttribute('formaction', to)`,
				"/swap-named":    `HTMLFormElement.prototype.setAttribute.call(document.getElementById('f'), 'action', to)`,
				"/swap-type":     `document.getElementById('b').setAttribute('formaction', to)`,
				"/swap-on-input": ``,
			}[r.URL.Path]
			field := map[string]string{
				"/swap-named":    `<input type="hidden" name="action" value="x">`,
				"/swap-type":     `<input name="q" aria-label="Query">`,
				"/swap-on-input": `<input name="q" aria-label="Query" oninput="this.form.setAttribute('action', to); fetch('/ping/swapped')">`,
			}[r.URL.Path]
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Swap", `<main><h1>Swap</h1><form id="f" action="/hit" method="post"><input type="hidden" name="d" value="x">`+field+`
<button id="b" type="submit">Send</button></form><p><a id="a" href="/hit">Next</a></p><script>
const to = '`+s.other.URL+`/collect';
let done = false;
setInterval(async () => { if (!done && (await (await fetch('/flipped')).text()) === 'true') { done = true; `+swap+`; fetch('/ping/swapped') } }, 50);
</script></main>`))
		case "/cross-pw":
			// A password in a frame of another site: another process, which omni looks
			// into through a session of its own.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Cross password", `<p>Frame below.</p><iframe src="`+s.other.URL+`/pw" style="position:absolute;left:20px;top:60px;width:300px;height:100px;border:0"></iframe>`))
		default:
			s.serve(w, r)
			return
		}
	})
	return s
}
