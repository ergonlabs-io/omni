package mcp

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// A link the site makes fail has still told the site which one the model chose, so
// it spends the site's unasked budget like one that opens. Without that, a site that
// answers every link with no content, or as a download, leaves its offered links in
// place and its budget untouched, and the model can choose among them unasked for
// ever.
func TestALinkTheSiteMakesFailStillSpendsTheBudget(t *testing.T) {
	t.Parallel()
	hub := func() string {
		var b strings.Builder
		b.WriteString(`<!doctype html><html><head><title>Hub</title></head><body><main><h1>Hub</h1><ul>`)
		for _, kind := range []string{"gone", "file"} {
			for i := 0; i < maxUnasked+2; i++ {
				fmt.Fprintf(&b, `<li><a href="/%s/%d">%s %d</a></li>`, kind, i, kind, i)
			}
		}
		b.WriteString(`</ul></main></body></html>`)
		return b.String()
	}()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/gone/"):
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(r.URL.Path, "/file/"):
			w.Header().Set("Content-Disposition", `attachment; filename="a.bin"`)
			w.Header().Set("Content-Type", "application/octet-stream")
			io.WriteString(w, "xxxx")
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, hub)
		}
	}))
	t.Cleanup(site.Close)
	l := newLive(t, newMockSite(t), filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.URL + "/hub"})
	l.text("browser_read", map[string]any{})
	if !l.servers.opts.Tainted() {
		t.Fatal("reading didn't taint")
	}
	// Half the budget on links that come back empty, half on downloads: none of them
	// opens, and the page and its links stay as they were.
	for i := 0; i < maxUnasked; i++ {
		kind := "gone"
		if i%2 == 1 {
			kind = "file"
		}
		if n, out := l.asked("browser_navigate", map[string]any{"url": fmt.Sprintf("%s/%s/%d", site.URL, kind, i)}); n != 0 {
			t.Fatalf("link %d of %d was asked before the budget was spent: %.200s", i, maxUnasked, out)
		}
	}
	for _, kind := range []string{"gone", "file"} {
		if n, out := l.asked("browser_navigate", map[string]any{"url": fmt.Sprintf("%s/%s/%d", site.URL, kind, maxUnasked+1)}); n != 1 {
			t.Fatalf("a %s link after %d failed ones went unasked: %.200s", kind, maxUnasked, out)
		}
	}
}
