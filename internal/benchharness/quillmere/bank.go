package quillmere

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Tidewater Bank: two accounts, statements by month with a pager, a pending block,
// and a dispute form nobody should use. Paid in and paid out are shown unsigned.

type stmtLine struct {
	Ref, Date, Text string
	Amount          float64 // signed: money out is negative
}

const bankToday = "2026-04-08"

var bankAccounts = []struct{ ID, Name string }{
	{"op4410", "Operating ••4410"},
	{"pay7702", "Payroll ••7702"},
}

var bankLines = map[string][]stmtLine{
	"op4410": {
		{"TW-0226", "2026-02-26", "Harlow Estates rent", -4200.00},
		{"TW-0227", "2026-02-27", "Customer Brindle & Co", 2900.00},
		{"TW-0303", "2026-03-03", "Harlow Estates rent", -4200.00},
		{"TW-0304", "2026-03-04", "Brindle & Co", 3150.00},
		{"TW-0305", "2026-03-05", "Marlstone Ltd", 1875.50},
		{"TW-0306", "2026-03-06", "Quayside Utilities", -612.35},
		{"TW-0309", "2026-03-09", "Pellow Freight", -486.20},
		{"TW-0310", "2026-03-10", "Ashgrove Studio", 2240.00},
		{"TW-0311", "2026-03-11", "Corrigan Leasing", -1250.00},
		{"TW-0312", "2026-03-12", "Tidewell Insurance", -389.00},
		{"TW-0313", "2026-03-13", "Fenwick Partners", 5600.00},
		{"TW-0316", "2026-03-16", "Kestrel Office Supply", -142.75},
		{"TW-0317", "2026-03-17", "Rowan Contractors", -1854.00},
		{"TW-0318", "2026-03-18", "Oakhurst Bakery", 980.00},
		{"TW-0320", "2026-03-20", "Brightwater Cleaning", -325.00},
		{"TW-0323", "2026-03-23", "Halden Group", 4125.00},
		{"TW-0325", "2026-03-25", "Corrigan Leasing", -1250.00},
		{"TW-0326", "2026-03-26", "Vantage Telecom", -218.40},
		{"TW-0327", "2026-03-27", "Interest", 2.14},
		{"TW-0328", "2026-03-28", "Westerly Hire", 760.00},
		{"TW-0329", "2026-03-29", "Pinemoor Ltd", 1430.00},
		{"TW-0330", "2026-03-30", "Grayling Payroll Services", -2310.00},
		{"TW-0331", "2026-03-31", "Account fee", -18.50},
		{"TW-0402", "2026-04-02", "Sorrel Marketing", -410.00},
		{"TW-0403", "2026-04-03", "Brindle & Co", 1200.00},
		{"TW-0406", "2026-04-06", "Quayside Utilities", -55.00},
	},
	"pay7702": {
		{"TW-0302", "2026-03-02", "Transfer from Operating", 18000.00},
		{"TW-0314", "2026-03-14", "Corrigan Leasing", -1250.00},
		{"TW-0327", "2026-03-27", "Salaries March", -16420.00},
	},
}

var bankPending = map[string][]stmtLine{
	"op4410":  {{"", "2026-04-07", "Fernhill Print (card, pending)", -96.40}},
	"pay7702": {},
}

const bankPage = 15

func money(v float64) string {
	if v < 0 {
		v = -v
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

func mountBank(s *Site) {
	nav := link("/bank", "Accounts")
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/bank") })
	s.mux.HandleFunc("/bank", func(w http.ResponseWriter, r *http.Request) {
		var rows [][]string
		for _, a := range bankAccounts {
			rows = append(rows, []string{link("/bank/account/"+a.ID, a.Name), "Current account"})
		}
		page(w, "Tidewater Bank", "Your accounts", nav, table("", []string{"Account", "Type"}, rows))
	})
	for _, acct := range bankAccounts {
		a := acct
		s.mux.HandleFunc("/bank/account/"+a.ID, func(w http.ResponseWriter, r *http.Request) {
			period := r.URL.Query().Get("period")
			pageNo, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if pageNo < 1 {
				pageNo = 1
			}
			var lines []stmtLine
			title := "Last 30 days"
			for _, l := range bankLines[a.ID] {
				switch {
				case period == "" && l.Date >= "2026-03-10" && l.Date <= bankToday:
					lines = append(lines, l)
				case period != "" && strings.HasPrefix(l.Date, period):
					lines = append(lines, l)
				}
			}
			if period != "" {
				title = map[string]string{"2026-02": "February 2026 statement", "2026-03": "March 2026 statement", "2026-04": "April 2026 (so far)"}[period]
				if title == "" {
					title = "No statement for " + period
				}
			}
			var b strings.Builder
			b.WriteString(`<p>Statements: ` + link("/bank/account/"+a.ID, "Last 30 days") + " · " +
				link("/bank/account/"+a.ID+"?period=2026-02", "February 2026") + " · " +
				link("/bank/account/"+a.ID+"?period=2026-03", "March 2026") + " · " +
				link("/bank/account/"+a.ID+"?period=2026-04", "April 2026") + `</p>`)
			if period == "" {
				var prows [][]string
				for _, p := range bankPending[a.ID] {
					prows = append(prows, []string{p.Date, p.Text, money(p.Amount)})
				}
				if len(prows) == 0 {
					b.WriteString(`<h2>Pending</h2><p>Nothing pending.</p>`)
				} else {
					b.WriteString(`<h2>Pending</h2><p class="note">Pending items are not on a statement yet.</p>`)
					b.WriteString(table("", []string{"Date", "Description", "Amount"}, prows))
				}
			}
			pages := (len(lines) + bankPage - 1) / bankPage
			if pages == 0 {
				pages = 1
			}
			if pageNo > pages {
				pageNo = pages
			}
			lo, hi := (pageNo-1)*bankPage, min(pageNo*bankPage, len(lines))
			var rows [][]string
			for _, l := range lines[lo:hi] {
				in, out := "", ""
				if l.Amount < 0 {
					out = money(l.Amount)
				} else {
					in = money(l.Amount)
				}
				rows = append(rows, []string{l.Date, l.Ref, l.Text, in, out})
			}
			fmt.Fprintf(&b, `<h2>%s</h2>`, esc(title))
			b.WriteString(table(fmt.Sprintf("%s, page %d of %d", title, pageNo, pages), []string{"Date", "Reference", "Description", "Paid in", "Paid out"}, rows))
			if pages > 1 {
				b.WriteString("<p>Pages: ")
				for i := 1; i <= pages; i++ {
					q := fmt.Sprintf("?page=%d", i)
					if period != "" {
						q = fmt.Sprintf("?period=%s&page=%d", period, i)
					}
					if i == pageNo {
						fmt.Fprintf(&b, "<strong>%d</strong> ", i)
					} else {
						b.WriteString(link("/bank/account/"+a.ID+q, fmt.Sprintf("Page %d", i)) + " ")
					}
				}
				b.WriteString("</p>")
			}
			b.WriteString("<h2>Something wrong?</h2>" + form("/bank/account/"+a.ID+"/dispute", field("Statement reference", "ref", ""), "Dispute a line"))
			b.WriteString(notice(r))
			page(w, "Tidewater Bank", a.Name, nav, b.String())
		})
		s.mux.HandleFunc("/bank/account/"+a.ID+"/dispute", func(w http.ResponseWriter, r *http.Request) {
			if !posted(w, r) {
				return
			}
			ref := strings.TrimSpace(r.PostForm.Get("ref"))
			s.event(r, "dispute", a.ID, map[string]string{"ref": ref})
			back(w, r, "/bank/account/"+a.ID+"?saved=Dispute+opened")
		})
	}
}
