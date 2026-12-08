package mcp

import (
	"html"
	"io"
	"net/http"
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
