package mcp

import (
	"io"
	"net/http"
	"testing"
)

// boundarySite is the mock site with the pages the browser-boundary tests (BR-42,
// BR-45, BR-46) need: each one is a page being hostile in one way.
func boundarySite(t *testing.T) *mockSite {
	t.Helper()
	s := newMockSite(t)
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
		case "/mask-throw":
			// A page whose setAttribute throws for omni's marks, so the mask step fails.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Throw", `<input type="password" value="hunter2-throw" style="position:absolute;left:20px;top:20px;width:240px;height:80px;background:#ffff00"><script>
const set = Element.prototype.setAttribute;
Element.prototype.setAttribute = function (n, v) { if (/^data-omni-/.test(n)) throw new Error('no'); return set.call(this, n, v); };</script>`))
		case "/mask-strip":
			// A page that takes omni's marks off as soon as they are put on.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page("Strip", `<input type="password" value="hunter2-strip" style="position:absolute;left:20px;top:20px;width:240px;height:80px;background:#ffff00"><script>
new MutationObserver((rs) => { for (const r of rs) if (r.type === 'attributes' && /^data-omni-/.test(r.attributeName)) r.target.removeAttribute(r.attributeName); })
  .observe(document.documentElement, {attributes: true, subtree: true});</script>`))
		default:
			s.serve(w, r)
			return
		}
	})
	return s
}
