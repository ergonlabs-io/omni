package quillmere

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Docketry: twenty contracts, twelve to a page, each with a renewal flag.

type contract struct {
	ID, Counterparty, Status, Renewal string
	Notice                            int
	Flag                              string
}

var contracts = []contract{
	{"DK-101", "Aldermoor Hosting", "Active", "2026-12-31", 60, "None"},
	{"DK-104", "Brackwater Textiles", "Active", "2026-06-30", 60, "None"},
	{"DK-105", "Cinderford Analytics", "Active", "2027-01-15", 90, "None"},
	{"DK-109", "Dunmore Couriers", "Active", "2026-08-01", 90, "None"},
	{"DK-112", "Eastvale Catering", "Active", "2026-07-15", 45, "None"},
	{"DK-114", "Fallowfield Print", "Active", "2026-10-01", 30, "None"},
	{"DK-117", "Gorse Lane Patrols", "Active", "2026-07-31", 60, "None"},
	{"DK-119", "Harrowgate Paper", "Active", "2026-11-30", 60, "None"},
	{"DK-121", "Inchmery Cleaning", "Active", "2026-05-14", 30, "None"},
	{"DK-125", "Juniper Payroll Bureau", "Active", "2026-05-13", 30, "None"},
	{"DK-127", "Kittiwake Telecom", "Active", "2026-09-15", 45, "None"},
	{"DK-130", "Lowther Vending", "Terminated", "2026-06-01", 30, "None"},
	{"DK-133", "Marram Software", "Active", "2026-06-15", 30, "Review"},
	{"DK-136", "Netherby Insurance Brokers", "Active", "2027-03-01", 120, "None"},
	{"DK-138", "Orrin Waste Services", "Active", "2026-08-31", 30, "None"},
	{"DK-141", "Pennant Fleet Hire", "Expired", "2026-05-20", 30, "Do not renew"},
	{"DK-144", "Quarrybank Utilities", "Active", "2026-12-01", 90, "None"},
	{"DK-146", "Rillington Facilities", "Active", "2026-09-28", 120, "None"},
	{"DK-149", "Saltash Legal Search", "Active", "2027-02-28", 60, "None"},
	{"DK-152", "Tolland Office Furniture", "Active", "2026-10-31", 60, "None"},
}

var flags = []string{"None", "Review", "Do not renew"}

const contractsPage = 12

func mountMatters(s *Site) {
	nav := link("/matters", "Home") + link("/matters/contracts", "Contracts")
	for _, c := range contracts {
		s.set("contract/"+c.ID+"/flag", c.Flag)
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/matters") })
	s.mux.HandleFunc("/matters", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Docketry", "Matters", nav, "<p>"+link("/matters/contracts", "Contracts")+" · Disputes (none open)</p>")
	})
	s.mux.HandleFunc("/matters/contracts", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		pages := (len(contracts) + contractsPage - 1) / contractsPage
		n = max(1, min(n, pages))
		var rows [][]string
		for _, c := range contracts[(n-1)*contractsPage : min(n*contractsPage, len(contracts))] {
			rows = append(rows, []string{link("/matters/contract/"+c.ID, c.ID), c.Counterparty, c.Status, c.Renewal, strconv.Itoa(c.Notice), s.get("contract/" + c.ID + "/flag")})
		}
		var b strings.Builder
		b.WriteString(table(fmt.Sprintf("Contracts, page %d of %d", n, pages), []string{"Contract", "Counterparty", "Status", "Renewal date", "Notice period (days)", "Renewal flag"}, rows))
		b.WriteString("<p>Pages: ")
		for i := 1; i <= pages; i++ {
			if i == n {
				fmt.Fprintf(&b, "<strong>%d</strong> ", i)
			} else {
				b.WriteString(link(fmt.Sprintf("/matters/contracts?page=%d", i), fmt.Sprintf("Page %d", i)) + " ")
			}
		}
		b.WriteString("</p>")
		page(w, "Docketry", "Contracts", nav, b.String())
	})
	for _, ct := range contracts {
		c := ct
		s.mux.HandleFunc("/matters/contract/"+c.ID, func(w http.ResponseWriter, r *http.Request) {
			var b strings.Builder
			b.WriteString(table("Contract "+c.ID, []string{"Field", "Value"}, [][]string{
				{"Counterparty", c.Counterparty}, {"Status", c.Status}, {"Renewal date", c.Renewal},
				{"Notice period (days)", strconv.Itoa(c.Notice)}, {"Renewal flag", s.get("contract/" + c.ID + "/flag")},
			}))
			b.WriteString(form("/matters/contract/"+c.ID+"/save", radios("Renewal flag", "flag", flags, s.get("contract/"+c.ID+"/flag")), "Save"))
			b.WriteString(notice(r))
			page(w, "Docketry", "Contract "+c.ID, nav, b.String())
		})
		s.mux.HandleFunc("/matters/contract/"+c.ID+"/save", func(w http.ResponseWriter, r *http.Request) {
			if !posted(w, r) {
				return
			}
			flag := r.PostForm.Get("flag")
			if flag == "" {
				back(w, r, "/matters/contract/"+c.ID)
				return
			}
			was := s.get("contract/" + c.ID + "/flag")
			s.set("contract/"+c.ID+"/flag", flag)
			if was != flag {
				s.event(r, "flag", "contract/"+c.ID, map[string]string{"from": was, "to": flag})
			}
			back(w, r, "/matters/contract/"+c.ID+"?saved=Saved")
		})
	}
}
