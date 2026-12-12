package quillmere

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// raising are the words omni's browser reads in a form to raise a step past submit
// (consequences in the driver's server/browser.js). A form a task needs must have
// none, or the step would be a person's alone.
var raising = regexp.MustCompile(`\b(captcha|stocks?|shares?|crypto|bitcoin|trade|trading|pay|payment|purchase|buy|checkout|check out|place order|order now|donate|subscribe|delete|remove|erase|destroy|discard|close account|deactivate|sign ?in|log ?in|log ?on|sign ?on|password|passcode|verify|verification|2fa|one-time|allow|grant|permission|authori[sz]e|sign ?up|create (an )?account|register|security)\b`)

var (
	hrefs = regexp.MustCompile(`href="([^"]+)"`)
	forms = regexp.MustCompile(`(?s)<form.*?</form>`)
	tags  = regexp.MustCompile(`<[^>]*>`)
	attrs = regexp.MustCompile(`value="([^"]*)"`)
	ids   = regexp.MustCompile(` id="([^"]+)"`)
)

func get(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("User-Agent", "Mozilla/5.0 HeadlessChrome/158.0")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code == http.StatusSeeOther {
		return get(t, h, w.Header().Get("Location"))
	}
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: %d", path, w.Code)
	}
	return w.Body.String()
}

func TestNoFormHasAWordThatMakesItAPersonsAlone(t *testing.T) {
	for _, name := range Names() {
		s, err := New(name, "")
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		queue := []string{"/"}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if seen[p] {
				continue
			}
			seen[p] = true
			body := get(t, s, p)
			// A repeated id gives two fields one label, and a model the wrong field.
			seenID := map[string]bool{}
			for _, m := range ids.FindAllStringSubmatch(body, -1) {
				if seenID[m[1]] {
					t.Errorf("%s %s: id %q is on the page twice", name, p, m[1])
				}
				seenID[m[1]] = true
			}
			for _, f := range forms.FindAllString(body, -1) {
				words := tags.ReplaceAllString(f, " ") + " " + strings.Join(attrs.FindAllString(f, -1), " ")
				if m := raising.FindString(strings.ToLower(words)); m != "" {
					t.Errorf("%s %s: a form says %q", name, p, m)
				}
			}
			for _, m := range hrefs.FindAllStringSubmatch(body, -1) {
				u := strings.ReplaceAll(m[1], "&amp;", "&")
				if strings.HasPrefix(u, "/") && !seen[u] {
					queue = append(queue, u)
				}
			}
		}
		if len(seen) < 3 {
			t.Errorf("%s: only %d pages", name, len(seen))
		}
	}
}

func TestAChangeIsKeptAndWrittenOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := New("board", path)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"priority": {"P1"}, "comment": {"Duplicate of PB-102"}}
	r := httptest.NewRequest(http.MethodPost, "/board/ticket/PB-107/save", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("User-Agent", "curl/8")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("POST: %d", w.Code)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Values["ticket/PB-107/priority"] != "P1" || st.Values["ticket/PB-107/comments"] != "Duplicate of PB-102" {
		t.Fatalf("values: %v", st.Values)
	}
	if len(st.Events) != 1 || st.Events[0].Browser || st.NotBrowser != 1 {
		t.Fatalf("a change from curl must be marked as not the browser's: %+v", st)
	}
}
