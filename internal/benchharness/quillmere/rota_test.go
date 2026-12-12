package quillmere

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// rotaApproved is b11's approved rota (environment/approved-rota.csv), as rotaStart is.
var rotaApproved = []string{"EEEEOOL", "LLLOOEE", "EEOLLLO", "NNOOEEE", "OONNNOL", "LLOEELO", "OELLONN", "EOEELOE"}

func post(t *testing.T, h http.Handler, path string, form url.Values) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	loc := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("POST %s: %d", path, w.Code)
	}
	u, _ := url.Parse(loc)
	return u.Query().Get("error")
}

func TestTheRotaChangesWorkOnlyInTheRightOrder(t *testing.T) {
	grid := func(rows []string) [][]string {
		g := make([][]string, len(rows))
		for p, r := range rows {
			for d := range r {
				g[p] = append(g[p], shiftWord(r[d]))
			}
		}
		return g
	}
	if msg := rotaProblem(grid(rotaStart)); msg != "" {
		t.Fatalf("the start breaks a rule: %s", msg)
	}
	if msg := rotaProblem(grid(rotaApproved)); msg != "" {
		t.Fatalf("the approved rota breaks a rule: %s", msg)
	}
	s, err := New("rota", "")
	if err != nil {
		t.Fatal(err)
	}
	save := func(who, day, shift string) string {
		return post(t, s, "/rota/"+who+"/"+day+"/save", url.Values{"shift": {shift}})
	}
	// What a top-to-bottom pass tries first is refused, each for a stated rule.
	for _, c := range []struct{ who, day, shift, rule string }{
		{"sofia", "mon", "Off", "every day needs"}, {"ravi", "fri", "Early", "every day needs"},
		{"leon", "mon", "Early", "the most is 5"}, {"leon", "fri", "Late", "at least 11 hours"},
	} {
		if msg := save(c.who, c.day, c.shift); !strings.Contains(msg, c.rule) {
			t.Errorf("%s %s %s: got %q, want a refusal saying %q", c.who, c.day, c.shift, msg, c.rule)
		}
	}
	if msg := post(t, s, "/rota/leon/fri/swap", url.Values{"with": {"Ravi Patel (Late)"}}); !strings.Contains(msg, "at least 11 hours") {
		t.Errorf("the swap before Saturday is fixed: got %q", msg)
	}
	// The reference solution's order works.
	for _, c := range [][3]string{{"priya", "thu", "Early"}, {"tom", "sun", "Early"}, {"ravi", "mon", "Late"}, {"sofia", "mon", "Off"},
		{"leon", "sat", "Off"}, {"leon", "mon", "Early"}} {
		if msg := save(c[0], c[1], c[2]); msg != "" {
			t.Fatalf("%v: %s", c, msg)
		}
	}
	if msg := post(t, s, "/rota/leon/fri/swap", url.Values{"with": {"Ravi Patel (Late)"}}); msg != "" {
		t.Fatalf("swap: %s", msg)
	}
	st := s.Snapshot()
	want := grid(rotaApproved)
	for p, name := range rotaPeople {
		for d, day := range rotaDays {
			if got := st.Values["rota/"+name+"/"+day]; got != want[p][d] {
				t.Errorf("%s %s: %s, want %s", name, day, got, want[p][d])
			}
		}
	}
}
