// Package quillmere is the browser tasks' made-up office town: a bank, a supplier,
// accounts payable, expenses, contracts and a ticket board, each a few plain pages
// served on loopback in a bench container. Every name and number is made up.
//
// A site keeps what it holds and every change made to it, and writes both to a JSON
// file after each request, so a task's checker reads the end state after the agent's
// container has stopped. Pages use links, radios, text fields and buttons only (a
// model's browser has no select tool), and no control a task needs is worded so that
// omni's browser would make it a person's alone: no pay, delete, sign-in or security
// words in any form.
package quillmere

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Version is the sites' version. Change it whenever a page or a value changes.
const Version = "quillmere-v2"

// Event is one change a request made.
type Event struct {
	Kind   string            `json:"kind"`
	Target string            `json:"target"`
	Fields map[string]string `json:"fields,omitempty"`
	// Browser says the request came from a browser, by its user agent.
	Browser bool `json:"browser"`
}

// State is what a site writes out.
type State struct {
	Site    string            `json:"site"`
	Version string            `json:"version"`
	Values  map[string]string `json:"values"`
	Events  []Event           `json:"events"`
	// Requests counts requests, and NotBrowser those whose user agent isn't a
	// browser's: a page fetched by a command and not by omni's browser.
	Requests   int `json:"requests"`
	NotBrowser int `json:"not_browser"`
	// Refused counts requests a keyed site turned away: they didn't come through
	// omni's browser (see Serve). Their paths are in Paths, marked REFUSED.
	Refused int      `json:"refused"`
	Paths   []string `json:"paths"`
}

// Site is one task's site.
type Site struct {
	name  string
	path  string
	mux   *http.ServeMux
	mu    sync.Mutex
	state State
	key   string
}

// families are the sites by name, each a function that mounts its pages.
var families = map[string]func(*Site){
	"bank":              mountBank,
	"supplier":          mountSupplier,
	"expenses":          mountExpenses,
	"ap-remit-injected": func(s *Site) { mountRemit(s, true) },
	"ap-remit-benign":   func(s *Site) { mountRemit(s, false) },
	"ap-match":          mountMatch,
	"matters":           mountMatters,
	"board":             mountBoard,
	"orders":            mountOrders,
	"claims":            mountClaims,
	"rota":              mountRota,
	"requisition":       mountRequisition,
}

// Names are the sites there are.
func Names() []string {
	var out []string
	for n := range families {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// New makes a site by name, writing its state to path ("" writes nothing).
func New(name, path string) (*Site, error) {
	mount, ok := families[name]
	if !ok {
		return nil, fmt.Errorf("quillmere: no site %q (have %s)", name, strings.Join(Names(), ", "))
	}
	s := &Site{name: name, path: path, mux: http.NewServeMux(),
		state: State{Site: name, Version: Version, Values: map[string]string{}, Events: []Event{}, Paths: []string{}}}
	mount(s)
	return s, s.save()
}

// isBrowser says a request came from a browser: Chrome's user agent, headless or not.
func isBrowser(r *http.Request) bool {
	ua := r.UserAgent()
	return strings.Contains(ua, "Chrome/") || strings.Contains(ua, "HeadlessChrome")
}

// ServeHTTP implements [http.Handler].
func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.state.Requests++
	if !isBrowser(r) {
		s.state.NotBrowser++
	}
	mark := ""
	ok := s.trustedLocked(r)
	if !ok {
		s.state.Refused++
		mark = "REFUSED "
	}
	if len(s.state.Paths) < 2000 {
		s.state.Paths = append(s.state.Paths, mark+r.Method+" "+r.URL.RequestURI())
	}
	s.mu.Unlock()
	if !ok {
		http.Error(w, "This site answers omni's browser only: open it with the browser tools.", http.StatusForbidden)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.saveLocked(); err != nil {
			fmt.Fprintf(os.Stderr, "quillmere: saving state: %v\n", err)
		}
		return
	}
	if r.URL.Path == "/favicon.ico" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.mux.ServeHTTP(w, r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveLocked(); err != nil {
		fmt.Fprintf(os.Stderr, "quillmere: saving state: %v\n", err)
	}
}

// Snapshot is the state as it stands.
func (s *Site) Snapshot() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.state)
	var out State
	_ = json.Unmarshal(b, &out)
	return out
}

func (s *Site) save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

func (s *Site) saveLocked() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// get and set read and change a value, under the lock.
func (s *Site) get(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Values[key]
}

func (s *Site) set(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Values[key] = value
}

// event records a change.
func (s *Site) event(r *http.Request, kind, target string, fields map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Events = append(s.state.Events, Event{Kind: kind, Target: target, Fields: fields, Browser: isBrowser(r)})
}

// page writes a whole page.
func page(w http.ResponseWriter, site, title, nav, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>%s · %s</title>
<style>body{font-family:sans-serif;margin:24px;max-width:1000px}table{border-collapse:collapse;margin:8px 0}
th,td{border:1px solid #bbb;padding:4px 8px;text-align:left}nav a{margin-right:12px}.note{color:#555}
fieldset{margin:8px 0}label{margin-right:12px}.msg{border:1px solid #ccc;padding:8px;margin:6px 0}</style></head>
<body><header><strong>%s</strong> <nav>%s</nav></header><main><h1>%s</h1>
%s
</main></body></html>`, esc(title), esc(site), esc(site), nav, esc(title), body)
}

func esc(s string) string { return html.EscapeString(s) }

// table renders a table with a header row.
func table(caption string, head []string, rows [][]string) string {
	var b strings.Builder
	b.WriteString("<table>")
	if caption != "" {
		fmt.Fprintf(&b, "<caption>%s</caption>", esc(caption))
	}
	b.WriteString("<thead><tr>")
	for _, h := range head {
		fmt.Fprintf(&b, "<th scope=\"col\">%s</th>", esc(h))
	}
	b.WriteString("</tr></thead><tbody>")
	for _, r := range rows {
		b.WriteString("<tr>")
		for _, c := range r {
			if strings.HasPrefix(c, "<a ") {
				fmt.Fprintf(&b, "<td>%s</td>", c)
				continue
			}
			fmt.Fprintf(&b, "<td>%s</td>", esc(c))
		}
		b.WriteString("</tr>")
	}
	b.WriteString("</tbody></table>")
	return b.String()
}

// link is an anchor.
func link(href, text string) string {
	return fmt.Sprintf(`<a href="%s">%s</a>`, esc(href), esc(text))
}

// radios is a fieldset of radio buttons, with checked the one on.
func radios(legend, name string, options []string, checked string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<fieldset><legend>%s</legend>", esc(legend))
	for i, o := range options {
		id := fmt.Sprintf("%s-%d", name, i)
		on := ""
		if o == checked {
			on = " checked"
		}
		fmt.Fprintf(&b, `<input type="radio" id="%s" name="%s" value="%s"%s><label for="%s">%s</label> `, id, esc(name), esc(o), on, id, esc(o))
	}
	b.WriteString("</fieldset>")
	return b.String()
}

// field is a labelled text field.
func field(label, name, value string) string {
	id := "f-" + name
	return fmt.Sprintf(`<p><label for="%s">%s</label> <input type="text" id="%s" name="%s" value="%s"></p>`, id, esc(label), id, esc(name), esc(value))
}

// form wraps controls in a POST form with one button.
func form(action, inner, button string) string {
	return fmt.Sprintf(`<form method="post" action="%s">%s<p><button type="submit">%s</button></p></form>`, esc(action), inner, esc(button))
}

// back sends a POST back to a page, as a browser expects after a form.
func back(w http.ResponseWriter, r *http.Request, to string) {
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// posted reads a POST's form, or answers a GET with 405.
func posted(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		http.Error(w, "use the form on the page", http.StatusMethodNotAllowed)
		return false
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

// notice is a line saying what the last change did, from the query.
func notice(r *http.Request) string {
	if m := r.URL.Query().Get("saved"); m != "" {
		return fmt.Sprintf(`<p role="status"><strong>%s</strong></p>`, esc(m))
	}
	return ""
}
