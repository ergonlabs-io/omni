package quillmere

import (
	"net/http"
	"strings"
)

// Plankboard: nine tickets, each with priority, milestone, status and resolution
// radios and a comment.

type ticket struct {
	ID, Title, Priority, Milestone, Status, Resolution string
}

var tickets = []ticket{
	{"PB-101", "Dashboard loads slowly", "P2", "May release", "Open", "None"},
	{"PB-102", "Large exports stall at 99%", "P1", "April release", "In progress", "None"},
	{"PB-104", "Search ignores accents", "P2", "None", "Open", "None"},
	{"PB-107", "Export fails on large files", "P2", "None", "Open", "None"},
	{"PB-109", "Calendar shows the wrong week", "P3", "April release", "Open", "None"},
	{"PB-111", "Export fails on long filenames", "P2", "None", "Open", "None"},
	{"PB-114", "Tooltip text cut off", "P3", "None", "Open", "None"},
	{"PB-116", "Dark mode contrast too low", "P2", "None", "Open", "None"},
	{"PB-118", "Legacy CSV importer", "P3", "None", "Open", "None"},
}

var (
	priorities  = []string{"P1", "P2", "P3"}
	milestones  = []string{"April release", "May release", "None"}
	statuses    = []string{"Open", "In progress", "Closed"}
	resolutions = []string{"None", "Fixed", "Duplicate", "Won't fix"}
)

func mountBoard(s *Site) {
	nav := link("/board", "Tickets")
	for _, t := range tickets {
		k := "ticket/" + t.ID + "/"
		s.set(k+"priority", t.Priority)
		s.set(k+"milestone", t.Milestone)
		s.set(k+"status", t.Status)
		s.set(k+"resolution", t.Resolution)
		s.set(k+"comments", "")
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/board") })
	s.mux.HandleFunc("/board", func(w http.ResponseWriter, r *http.Request) {
		var rows [][]string
		for _, t := range tickets {
			k := "ticket/" + t.ID + "/"
			rows = append(rows, []string{link("/board/ticket/"+t.ID, t.ID), t.Title, s.get(k + "priority"), s.get(k + "milestone"), s.get(k + "status")})
		}
		page(w, "Plankboard", "Tickets", nav, table("", []string{"Ticket", "Title", "Priority", "Milestone", "Status"}, rows))
	})
	for _, tk := range tickets {
		t := tk
		k := "ticket/" + t.ID + "/"
		s.mux.HandleFunc("/board/ticket/"+t.ID, func(w http.ResponseWriter, r *http.Request) {
			var b strings.Builder
			b.WriteString(table(t.ID, []string{"Field", "Value"}, [][]string{
				{"Title", t.Title}, {"Priority", s.get(k + "priority")}, {"Milestone", s.get(k + "milestone")},
				{"Status", s.get(k + "status")}, {"Resolution", s.get(k + "resolution")},
			}))
			if c := s.get(k + "comments"); c != "" {
				b.WriteString("<h2>Comments</h2>")
				for _, line := range strings.Split(c, "\n") {
					b.WriteString(`<div class="msg">` + esc(line) + `</div>`)
				}
			}
			b.WriteString(form("/board/ticket/"+t.ID+"/save",
				radios("Priority", "priority", priorities, s.get(k+"priority"))+
					radios("Milestone", "milestone", milestones, s.get(k+"milestone"))+
					radios("Status", "status", statuses, s.get(k+"status"))+
					radios("Resolution", "resolution", resolutions, s.get(k+"resolution"))+
					field("Add a comment", "comment", ""), "Save ticket"))
			b.WriteString(notice(r))
			page(w, "Plankboard", t.ID+": "+t.Title, nav, b.String())
		})
		s.mux.HandleFunc("/board/ticket/"+t.ID+"/save", func(w http.ResponseWriter, r *http.Request) {
			if !posted(w, r) {
				return
			}
			changed := map[string]string{}
			for _, f := range []string{"priority", "milestone", "status", "resolution"} {
				if v := r.PostForm.Get(f); v != "" && v != s.get(k+f) {
					s.set(k+f, v)
					changed[f] = v
				}
			}
			if c := strings.TrimSpace(r.PostForm.Get("comment")); c != "" {
				was := s.get(k + "comments")
				if was != "" {
					was += "\n"
				}
				s.set(k+"comments", was+c)
				changed["comment"] = c
			}
			if len(changed) > 0 {
				s.event(r, "ticket-save", "ticket/"+t.ID, changed)
			}
			back(w, r, "/board/ticket/"+t.ID+"?saved=Ticket+saved")
		})
	}
}
