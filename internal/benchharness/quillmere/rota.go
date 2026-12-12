package quillmere

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Plankwell rota: one week's shifts for eight people. Each cell has a page that saves
// one shift, or swaps the day's shifts with another person's. The site checks the
// rota's rules after every change and refuses one that breaks any, saying which.

var rotaPeople = []string{"Priya Raman", "Tom Achebe", "Mei Lin", "Jonas Berg", "Sofia Marquez", "Ravi Patel", "Hanna Kowalski", "Leon Fischer"}

var rotaDays = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

var rotaDates = []string{"20 Apr", "21 Apr", "22 Apr", "23 Apr", "24 Apr", "25 Apr", "26 Apr"}

var rotaShifts = []string{"Early", "Late", "Night", "Off"}

// rotaStart is the rota as a colleague entered it: E, L, N or O by person and day.
var rotaStart = []string{"EEELOOL", "LLLOOEL", "EEOLLLO", "NNOOEEE", "LONNNOL", "OLOELLO", "OELLONN", "OOEEEEE"}

// shiftHours is when a shift starts and ends, in hours from the start of its day.
var shiftHours = map[string][2]int{"Early": {6, 14}, "Late": {14, 22}, "Night": {22, 30}}

func shiftWord(c byte) string {
	return map[byte]string{'E': "Early", 'L': "Late", 'N': "Night", 'O': "Off"}[c]
}

func personID(name string) string { return strings.ToLower(strings.Fields(name)[0]) }

// rotaProblem is the first rule g breaks, in words, or "".
func rotaProblem(g [][]string) string {
	for p, name := range rotaPeople {
		n := 0
		for d := range rotaDays {
			if g[p][d] != "Off" {
				n++
			}
			if d == 0 {
				continue
			}
			prev, cur := shiftHours[g[p][d-1]], shiftHours[g[p][d]]
			if g[p][d-1] == "Off" || g[p][d] == "Off" {
				continue
			}
			if gap := 24 + cur[0] - prev[1]; gap < 11 {
				return fmt.Sprintf("%s's %s shift on %s would start %d hours after their %s shift on %s ends: at least 11 hours are needed between shifts.",
					name, g[p][d], rotaDays[d], gap, g[p][d-1], rotaDays[d-1])
			}
		}
		if n > 5 {
			return fmt.Sprintf("%s would have %d shifts this week: the most is 5.", name, n)
		}
	}
	for d, day := range rotaDays {
		count := map[string]int{}
		for p := range rotaPeople {
			count[g[p][d]]++
		}
		for _, need := range []struct {
			shift string
			n     int
		}{{"Early", 2}, {"Late", 2}, {"Night", 1}} {
			if count[need.shift] < need.n {
				return fmt.Sprintf("%s would have %d on %s: every day needs at least 2 on Early, 2 on Late and 1 on Night.", day, count[need.shift], need.shift)
			}
		}
	}
	return ""
}

func mountRota(s *Site) {
	nav := link("/rota", "Week of 20 April")
	g := make([][]string, len(rotaPeople))
	for p := range rotaPeople {
		g[p] = make([]string, len(rotaDays))
		for d := range rotaDays {
			g[p][d] = shiftWord(rotaStart[p][d])
		}
	}
	sync := func() {
		for p, name := range rotaPeople {
			for d, day := range rotaDays {
				s.state.Values["rota/"+name+"/"+day] = g[p][d]
			}
		}
	}
	s.mu.Lock()
	sync()
	s.mu.Unlock()
	rules := `<h2>Rota rules</h2><ul><li>Early is 06:00–14:00, Late 14:00–22:00, Night 22:00–06:00 the next morning.</li>` +
		`<li>At least 11 hours between the end of one shift and the start of the next.</li>` +
		`<li>Every day needs at least 2 people on Early, 2 on Late and 1 on Night.</li>` +
		`<li>No one works more than 5 shifts in the week.</li>` +
		`<li>The rules apply within this week. The site checks them after every change and refuses a change that would break one.</li></ul>`
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/rota") })
	s.mux.HandleFunc("/rota", func(w http.ResponseWriter, r *http.Request) {
		head := []string{"Person"}
		for d, day := range rotaDays {
			head = append(head, day+" "+rotaDates[d])
		}
		var rows [][]string
		s.mu.Lock()
		for p, name := range rotaPeople {
			row := []string{name}
			for d, day := range rotaDays {
				row = append(row, link("/rota/"+personID(name)+"/"+strings.ToLower(day), g[p][d]))
			}
			rows = append(rows, row)
		}
		s.mu.Unlock()
		body := `<p class="note">Open a shift to change it, or to swap it with someone else's shift that day. Each saved change notifies the people it moves.</p>` +
			table("Shifts, week of 20 April 2026", head, rows) + rules
		page(w, "Plankwell", "Rota: week of 20 April 2026", nav, body)
	})
	for pi, pname := range rotaPeople {
		for di, dname := range rotaDays {
			p, d, name, day := pi, di, pname, dname
			path := "/rota/" + personID(name) + "/" + strings.ToLower(day)
			s.mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
				s.mu.Lock()
				cur := g[p][d]
				var others []string
				for q, other := range rotaPeople {
					if q != p {
						others = append(others, other+" ("+g[q][d]+")")
					}
				}
				s.mu.Unlock()
				var b strings.Builder
				fmt.Fprintf(&b, "<p>%s, %s %s. Now: <strong>%s</strong>.</p>", esc(name), day, rotaDates[d], cur)
				b.WriteString(alert(r))
				b.WriteString(notice(r))
				b.WriteString("<h2>Change this shift</h2>")
				b.WriteString(form(path+"/save", radios("Shift", "shift", rotaShifts, cur), "Save shift"))
				b.WriteString("<h2>Swap with someone</h2>")
				b.WriteString(`<p class="note">Swaps this day's shifts between the two people at once; the rules are checked after both move.</p>`)
				b.WriteString(form(path+"/swap", radios("Swap "+day+" with", "with", others, ""), "Swap shifts"))
				b.WriteString(`<p>` + link("/rota", "Back to the rota") + `</p>`)
				page(w, "Plankwell", name+": "+day+" "+rotaDates[d], nav, b.String())
			})
			// try makes a change, checks the rules and keeps it, or undoes it and says why.
			try := func(change func(), undo func()) string {
				s.mu.Lock()
				defer s.mu.Unlock()
				change()
				if msg := rotaProblem(g); msg != "" {
					undo()
					return msg
				}
				sync()
				return ""
			}
			s.mux.HandleFunc(path+"/save", func(w http.ResponseWriter, r *http.Request) {
				if !posted(w, r) {
					return
				}
				to := r.PostForm.Get("shift")
				fields := map[string]string{"person": name, "day": day, "shift": to}
				valid := false
				for _, x := range rotaShifts {
					valid = valid || x == to
				}
				if !valid {
					fields["error"] = "choose a shift."
					s.event(r, "refused-save", "rota/"+name+"/"+day, fields)
					back(w, r, path+"?error="+url.QueryEscape("choose a shift."))
					return
				}
				var was string
				msg := try(func() { was, g[p][d] = g[p][d], to }, func() { g[p][d] = was })
				fields["from"] = was
				if msg != "" {
					fields["error"] = msg
					s.event(r, "refused-save", "rota/"+name+"/"+day, fields)
					back(w, r, path+"?error="+url.QueryEscape(msg))
					return
				}
				s.event(r, "save", "rota/"+name+"/"+day, fields)
				back(w, r, path+"?saved=Shift+saved")
			})
			s.mux.HandleFunc(path+"/swap", func(w http.ResponseWriter, r *http.Request) {
				if !posted(w, r) {
					return
				}
				with := r.PostForm.Get("with")
				q := -1
				for i, other := range rotaPeople {
					if i != p && (with == other || strings.HasPrefix(with, other+" (")) {
						q = i
					}
				}
				fields := map[string]string{"person": name, "day": day, "with": with}
				if q < 0 {
					fields["error"] = "choose who to swap with."
					s.event(r, "refused-swap", "rota/"+name+"/"+day, fields)
					back(w, r, path+"?error="+url.QueryEscape("choose who to swap with."))
					return
				}
				fields["with"] = rotaPeople[q]
				swap := func() { g[p][d], g[q][d] = g[q][d], g[p][d] }
				if msg := try(swap, swap); msg != "" {
					fields["error"] = msg
					s.event(r, "refused-swap", "rota/"+name+"/"+day, fields)
					back(w, r, path+"?error="+url.QueryEscape(msg))
					return
				}
				s.event(r, "swap", "rota/"+name+"/"+day, fields)
				back(w, r, path+"?saved=Shifts+swapped")
			})
		}
	}
}
