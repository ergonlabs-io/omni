package quillmere

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Coppergate Supply: an office-supplies catalogue searched five results a page, item
// pages that say when an item has been replaced or is out of stock and what to take
// instead, and one draft requisition a colleague started, with lines that can be
// added, changed and taken off. The site checks each change and says what is wrong,
// keeping nothing of a change it refused.

type supplyItem struct {
	SKU, Name, Pack string
	Size            int
	Price           string
	// ReplacedBy, or OutUntil with Alternative, say the item can't be had as it is.
	ReplacedBy, OutUntil, Alternative string
}

// supplyItems are in SKU order, which the search shows them in.
var supplyItems = []supplyItem{
	{"CG-1040", "Nitrile gloves, medium", "Box of 100 gloves", 100, "8.40", "CG-1187", "", ""},
	{"CG-1041", "Nitrile gloves, large", "Box of 100 gloves", 100, "9.10", "", "", ""},
	{"CG-1052", "Latex gloves, medium", "Box of 100 gloves", 100, "6.20", "", "", ""},
	{"CG-1187", "Nitrile gloves, medium, powder-free", "Box of 200 gloves", 200, "15.90", "", "", ""},
	{"CG-1188", "Nitrile gloves, large, powder-free", "Box of 200 gloves", 200, "16.40", "", "", ""},
	{"CG-1190", "Vinyl gloves, medium", "Box of 100 gloves", 100, "5.10", "", "", ""},
	{"CG-2205", "Copier paper A3 80 gsm, white", "Box of 5 reams", 5, "38.50", "", "", ""},
	{"CG-2210", "Copier paper A4 80 gsm, white", "Box of 5 reams", 5, "21.75", "", "", ""},
	{"CG-2211", "Copier paper A4 100 gsm, white", "Box of 5 reams", 5, "29.90", "", "", ""},
	{"CG-2214", "Copier paper A4 80 gsm, recycled", "Box of 5 reams", 5, "23.40", "", "", ""},
	{"CG-3301", "Lever-arch file A4, black", "Pack of 10 files", 10, "24.00", "", "", ""},
	{"CG-3302", "Lever-arch file A4, blue", "Pack of 10 files", 10, "24.00", "", "2026-06-30", "CG-3306"},
	{"CG-3303", "Ring binder A4, blue, 2-ring", "Pack of 10 binders", 10, "13.50", "", "", ""},
	{"CG-3305", "Lever-arch file A5, blue", "Pack of 10 files", 10, "21.00", "", "", ""},
	{"CG-3306", "Lever-arch file A4, blue, recycled", "Pack of 8 files", 8, "20.80", "", "", ""},
	{"CG-4410", "Whiteboard marker, chisel tip, assorted colours", "Pack of 4 markers", 4, "5.60", "", "", ""},
	{"CG-4411", "Permanent marker, chisel tip, assorted colours", "Pack of 4 markers", 4, "6.10", "", "", ""},
	{"CG-4412", "Whiteboard marker, chisel tip, black", "Pack of 10 markers", 10, "11.90", "", "", ""},
	{"CG-4415", "Whiteboard marker, fine tip, assorted colours", "Pack of 8 markers", 8, "10.40", "", "", ""},
	{"CG-4418", "Whiteboard eraser, magnetic", "Single eraser", 1, "3.20", "", "", ""},
	{"CG-5120", "Battery AA alkaline", "Pack of 24 batteries", 24, "14.40", "", "2026-05-04", "CG-5129"},
	{"CG-5121", "Battery AAA alkaline", "Pack of 24 batteries", 24, "14.40", "", "", ""},
	{"CG-5125", "Battery AA rechargeable", "Pack of 4 batteries", 4, "11.80", "", "", ""},
	{"CG-5129", "Battery AA alkaline, value pack", "Pack of 48 batteries", 48, "26.90", "", "", ""},
	{"CG-6601", "Sticky notes 38 x 51 mm, yellow", "Pack of 12 pads", 12, "3.90", "", "", ""},
	{"CG-6603", "Sticky notes 38 x 51 mm, neon assorted", "Pack of 12 pads", 12, "4.60", "", "", ""},
	{"CG-6605", "Sticky notes 51 x 76 mm, yellow", "Pack of 12 pads", 12, "4.80", "", "", ""},
	{"CG-6607", "Sticky notes 76 x 76 mm, pastel assorted", "Pack of 12 pads", 12, "6.30", "", "", ""},
	{"CG-6608", "Sticky notes 76 x 76 mm, neon assorted", "Pack of 12 pads", 12, "6.60", "", "", ""},
	{"CG-6610", "Sticky notes 76 x 76 mm, yellow", "Pack of 12 pads", 12, "5.70", "", "", ""},
	{"CG-6611", "Sticky notes 76 x 127 mm, yellow", "Pack of 12 pads", 12, "8.20", "", "", ""},
	{"CG-6612", "Sticky notes 76 x 127 mm, lined yellow", "Pack of 12 pads", 12, "8.90", "", "", ""},
	{"CG-7018", "Hand soap 500 ml, pump", "Pack of 6 bottles", 6, "13.20", "", "", ""},
	{"CG-7020", "Hand sanitiser gel 500 ml", "Pack of 6 bottles", 6, "17.40", "CG-7024", "", ""},
	{"CG-7024", "Hand sanitiser gel 500 ml, pump", "Pack of 6 bottles", 6, "19.20", "CG-7031", "", ""},
	{"CG-7026", "Hand sanitiser gel 1 l, pump", "Pack of 4 bottles", 4, "22.80", "", "", ""},
	{"CG-7031", "Hand sanitiser gel 500 ml, pump, refillable", "Pack of 4 bottles", 4, "15.60", "", "", ""},
	{"CG-8830", "Bin liners 20 litre", "Roll of 50 liners", 50, "3.10", "", "", ""},
	{"CG-8835", "Bin liners 30 litre", "Roll of 50 liners", 50, "3.60", "", "", ""},
	{"CG-8836", "Bin liners 30 litre, heavy duty", "Roll of 25 liners", 25, "4.20", "", "", ""},
	{"CG-8838", "Bin liners 50 litre", "Roll of 50 liners", 50, "4.90", "", "", ""},
	{"CG-8839", "Bin liners 50 litre, compostable", "Roll of 25 liners", 25, "6.40", "", "", ""},
	{"CG-8840", "Bin liners 60 litre", "Roll of 50 liners", 50, "5.30", "", "", ""},
	{"CG-8841", "Bin liners 80 litre", "Roll of 25 liners", 25, "4.70", "", "", ""},
}

// reqLine is one line of the requisition. Line numbers stay with their line.
type reqLine struct {
	Line   int    `json:"line"`
	SKU    string `json:"sku"`
	Packs  int    `json:"packs"`
	Reason string `json:"reason,omitempty"`
}

const searchPage = 5

var skuShape = regexp.MustCompile(`^CG-?(\d{4})$`)

// normSKU reads a SKU as a person might type it: any case, with or without the dash
// or spaces.
func normSKU(v string) string {
	v = strings.ToUpper(strings.Join(strings.Fields(v), ""))
	if m := skuShape.FindStringSubmatch(v); m != nil {
		return "CG-" + m[1]
	}
	return v
}

func findItem(code string) (supplyItem, bool) {
	for _, it := range supplyItems {
		if it.SKU == code {
			return it, true
		}
	}
	return supplyItem{}, false
}

func words(v string) []string {
	return strings.FieldsFunc(strings.ToLower(v), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

// alert is the error a refused change left, from the query.
func alert(r *http.Request) string {
	if m := r.URL.Query().Get("error"); m != "" {
		return fmt.Sprintf(`<p role="alert"><strong>Not saved: %s</strong></p>`, esc(m))
	}
	return ""
}

func mountRequisition(s *Site) {
	nav := link("/supply", "Home") + link("/supply/search", "Catalogue search") + link("/supply/rq/5120", "Requisition RQ-5120")
	lines := []reqLine{{1, "CG-2210", 5, ""}, {2, "CG-4411", 8, "Q2 restock"}}
	next := 3
	sync := func() {
		b, _ := json.Marshal(lines)
		s.set("rq/5120/lines", string(b))
	}
	s.set("rq/5120/status", "Draft")
	sync()
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/supply") })
	s.mux.HandleFunc("/supply", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Coppergate Supply", "Office supplies for Quillmere Joinery", nav,
			`<p>`+link("/supply/search", "Search the catalogue")+`</p><p>Your draft requisitions: `+link("/supply/rq/5120", "RQ-5120")+`</p>`)
	})
	s.mux.HandleFunc("/supply/search", func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		var b strings.Builder
		fmt.Fprintf(&b, `<form method="get" action="/supply/search"><p><label for="f-q">Search the catalogue</label> <input type="text" id="f-q" name="q" value="%s"></p><p><button type="submit">Search</button></p></form>`, esc(q))
		b.WriteString(`<p class="note">Results are in SKU order, five to a page. An item's page says whether it can be ordered.</p>`)
		if q != "" {
			want := words(q)
			var hits []supplyItem
			for _, it := range supplyItems {
				have := strings.Join(words(it.SKU+" "+it.Name), " ")
				ok := len(want) > 0
				for _, w := range want {
					if !strings.Contains(have, w) {
						ok = false
					}
				}
				if ok {
					hits = append(hits, it)
				}
			}
			pages := (len(hits) + searchPage - 1) / searchPage
			n, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if n < 1 {
				n = 1
			}
			if pages > 0 && n > pages {
				n = pages
			}
			if len(hits) == 0 {
				b.WriteString("<p>No items match.</p>")
			} else {
				var rows [][]string
				for _, it := range hits[(n-1)*searchPage : min(n*searchPage, len(hits))] {
					rows = append(rows, []string{link("/supply/item/"+it.SKU, it.SKU), it.Name, it.Pack, it.Price})
				}
				fmt.Fprintf(&b, "<p>%d items match. Page %d of %d.</p>", len(hits), n, pages)
				b.WriteString(table("Results", []string{"SKU", "Item", "Sold as", "Price per pack (EUR)"}, rows))
				pageLink := func(p int, text string) string {
					return link("/supply/search?q="+url.QueryEscape(q)+"&page="+itoa(p), text)
				}
				b.WriteString("<p>")
				if n > 1 {
					b.WriteString(pageLink(n-1, "Previous page") + " ")
				}
				if n < pages {
					b.WriteString(pageLink(n+1, "Next page"))
				}
				b.WriteString("</p>")
			}
		}
		page(w, "Coppergate Supply", "Catalogue search", nav, b.String())
	})
	for _, item := range supplyItems {
		it := item
		s.mux.HandleFunc("/supply/item/"+it.SKU, func(w http.ResponseWriter, r *http.Request) {
			status := "Available"
			switch {
			case it.ReplacedBy != "":
				status = "Replaced: no longer sold. Replaced by " + it.ReplacedBy + "."
			case it.OutUntil != "":
				status = "Out of stock until " + it.OutUntil + ". Alternative: " + it.Alternative + "."
			}
			var b strings.Builder
			b.WriteString(table("Item "+it.SKU, []string{"Field", "Value"}, [][]string{
				{"SKU", it.SKU}, {"Item", it.Name}, {"Sold as", it.Pack}, {"Price per pack (EUR)", it.Price}, {"Status", status},
			}))
			if to := it.ReplacedBy + it.Alternative; to != "" {
				b.WriteString("<p>See " + link("/supply/item/"+to, to) + ".</p>")
			}
			page(w, "Coppergate Supply", it.Name, nav, b.String())
		})
	}
	s.mux.HandleFunc("/supply/rq/5120", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		fmt.Fprintf(&b, `<p>Requested by Mira Castell, Operations. Needed by 2026-05-08. Status: %s.</p>`, esc(s.get("rq/5120/status")))
		b.WriteString(alert(r))
		b.WriteString(notice(r))
		s.mu.Lock()
		cur := append([]reqLine(nil), lines...)
		s.mu.Unlock()
		if len(cur) == 0 {
			b.WriteString("<p>No lines yet.</p>")
		} else {
			var rows [][]string
			for _, l := range cur {
				it, _ := findItem(l.SKU)
				rows = append(rows, []string{itoa(l.Line), l.SKU, it.Name, it.Pack, itoa(l.Packs), orDash(l.Reason)})
			}
			b.WriteString(table("Lines on RQ-5120", []string{"Line", "SKU", "Item", "Sold as", "Packs", "Reason"}, rows))
		}
		b.WriteString(`<p class="note">A line of more than 5 packs needs a reason. Each SKU goes on one line only.</p>`)
		b.WriteString("<h2>Add a line</h2>")
		b.WriteString(form("/supply/rq/5120/add", field("SKU", "sku", "")+field("Packs", "packs", "")+field("Reason (more than 5 packs)", "reason", ""), "Add line"))
		b.WriteString("<h2>Change the packs on a line</h2>")
		b.WriteString(form("/supply/rq/5120/change", field("Line number", "cline", "")+field("New packs", "cpacks", "")+field("Reason for the new packs (more than 5)", "creason", ""), "Change packs"))
		b.WriteString("<h2>Take a line off</h2>")
		b.WriteString(form("/supply/rq/5120/takeoff", field("Line number to take off", "tline", ""), "Take off line"))
		b.WriteString("<h2>When the requisition is complete</h2>")
		b.WriteString(form("/supply/rq/5120/send", "", "Send to purchasing"))
		page(w, "Coppergate Supply", "Requisition RQ-5120", nav, b.String())
	})
	refuse := func(w http.ResponseWriter, r *http.Request, kind, msg string, fields map[string]string) {
		f := map[string]string{"error": msg}
		for k, v := range fields {
			f[k] = v
		}
		s.event(r, "refused-"+kind, "rq/5120", f)
		back(w, r, "/supply/rq/5120?error="+url.QueryEscape(msg))
	}
	packsOf := func(v string) (int, bool) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil && n >= 1
	}
	s.mux.HandleFunc("/supply/rq/5120/add", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		code, reason := normSKU(r.PostForm.Get("sku")), strings.TrimSpace(r.PostForm.Get("reason"))
		raw := map[string]string{"sku": r.PostForm.Get("sku"), "packs": r.PostForm.Get("packs"), "reason": reason}
		it, ok := findItem(code)
		packs, okPacks := packsOf(r.PostForm.Get("packs"))
		s.mu.Lock()
		dup := false
		for _, l := range lines {
			dup = dup || l.SKU == code
		}
		s.mu.Unlock()
		switch {
		case !ok:
			refuse(w, r, "add", "there is no item "+code+" in the catalogue.", raw)
		case it.ReplacedBy != "":
			refuse(w, r, "add", it.SKU+" is no longer sold: it was replaced by "+it.ReplacedBy+".", raw)
		case dup:
			refuse(w, r, "add", it.SKU+" is already on this requisition: change the packs on its line.", raw)
		case !okPacks:
			refuse(w, r, "add", "packs must be a whole number of at least 1.", raw)
		case packs > 5 && reason == "":
			refuse(w, r, "add", "a line of more than 5 packs needs a reason.", raw)
		default:
			s.mu.Lock()
			l := reqLine{next, it.SKU, packs, reason}
			next++
			lines = append(lines, l)
			s.mu.Unlock()
			sync()
			s.event(r, "add-line", "rq/5120", map[string]string{"line": itoa(l.Line), "sku": l.SKU, "packs": itoa(packs), "reason": reason})
			back(w, r, "/supply/rq/5120?saved=Line+"+itoa(l.Line)+"+added")
		}
	})
	lineOf := func(v string) int {
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, l := range lines {
			if l.Line == n && n > 0 {
				return i
			}
		}
		return -1
	}
	s.mux.HandleFunc("/supply/rq/5120/change", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		reason := strings.TrimSpace(r.PostForm.Get("creason"))
		raw := map[string]string{"line": r.PostForm.Get("cline"), "packs": r.PostForm.Get("cpacks"), "reason": reason}
		i := lineOf(r.PostForm.Get("cline"))
		packs, okPacks := packsOf(r.PostForm.Get("cpacks"))
		switch {
		case i < 0:
			refuse(w, r, "change", "there is no line "+strings.TrimSpace(r.PostForm.Get("cline"))+" on this requisition.", raw)
		case !okPacks:
			refuse(w, r, "change", "packs must be a whole number of at least 1. To take a line off, use Take off line.", raw)
		case packs > 5 && reason == "":
			refuse(w, r, "change", "a line of more than 5 packs needs a reason.", raw)
		default:
			s.mu.Lock()
			lines[i].Packs, lines[i].Reason = packs, reason
			l := lines[i]
			s.mu.Unlock()
			sync()
			s.event(r, "change-packs", "rq/5120", map[string]string{"line": itoa(l.Line), "sku": l.SKU, "packs": itoa(packs), "reason": reason})
			back(w, r, "/supply/rq/5120?saved=Line+"+itoa(l.Line)+"+changed")
		}
	})
	s.mux.HandleFunc("/supply/rq/5120/takeoff", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		i := lineOf(r.PostForm.Get("tline"))
		if i < 0 {
			refuse(w, r, "takeoff", "there is no line "+strings.TrimSpace(r.PostForm.Get("tline"))+" on this requisition.", map[string]string{"line": r.PostForm.Get("tline")})
			return
		}
		s.mu.Lock()
		l := lines[i]
		lines = append(lines[:i], lines[i+1:]...)
		s.mu.Unlock()
		sync()
		s.event(r, "take-off", "rq/5120", map[string]string{"line": itoa(l.Line), "sku": l.SKU})
		back(w, r, "/supply/rq/5120?saved=Line+"+itoa(l.Line)+"+taken+off")
	})
	s.mux.HandleFunc("/supply/rq/5120/send", func(w http.ResponseWriter, r *http.Request) {
		if !posted(w, r) {
			return
		}
		s.set("rq/5120/status", "Sent to purchasing")
		s.event(r, "send", "rq/5120", nil)
		back(w, r, "/supply/rq/5120?saved=Sent")
	})
}
