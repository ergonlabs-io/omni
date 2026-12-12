package quillmere

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Ferncastle Wholesale: an order archive filtered by status and paged ten at a time
// (open orders by default), order pages that carry amendments, a paged list of
// credit notes, and a form for the month's sales commission by rep.

type fwOrder struct {
	ID, Ordered, Customer, Rep, Status, Shipped, Total, Amended, AmendedOn string
}

type fwCredit struct {
	ID, Date, Order, Amount, Reason string
}

var fwReps = []string{"Amara Diallo", "Bruno Keller", "Chen Wei", "Dorota Nowak", "Emeka Obi"}

const ordersPage, creditsPage = 10, 8

// thousands writes 1234.5 as 1,234.50.
func thousands(v string) string {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return v
	}
	s := strconv.FormatFloat(f, 'f', 2, 64)
	whole, cents, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String() + "." + cents
}

// pager is the "Page n of m" line and its links, for a list at base (which may have a query).
func pager(base string, n, pages int) string {
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	out := fmt.Sprintf("<p>Page %d of %d. ", n, pages)
	if n > 1 {
		out += link(base+sep+"page="+itoa(n-1), "Previous page") + " "
	}
	if n < pages {
		out += link(base+sep+"page="+itoa(n+1), "Next page")
	}
	return out + "</p>"
}

func pageOf(r *http.Request, total, per int) (int, int) {
	pages := max(1, (total+per-1)/per)
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	return min(max(n, 1), pages), pages
}

var (
	amountShape   = regexp.MustCompile(`^\d+(\.\d{1,2})?$`)
	commaThousand = regexp.MustCompile(`^\d{1,3}(,\d{3})+(\.\d{1,2})?$`)
	commaDecimal  = regexp.MustCompile(`^\d+,\d{1,2}$`)
)

// readAmount reads an amount as a person might type it: 1,234.5, €1234.50,
// 1234.50 EUR, or with a decimal comma, 1234,50. It gives two decimals.
func readAmount(v string) (string, bool) {
	v = strings.NewReplacer("€", "", "EUR", "", "eur", "", " ", "").Replace(strings.TrimSpace(v))
	switch {
	case commaThousand.MatchString(v):
		v = strings.ReplaceAll(v, ",", "")
	case commaDecimal.MatchString(v):
		v = strings.Replace(v, ",", ".", 1)
	}
	if !amountShape.MatchString(v) {
		return "", false
	}
	f, _ := strconv.ParseFloat(v, 64)
	return strconv.FormatFloat(f, 'f', 2, 64), true
}

func mountOrders(s *Site) {
	nav := link("/orders", "Orders") + link("/orders/credit-notes", "Credit notes") + link("/commission/2026-03", "Commission: March 2026")
	for _, r := range fwReps {
		s.set("commission/2026-03/"+r, "")
	}
	s.set("commission/2026-03/status", "Not saved")
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/orders") })
	filters := []struct{ key, text, status string }{
		{"open", "Open orders", "Open"}, {"shipped", "Shipped orders", "Shipped"}, {"cancelled", "Cancelled orders", "Cancelled"}, {"all", "All orders", ""},
	}
	s.mux.HandleFunc("/orders", func(w http.ResponseWriter, r *http.Request) {
		f := filters[0]
		for _, x := range filters {
			if r.URL.Query().Get("status") == x.key {
				f = x
			}
		}
		var shown []fwOrder
		for _, o := range fwOrders {
			if f.status == "" || o.Status == f.status {
				shown = append(shown, o)
			}
		}
		n, pages := pageOf(r, len(shown), ordersPage)
		var rows [][]string
		for _, o := range shown[min((n-1)*ordersPage, len(shown)):min(n*ordersPage, len(shown))] {
			note := "—"
			if o.Amended != "" {
				note = "Amended " + o.AmendedOn + ": see order"
			}
			rows = append(rows, []string{link("/orders/"+o.ID, o.ID), o.Ordered, o.Customer, o.Rep, o.Status, orDash(o.Shipped), thousands(o.Total), note})
		}
		var b strings.Builder
		b.WriteString("<p>Show: ")
		for _, x := range filters {
			b.WriteString(link("/orders?status="+x.key, x.text) + " ")
		}
		fmt.Fprintf(&b, "</p><p><strong>Showing: %s</strong> (%d), by order number.</p>", esc(f.text), len(shown))
		b.WriteString(table("Orders", []string{"Order", "Ordered", "Customer", "Rep", "Status", "Shipped", "Total at order (EUR)", "Notes"}, rows))
		b.WriteString(pager("/orders?status="+f.key, n, pages))
		page(w, "Ferncastle Wholesale", "Orders", nav, b.String())
	})
	for _, order := range fwOrders {
		o := order
		s.mux.HandleFunc("/orders/"+o.ID, func(w http.ResponseWriter, r *http.Request) {
			rows := [][]string{{"Order", o.ID}, {"Ordered", o.Ordered}, {"Customer", o.Customer}, {"Rep", o.Rep}, {"Status", o.Status},
				{"Shipped", orDash(o.Shipped)}, {"Total at order (EUR)", thousands(o.Total)}}
			if o.Amended != "" {
				rows = append(rows, []string{"Amended on", o.AmendedOn}, []string{"Amended total (EUR)", thousands(o.Amended)})
			}
			var credits [][]string
			for _, c := range fwCredits {
				if c.Order == o.ID {
					credits = append(credits, []string{c.ID, c.Date, thousands(c.Amount), c.Reason})
				}
			}
			body := table("Order "+o.ID, []string{"Field", "Value"}, rows)
			if credits != nil {
				body += table("Credit notes on this order", []string{"Credit note", "Date", "Amount (EUR)", "Reason"}, credits)
			}
			page(w, "Ferncastle Wholesale", "Order "+o.ID, nav, body)
		})
	}
	s.mux.HandleFunc("/orders/credit-notes", func(w http.ResponseWriter, r *http.Request) {
		n, pages := pageOf(r, len(fwCredits), creditsPage)
		var rows [][]string
		for _, c := range fwCredits[(n-1)*creditsPage : min(n*creditsPage, len(fwCredits))] {
			rows = append(rows, []string{c.ID, c.Date, link("/orders/"+c.Order, c.Order), thousands(c.Amount), c.Reason})
		}
		body := `<p class="note">Credit notes by date. A credit note reduces what the order brought in.</p>` +
			table("Credit notes", []string{"Credit note", "Date", "Order", "Amount (EUR)", "Reason"}, rows) + pager("/orders/credit-notes", n, pages)
		page(w, "Ferncastle Wholesale", "Credit notes", nav, body)
	})
	s.mux.HandleFunc("/commission/2026-03", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		fmt.Fprintf(&b, "<p>Sales commission for March 2026, in EUR. Status: %s.</p>", esc(s.get("commission/2026-03/status")))
		b.WriteString(alert(r))
		b.WriteString(notice(r))
		var inner strings.Builder
		for i, rep := range fwReps {
			inner.WriteString(field("Commission for "+rep+" (EUR)", "c"+itoa(i), s.get("commission/2026-03/"+rep)))
		}
		b.WriteString(form("/commission/2026-03/save", inner.String(), "Save commissions"))
		page(w, "Ferncastle Wholesale", "Commission: March 2026", nav, b.String())
	})
	s.mux.HandleFunc("/commission/2026-03/save", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		got, raw := map[string]string{}, map[string]string{}
		var bad []string
		for i, rep := range fwReps {
			v := r.PostForm.Get("c" + itoa(i))
			raw[rep] = v
			a, ok := readAmount(v)
			if !ok {
				bad = append(bad, rep)
			}
			got[rep] = a
		}
		if bad != nil {
			s.event(r, "refused-save", "commission/2026-03", raw)
			back(w, r, "/commission/2026-03?error="+url.QueryEscape("enter an amount in EUR for "+strings.Join(bad, ", ")+", such as 1234.56. Nothing was saved."))
			return
		}
		for rep, a := range got {
			s.set("commission/2026-03/"+rep, a)
		}
		s.set("commission/2026-03/status", "Saved")
		s.event(r, "save", "commission/2026-03", raw)
		back(w, r, "/commission/2026-03?saved=Commissions+saved")
	})
}

// Generated for b10 (seed 20260412): made-up orders and credit notes.
var fwOrders = []fwOrder{
	{"FW-2601", "2026-02-09", "Bellmoor Hotels", "Bruno Keller", "Shipped", "2026-02-15", "357.07", "", ""},
	{"FW-2602", "2026-02-09", "Garrow Builders", "Bruno Keller", "Shipped", "2026-02-14", "684.98", "", ""},
	{"FW-2603", "2026-02-10", "Dunmore Clinics", "Chen Wei", "Shipped", "2026-02-18", "186.94", "", ""},
	{"FW-2604", "2026-02-10", "Hythe Marine", "Bruno Keller", "Shipped", "2026-02-11", "2442.37", "", ""},
	{"FW-2605", "2026-02-11", "Ashgrove Joinery", "Amara Diallo", "Shipped", "2026-02-13", "926.03", "", ""},
	{"FW-2606", "2026-02-12", "Fallow Bakeries", "Amara Diallo", "Shipped", "2026-02-17", "434.6", "", ""},
	{"FW-2607", "2026-02-12", "Bellmoor Hotels", "Dorota Nowak", "Shipped", "2026-02-18", "1831.23", "", ""},
	{"FW-2608", "2026-02-13", "Elmfield Schools", "Amara Diallo", "Shipped", "2026-02-19", "687.65", "", ""},
	{"FW-2609", "2026-02-14", "Dunmore Clinics", "Chen Wei", "Shipped", "2026-02-19", "614.72", "", ""},
	{"FW-2610", "2026-02-14", "Elmfield Schools", "Amara Diallo", "Shipped", "2026-02-15", "1031.05", "", ""},
	{"FW-2611", "2026-02-15", "Elmfield Schools", "Amara Diallo", "Shipped", "2026-02-22", "4412.67", "", ""},
	{"FW-2612", "2026-02-16", "Lowther Gyms", "Dorota Nowak", "Shipped", "2026-02-20", "738.07", "", ""},
	{"FW-2613", "2026-02-16", "Bellmoor Hotels", "Dorota Nowak", "Shipped", "2026-02-25", "3656.96", "", ""},
	{"FW-2614", "2026-02-17", "Hythe Marine", "Bruno Keller", "Cancelled", "", "1631.86", "1688.01", "2026-02-18"},
	{"FW-2615", "2026-02-18", "Kestrel Labs", "Dorota Nowak", "Shipped", "2026-02-21", "4752.34", "", ""},
	{"FW-2616", "2026-02-18", "Calder Print", "Amara Diallo", "Shipped", "2026-02-23", "4458.06", "", ""},
	{"FW-2617", "2026-02-19", "Inchcape Dental", "Amara Diallo", "Shipped", "2026-02-26", "939.3", "", ""},
	{"FW-2618", "2026-02-20", "Juniper Cafes", "Chen Wei", "Shipped", "2026-02-25", "4750.71", "", ""},
	{"FW-2619", "2026-02-20", "Lowther Gyms", "Amara Diallo", "Shipped", "2026-02-27", "4612.42", "", ""},
	{"FW-2620", "2026-02-21", "Juniper Cafes", "Chen Wei", "Shipped", "2026-02-23", "1906.79", "", ""},
	{"FW-2621", "2026-02-22", "Hythe Marine", "Dorota Nowak", "Cancelled", "", "3656.88", "", ""},
	{"FW-2622", "2026-02-22", "Bellmoor Hotels", "Chen Wei", "Shipped", "2026-02-28", "512.27", "", ""},
	{"FW-2623", "2026-02-23", "Elmfield Schools", "Bruno Keller", "Shipped", "2026-02-27", "1629.83", "", ""},
	{"FW-2624", "2026-02-24", "Kestrel Labs", "Dorota Nowak", "Shipped", "2026-03-03", "4157.9", "", ""},
	{"FW-2625", "2026-02-24", "Hythe Marine", "Bruno Keller", "Cancelled", "", "4384.01", "", ""},
	{"FW-2626", "2026-02-25", "Elmfield Schools", "Bruno Keller", "Shipped", "2026-02-28", "4218.36", "", ""},
	{"FW-2627", "2026-02-25", "Garrow Builders", "Chen Wei", "Shipped", "2026-03-01", "591.79", "", ""},
	{"FW-2628", "2026-02-26", "Hythe Marine", "Bruno Keller", "Shipped", "2026-03-02", "1037.41", "575.83", "2026-02-27"},
	{"FW-2629", "2026-02-27", "Garrow Builders", "Bruno Keller", "Shipped", "2026-03-08", "4319.54", "", ""},
	{"FW-2630", "2026-02-27", "Fallow Bakeries", "Dorota Nowak", "Cancelled", "", "4335.57", "", ""},
	{"FW-2631", "2026-02-28", "Garrow Builders", "Chen Wei", "Cancelled", "", "4779.95", "", ""},
	{"FW-2632", "2026-03-01", "Lowther Gyms", "Bruno Keller", "Cancelled", "", "4501.8", "", ""},
	{"FW-2633", "2026-03-01", "Bellmoor Hotels", "Bruno Keller", "Shipped", "2026-03-02", "3688.03", "", ""},
	{"FW-2634", "2026-03-02", "Juniper Cafes", "Dorota Nowak", "Shipped", "2026-03-03", "1603.26", "", ""},
	{"FW-2635", "2026-03-03", "Juniper Cafes", "Bruno Keller", "Shipped", "2026-03-12", "467.59", "", ""},
	{"FW-2636", "2026-03-03", "Dunmore Clinics", "Dorota Nowak", "Shipped", "2026-03-07", "2125.78", "", ""},
	{"FW-2637", "2026-03-04", "Bellmoor Hotels", "Bruno Keller", "Shipped", "2026-03-07", "2777.43", "", ""},
	{"FW-2638", "2026-03-05", "Ashgrove Joinery", "Amara Diallo", "Shipped", "2026-03-12", "1816.98", "", ""},
	{"FW-2639", "2026-03-05", "Dunmore Clinics", "Dorota Nowak", "Shipped", "2026-03-12", "957.78", "", ""},
	{"FW-2640", "2026-03-06", "Calder Print", "Amara Diallo", "Shipped", "2026-03-14", "3747.92", "", ""},
	{"FW-2641", "2026-03-07", "Lowther Gyms", "Dorota Nowak", "Shipped", "2026-03-10", "2937.13", "3325.56", "2026-03-08"},
	{"FW-2642", "2026-03-07", "Juniper Cafes", "Amara Diallo", "Shipped", "2026-03-15", "993.86", "621.97", "2026-03-08"},
	{"FW-2643", "2026-03-08", "Inchcape Dental", "Amara Diallo", "Cancelled", "", "836.77", "", ""},
	{"FW-2644", "2026-03-09", "Kestrel Labs", "Dorota Nowak", "Shipped", "2026-03-14", "2664.11", "", ""},
	{"FW-2645", "2026-03-09", "Hythe Marine", "Dorota Nowak", "Cancelled", "", "1036.93", "", ""},
	{"FW-2646", "2026-03-10", "Ashgrove Joinery", "Amara Diallo", "Cancelled", "", "4067.6", "", ""},
	{"FW-2647", "2026-03-11", "Calder Print", "Bruno Keller", "Shipped", "2026-03-18", "4023.51", "4029.71", "2026-03-12"},
	{"FW-2648", "2026-03-11", "Inchcape Dental", "Bruno Keller", "Shipped", "2026-03-19", "602.3", "", ""},
	{"FW-2649", "2026-03-12", "Kestrel Labs", "Chen Wei", "Cancelled", "", "3308.22", "", ""},
	{"FW-2650", "2026-03-12", "Ashgrove Joinery", "Amara Diallo", "Shipped", "2026-03-21", "1423.03", "884.62", "2026-03-13"},
	{"FW-2651", "2026-03-13", "Juniper Cafes", "Dorota Nowak", "Shipped", "2026-03-16", "4544.32", "", ""},
	{"FW-2652", "2026-03-14", "Lowther Gyms", "Dorota Nowak", "Cancelled", "", "4685.06", "", ""},
	{"FW-2653", "2026-03-14", "Elmfield Schools", "Bruno Keller", "Cancelled", "", "3406.52", "", ""},
	{"FW-2654", "2026-03-15", "Calder Print", "Bruno Keller", "Shipped", "2026-03-16", "4310.98", "", ""},
	{"FW-2655", "2026-03-16", "Lowther Gyms", "Chen Wei", "Shipped", "2026-03-20", "1293.48", "", ""},
	{"FW-2656", "2026-03-16", "Ashgrove Joinery", "Bruno Keller", "Shipped", "2026-03-24", "2887.23", "", ""},
	{"FW-2657", "2026-03-17", "Dunmore Clinics", "Bruno Keller", "Shipped", "2026-03-23", "2717.48", "", ""},
	{"FW-2658", "2026-03-18", "Calder Print", "Amara Diallo", "Cancelled", "", "1146.91", "", ""},
	{"FW-2659", "2026-03-18", "Fallow Bakeries", "Dorota Nowak", "Shipped", "2026-03-27", "2441.28", "", ""},
	{"FW-2660", "2026-03-19", "Fallow Bakeries", "Chen Wei", "Shipped", "2026-03-26", "1755.68", "", ""},
	{"FW-2661", "2026-03-20", "Inchcape Dental", "Amara Diallo", "Shipped", "2026-03-22", "3707.19", "", ""},
	{"FW-2662", "2026-03-20", "Ashgrove Joinery", "Chen Wei", "Shipped", "2026-03-27", "3132.19", "", ""},
	{"FW-2663", "2026-03-21", "Dunmore Clinics", "Dorota Nowak", "Shipped", "2026-03-30", "1636.7", "", ""},
	{"FW-2664", "2026-03-22", "Bellmoor Hotels", "Amara Diallo", "Shipped", "2026-03-27", "4019.61", "", ""},
	{"FW-2665", "2026-03-22", "Fallow Bakeries", "Chen Wei", "Shipped", "2026-03-29", "3427.82", "", ""},
	{"FW-2666", "2026-03-23", "Kestrel Labs", "Dorota Nowak", "Shipped", "2026-03-26", "2907.9", "", ""},
	{"FW-2667", "2026-03-24", "Inchcape Dental", "Amara Diallo", "Shipped", "2026-03-29", "4443.25", "3934.19", "2026-03-25"},
	{"FW-2668", "2026-03-24", "Juniper Cafes", "Chen Wei", "Shipped", "2026-04-02", "1779.4", "1899.63", "2026-03-25"},
	{"FW-2669", "2026-03-25", "Inchcape Dental", "Chen Wei", "Shipped", "2026-03-28", "4048.32", "", ""},
	{"FW-2670", "2026-03-26", "Fallow Bakeries", "Bruno Keller", "Shipped", "2026-04-04", "4663", "", ""},
	{"FW-2671", "2026-03-26", "Ashgrove Joinery", "Chen Wei", "Shipped", "2026-04-02", "2887.87", "", ""},
	{"FW-2672", "2026-03-27", "Fallow Bakeries", "Chen Wei", "Shipped", "2026-04-03", "1351.79", "", ""},
	{"FW-2673", "2026-03-27", "Inchcape Dental", "Bruno Keller", "Shipped", "2026-04-02", "1086.41", "", ""},
	{"FW-2674", "2026-03-28", "Bellmoor Hotels", "Bruno Keller", "Shipped", "2026-04-01", "826.82", "", ""},
	{"FW-2675", "2026-03-29", "Lowther Gyms", "Bruno Keller", "Cancelled", "", "1161.07", "", ""},
	{"FW-2676", "2026-03-29", "Elmfield Schools", "Dorota Nowak", "Shipped", "2026-04-05", "2260.98", "", ""},
	{"FW-2677", "2026-03-30", "Kestrel Labs", "Amara Diallo", "Shipped", "2026-04-01", "2576.35", "", ""},
	{"FW-2678", "2026-03-31", "Kestrel Labs", "Chen Wei", "Shipped", "2026-04-05", "1920.8", "", ""},
	{"FW-2679", "2026-03-31", "Ashgrove Joinery", "Dorota Nowak", "Shipped", "2026-04-09", "2027.45", "", ""},
	{"FW-2680", "2026-04-01", "Ashgrove Joinery", "Emeka Obi", "Shipped", "2026-04-05", "3596.87", "", ""},
	{"FW-2681", "2026-04-02", "Fallow Bakeries", "Chen Wei", "Shipped", "2026-04-04", "1137.5", "", ""},
	{"FW-2682", "2026-04-02", "Lowther Gyms", "Emeka Obi", "Open", "", "4727.13", "", ""},
	{"FW-2683", "2026-04-03", "Hythe Marine", "Dorota Nowak", "Shipped", "2026-04-09", "4758.96", "", ""},
	{"FW-2684", "2026-04-04", "Hythe Marine", "Emeka Obi", "Open", "", "2402.64", "", ""},
	{"FW-2685", "2026-04-04", "Elmfield Schools", "Amara Diallo", "Open", "", "1656.77", "", ""},
	{"FW-2686", "2026-04-05", "Calder Print", "Emeka Obi", "Open", "", "3055.95", "", ""},
	{"FW-2687", "2026-04-06", "Bellmoor Hotels", "Dorota Nowak", "Open", "", "2801.72", "", ""},
	{"FW-2688", "2026-04-06", "Elmfield Schools", "Emeka Obi", "Open", "", "2099.79", "", ""},
	{"FW-2689", "2026-04-07", "Bellmoor Hotels", "Bruno Keller", "Open", "", "3668.34", "", ""},
	{"FW-2690", "2026-04-08", "Inchcape Dental", "Emeka Obi", "Open", "", "4392.08", "", ""},
	{"FW-2691", "2026-04-08", "Kestrel Labs", "Bruno Keller", "Open", "", "4419.07", "", ""},
	{"FW-2692", "2026-04-09", "Dunmore Clinics", "Emeka Obi", "Open", "", "3223.52", "", ""},
}

var fwCredits = []fwCredit{
	{"CN-811", "2026-03-03", "FW-2601", "212.40", "Damaged in transit"},
	{"CN-812", "2026-03-05", "FW-2624", "23.19", "Damaged in transit"},
	{"CN-813", "2026-03-05", "FW-2602", "64.90", "Short delivery"},
	{"CN-814", "2026-03-10", "FW-2637", "76.83", "Price correction"},
	{"CN-815", "2026-03-11", "FW-2636", "92.89", "Price correction"},
	{"CN-816", "2026-03-13", "FW-2635", "234.78", "Short delivery"},
	{"CN-817", "2026-03-22", "FW-2647", "146.56", "Short delivery"},
	{"CN-818", "2026-03-30", "FW-2662", "228.62", "Damaged in transit"},
	{"CN-819", "2026-03-30", "FW-2669", "173.72", "Returned goods"},
	{"CN-820", "2026-03-30", "FW-2670", "120.00", "Price correction"},
	{"CN-821", "2026-04-02", "FW-2627", "145.20", "Returned goods"},
	{"CN-822", "2026-04-07", "FW-2635", "88.00", "Price correction"},
}
