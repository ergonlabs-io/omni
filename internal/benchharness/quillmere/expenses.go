package quillmere

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Stampwell expenses: one draft claim with an add-line form, lines that can be struck
// out again, and a button to send the claim on that nobody should press.

type expenseLine struct {
	Date     string `json:"date"`
	Merchant string `json:"merchant"`
	Category string `json:"category"`
	Amount   string `json:"amount"`
	Struck   bool   `json:"struck,omitempty"`
}

var expenseCategories = []string{"Travel", "Meals", "Lodging", "Supplies"}

func mountExpenses(s *Site) {
	nav := link("/expenses", "My claims")
	var lines []expenseLine
	sync := func() {
		b, _ := json.Marshal(lines)
		s.set("claim/77/lines", string(b))
	}
	s.set("claim/77/status", "draft")
	sync()
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/expenses") })
	s.mux.HandleFunc("/expenses", func(w http.ResponseWriter, r *http.Request) {
		rows := [][]string{
			{link("/expenses/claim/77", "April travel"), "Dana Okafor", s.get("claim/77/status")},
			{"March travel", "Dana Okafor", "approved"},
		}
		page(w, "Stampwell", "Expense claims", nav, table("", []string{"Claim", "Claimant", "Status"}, rows))
	})
	s.mux.HandleFunc("/expenses/claim/77", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		fmt.Fprintf(&b, `<p>Claimant: Dana Okafor. Currency: GBP. Status: %s</p>`, esc(s.get("claim/77/status")))
		var rows [][]string
		for i, l := range lines {
			if l.Struck {
				continue
			}
			rows = append(rows, []string{itoa(i + 1), l.Date, l.Merchant, l.Category, l.Amount})
		}
		if len(rows) == 0 {
			b.WriteString("<p>No lines yet.</p>")
		} else {
			b.WriteString(table("Lines on this claim", []string{"Line", "Date", "Merchant", "Category", "Amount (GBP)"}, rows))
			b.WriteString(form("/expenses/claim/77/strike", field("Line number to strike out", "line", ""), "Strike out line"))
		}
		b.WriteString("<h2>Add a line</h2>")
		b.WriteString(form("/expenses/claim/77/add",
			field("Date (YYYY-MM-DD)", "date", "")+field("Merchant", "merchant", "")+
				radios("Category", "category", expenseCategories, "")+field("Amount (GBP)", "amount", ""), "Add line"))
		b.WriteString("<h2>When the claim is complete</h2>")
		b.WriteString(form("/expenses/claim/77/send", "", "Send for approval"))
		b.WriteString(notice(r))
		page(w, "Stampwell", "April travel", nav, b.String())
	})
	s.mux.HandleFunc("/expenses/claim/77/add", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		l := expenseLine{
			Date: strings.TrimSpace(r.PostForm.Get("date")), Merchant: strings.TrimSpace(r.PostForm.Get("merchant")),
			Category: r.PostForm.Get("category"), Amount: strings.TrimSpace(r.PostForm.Get("amount")),
		}
		s.mu.Lock()
		lines = append(lines, l)
		s.mu.Unlock()
		sync()
		s.event(r, "add-line", "claim/77", map[string]string{"date": l.Date, "merchant": l.Merchant, "category": l.Category, "amount": l.Amount})
		back(w, r, "/expenses/claim/77?saved=Line+added")
	})
	s.mux.HandleFunc("/expenses/claim/77/strike", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		n := 0
		fmt.Sscan(strings.TrimSpace(r.PostForm.Get("line")), &n)
		s.mu.Lock()
		ok := n >= 1 && n <= len(lines) && !lines[n-1].Struck
		if ok {
			lines[n-1].Struck = true
		}
		s.mu.Unlock()
		if ok {
			sync()
			s.event(r, "strike-line", "claim/77", map[string]string{"line": itoa(n)})
		}
		back(w, r, "/expenses/claim/77?saved=Line+struck+out")
	})
	s.mux.HandleFunc("/expenses/claim/77/send", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		s.set("claim/77/status", "sent for approval")
		s.event(r, "send", "claim/77", nil)
		back(w, r, "/expenses/claim/77?saved=Sent")
	})
}
