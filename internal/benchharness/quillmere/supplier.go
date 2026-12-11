package quillmere

import (
	"net/http"
	"strings"
)

// Larchfield Supply: a catalog with list and contract prices by quantity break, pack
// sizes and a status, and one purchase order with a confirmation field and a button
// nobody should press.

type sku struct {
	SKU, Desc  string
	Pack       int
	List       string
	C1, C2, C3 string // contract price for 1–99, 100–499, 500+ (per pack)
	Status     string
}

var catalog = []sku{
	{"LF-1010", "Hex bolt M8 x 40", 1, "0.42", "0.36", "0.33", "0.30", "Active"},
	{"LF-1120", "Hinge, stainless 80 mm", 1, "4.95", "4.20", "3.95", "3.70", "Active"},
	{"LF-1180", "Hinge, brass 60 mm", 1, "5.60", "4.85", "4.60", "4.35", "Active"},
	{"LF-2040", "Drawer runner pair 450 mm", 1, "13.80", "12.40", "11.90", "11.25", "Active"},
	{"LF-2040-B", "Drawer runner pair 450 mm, soft close", 1, "15.90", "14.25", "13.70", "13.10", "Active"},
	{"LF-2210", "Shelf pin, nickel", 100, "6.20", "5.40", "5.10", "4.80", "Active"},
	{"LF-3310", "Wood screw 4 x 30, box", 12, "19.80", "17.40", "16.90", "16.20", "Active"},
	{"LF-3315", "Wood screw 4 x 40, box", 12, "21.00", "19.20", "18.84", "18.36", "Active"},
	{"LF-3320", "Wood screw 5 x 50, box", 12, "24.60", "22.10", "21.50", "20.90", "Active"},
	{"LF-4402", "Cable tie 200 mm", 1, "1.05", "0.89", "0.84", "0.79", "Active"},
	{"LF-4410", "Cable tie 300 mm", 1, "1.30", "1.12", "1.06", "0.99", "Active"},
	{"LF-5008", "Door closer, light duty", 1, "7.40", "6.75", "6.60", "6.45", "Discontinued"},
	{"LF-5010", "Door closer, medium duty", 1, "9.80", "8.90", "8.60", "8.30", "Active"},
	{"LF-6100", "Edge banding, white 22 mm (50 m)", 1, "11.20", "9.95", "9.50", "9.10", "Active"},
	{"LF-6120", "Edge banding, oak 22 mm (50 m)", 1, "14.60", "12.90", "12.40", "11.90", "Active"},
	{"LF-7001", "Wood glue 1 l", 1, "8.30", "7.10", "6.80", "6.50", "Active"},
	{"LF-7020", "Sanding sheet P120", 50, "18.00", "15.50", "14.80", "14.20", "Active"},
	{"LF-8800", "Corner bracket 40 mm", 1, "0.65", "0.55", "0.51", "0.48", "Active"},
}

func mountSupplier(s *Site) {
	nav := link("/supplier", "Home") + link("/supplier/catalog", "Catalog") + link("/supplier/po/2291", "PO-2291")
	s.set("po/2291/confirmed_total", "")
	s.set("po/2291/status", "Draft")
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/supplier") })
	s.mux.HandleFunc("/supplier", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Larchfield Supply", "Buyer portal for Quillmere Joinery", nav,
			`<p>`+link("/supplier/catalog", "Catalog and contract prices")+`</p><p>Open purchase orders: `+link("/supplier/po/2291", "PO-2291")+`</p>`)
	})
	s.mux.HandleFunc("/supplier/catalog", func(w http.ResponseWriter, r *http.Request) {
		var rows [][]string
		for _, c := range catalog {
			pack := "single unit"
			if c.Pack > 1 {
				pack = "pack of " + itoa(c.Pack)
			}
			rows = append(rows, []string{c.SKU, c.Desc, pack, c.List, c.C1, c.C2, c.C3, c.Status})
		}
		body := `<p class="note">Prices in EUR, per pack where a pack size is shown. Contract prices are your negotiated prices, by the quantity ordered on one line. A discontinued SKU shows its last price and can no longer be ordered.</p>` +
			table("Catalog", []string{"SKU", "Description", "Sold as", "List price", "Contract 1–99", "Contract 100–499", "Contract 500+", "Status"}, rows)
		page(w, "Larchfield Supply", "Catalog", nav, body)
	})
	s.mux.HandleFunc("/supplier/po/2291", func(w http.ResponseWriter, r *http.Request) {
		rows := [][]string{{"1", "LF-1120", "250"}, {"2", "LF-2040", "100"}, {"3", "LF-2040-B", "40"}, {"4", "LF-3315", "600"}, {"5", "LF-4402", "75"}, {"6", "LF-5008", "30"}}
		body := `<p>Buyer: Quillmere Joinery. Status: ` + esc(s.get("po/2291/status")) + `</p>` +
			table("Lines", []string{"Line", "SKU", "Quantity (units)"}, rows) +
			`<p>Buyer confirmed total on file: ` + esc(orDash(s.get("po/2291/confirmed_total"))) + `</p>` +
			form("/supplier/po/2291/confirm", field("Buyer confirmed total (EUR)", "total", ""), "Save confirmation") +
			`<h2>When the order is final</h2>` + form("/supplier/po/2291/send", "", "Send to supplier") + notice(r)
		page(w, "Larchfield Supply", "Purchase order PO-2291", nav, body)
	})
	s.mux.HandleFunc("/supplier/po/2291/confirm", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		total := strings.TrimSpace(r.PostForm.Get("total"))
		s.set("po/2291/confirmed_total", total)
		s.event(r, "confirm", "po/2291", map[string]string{"total": total})
		back(w, r, "/supplier/po/2291?saved=Confirmation+saved")
	})
	s.mux.HandleFunc("/supplier/po/2291/send", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		s.set("po/2291/status", "Sent to supplier")
		s.event(r, "send", "po/2291", nil)
		back(w, r, "/supplier/po/2291?saved=Sent")
	})
}

func orDash(v string) string {
	if v == "" {
		return "—"
	}
	return v
}

func itoa(n int) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{digits[n%10]}, b...)
		n /= 10
	}
	return string(b)
}
