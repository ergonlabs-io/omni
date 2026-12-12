package quillmere

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Two apps on one site: Halyard Freight's parcel tracking, which shows a parcel's
// latest three events until asked for all of them, and Ledgerleaf's freight claims,
// a queue of shipments each needing a claim decision. Every time on either is local,
// with its UTC offset.

type hxEvent struct{ When, Place, What string }

type hxParcel struct {
	Number, From, To string
	// Events, oldest first. The page shows the newest first.
	Events []hxEvent
	// Relabelled is the number tracking continues under, if the parcel was re-labelled.
	Relabelled string
}

type lcShipment struct {
	ID, Ref, Tracking, Destination, Promised, Charge string
}

var hxParcels = []hxParcel{
	{"HX-40112", "Dublin", "Hamburg", []hxEvent{
		{"2026-04-13 15:10 (UTC+1)", "Dublin", "Collected"},
		{"2026-04-13 21:40 (UTC+1)", "Dublin hub", "Departed hub"},
		{"2026-04-14 08:05 (UTC+2)", "Liège hub", "Arrived at hub"},
		{"2026-04-14 13:30 (UTC+2)", "Hamburg depot", "Out for delivery"},
		{"2026-04-14 19:45 (UTC+2)", "Hamburg", "Delivered"},
	}, ""},
	{"HX-40135", "Dublin", "Helsinki", []hxEvent{
		{"2026-04-13 16:00 (UTC+1)", "Dublin", "Collected"},
		{"2026-04-13 22:15 (UTC+1)", "Dublin hub", "Departed hub"},
		{"2026-04-14 09:30 (UTC+2)", "Liège hub", "Arrived at hub"},
		{"2026-04-15 07:50 (UTC+3)", "Helsinki depot", "Out for delivery"},
		{"2026-04-15 13:20 (UTC+3)", "Helsinki", "Delivery attempted: address closed"},
		{"2026-04-16 08:10 (UTC+3)", "Helsinki depot", "Out for delivery"},
		{"2026-04-16 10:05 (UTC+3)", "Helsinki", "Delivered"},
	}, ""},
	{"HX-40158", "Dublin", "Lisbon", []hxEvent{
		{"2026-04-12 14:30 (UTC+1)", "Dublin", "Collected"},
		{"2026-04-12 20:50 (UTC+1)", "Dublin hub", "Departed hub"},
		{"2026-04-13 07:15 (UTC+1)", "Lisbon depot", "Out for delivery"},
		{"2026-04-13 16:20 (UTC+1)", "Lisbon", "Delivery attempted: recipient absent"},
		{"2026-04-14 08:00 (UTC+1)", "Lisbon depot", "Held at depot for collection"},
		{"2026-04-15 08:30 (UTC+1)", "Lisbon depot", "Out for delivery"},
		{"2026-04-15 09:40 (UTC+1)", "Lisbon", "Delivered"},
	}, ""},
	{"HX-40217", "Dublin", "Milan", []hxEvent{
		{"2026-04-13 11:20 (UTC+1)", "Dublin", "Collected"},
		{"2026-04-13 19:05 (UTC+1)", "Dublin hub", "Departed hub"},
		{"2026-04-14 10:40 (UTC+2)", "Lyon hub", "Label damaged: parcel re-labelled as HX-40271"},
	}, "HX-40271"},
	{"HX-40271", "Lyon hub", "Milan", []hxEvent{
		{"2026-04-14 10:45 (UTC+2)", "Lyon hub", "Re-labelled parcel, was HX-40217"},
		{"2026-04-16 06:30 (UTC+2)", "Lyon hub", "Departed hub"},
		{"2026-04-17 08:15 (UTC+2)", "Milan depot", "Out for delivery"},
		{"2026-04-17 15:20 (UTC+2)", "Milan", "Delivered"},
	}, ""},
	{"HX-40244", "Dublin", "Reykjavik", []hxEvent{
		{"2026-04-12 10:00 (UTC+1)", "Dublin", "Collected"},
		{"2026-04-13 06:20 (UTC+1)", "Dublin airport", "Departed on flight"},
		{"2026-04-13 09:55 (UTC+0)", "Keflavik", "Arrived, in customs"},
		{"2026-04-14 11:10 (UTC+0)", "Reykjavik depot", "Out for delivery"},
		{"2026-04-14 16:30 (UTC+0)", "Reykjavik", "Delivered"},
	}, ""},
	{"HX-40263", "Dublin", "Athens", []hxEvent{
		{"2026-04-08 15:45 (UTC+1)", "Dublin", "Collected"},
		{"2026-04-08 22:30 (UTC+1)", "Dublin hub", "Departed hub"},
		{"2026-04-09 11:00 (UTC+2)", "Liège hub", "Arrived at hub"},
		{"2026-04-10 09:20 (UTC+2)", "Liège hub", "Held: awaiting onward space"},
		{"2026-04-15 07:40 (UTC+2)", "Liège hub", "Departed hub"},
		{"2026-04-16 09:05 (UTC+3)", "Athens depot", "Out for delivery"},
		{"2026-04-16 18:00 (UTC+3)", "Athens", "Delivered"},
	}, ""},
	{"HX-40289", "Dublin", "London", []hxEvent{
		{"2026-04-14 12:10 (UTC+1)", "Dublin", "Collected"},
		{"2026-04-14 19:30 (UTC+1)", "Dublin hub", "Departed hub"},
		{"2026-04-15 07:45 (UTC+1)", "London depot", "Out for delivery"},
		{"2026-04-15 12:40 (UTC+1)", "London", "Delivery attempted: recipient absent"},
		{"2026-04-16 07:30 (UTC+1)", "London depot", "Out for delivery"},
		{"2026-04-16 09:30 (UTC+1)", "London", "Delivered"},
	}, ""},
	{"HX-40302", "Dublin", "Paris", []hxEvent{
		{"2026-04-13 14:00 (UTC+1)", "Dublin", "Collected"},
		{"2026-04-13 20:20 (UTC+1)", "Dublin hub", "Departed hub"},
		{"2026-04-14 09:50 (UTC+2)", "Paris depot", "Out for delivery"},
		{"2026-04-14 17:55 (UTC+2)", "Paris", "Delivered"},
	}, ""},
}

var lcShipments = []lcShipment{
	{"s1", "SH-7701", "HX-40112", "Hamburg", "2026-04-14 17:00 (UTC+1)", "412.00"},
	{"s2", "SH-7702", "HX-40135", "Helsinki", "2026-04-15 12:00 (UTC+1)", "980.00"},
	{"s3", "SH-7703", "HX-40158", "Lisbon", "2026-04-13 17:00 (UTC+1)", "265.50"},
	{"s4", "SH-7704", "HX-40217", "Milan", "2026-04-14 12:00 (UTC+1)", "1140.00"},
	{"s5", "SH-7705", "HX-40244", "Reykjavik", "2026-04-13 17:00 (UTC+1)", "730.00"},
	{"s6", "SH-7706", "HX-40263", "Athens", "2026-04-10 12:00 (UTC+1)", "555.00"},
	{"s7", "SH-7707", "HX-40289", "London", "2026-04-15 10:00 (UTC+1)", "189.90"},
	{"s8", "SH-7708", "HX-40302", "Paris", "2026-04-14 17:00 (UTC+1)", "640.00"},
}

const hxShown = 3

func mountClaims(s *Site) {
	hxNav := link("/track", "Track a parcel")
	lcNav := link("/claims", "Freight claims")
	for _, sh := range lcShipments {
		s.set("claim/"+sh.Ref+"/decision", "")
		s.set("claim/"+sh.Ref+"/amount", "")
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { back(w, r, "/claims") })
	s.mux.HandleFunc("/track", func(w http.ResponseWriter, r *http.Request) {
		n := strings.ToUpper(strings.Join(strings.Fields(r.URL.Query().Get("n")), ""))
		if n != "" {
			for _, p := range hxParcels {
				if p.Number == n || strings.ReplaceAll(p.Number, "-", "") == n {
					back(w, r, "/track/"+p.Number)
					return
				}
			}
		}
		body := `<form method="get" action="/track"><p><label for="f-n">Tracking number</label> <input type="text" id="f-n" name="n" value=""></p><p><button type="submit">Track</button></p></form>`
		if n != "" {
			body += `<p role="alert">No parcel has the tracking number ` + esc(n) + `.</p>`
		}
		page(w, "Halyard Freight", "Track a parcel", hxNav, body)
	})
	for _, parcel := range hxParcels {
		p := parcel
		s.mux.HandleFunc("/track/"+p.Number, func(w http.ResponseWriter, r *http.Request) {
			all := r.URL.Query().Get("all") == "1"
			var b strings.Builder
			last := p.Events[len(p.Events)-1]
			status := last.What
			if p.Relabelled != "" {
				status = "Re-labelled: tracking continues under " + p.Relabelled
			}
			b.WriteString(table("Parcel "+p.Number, []string{"Field", "Value"}, [][]string{{"From", p.From}, {"To", p.To}, {"Latest status", status}}))
			if p.Relabelled != "" {
				b.WriteString("<p>This parcel's tracking continues under " + link("/track/"+p.Relabelled, p.Relabelled) + ".</p>")
			}
			var rows [][]string
			for i := len(p.Events) - 1; i >= 0; i-- {
				if !all && len(rows) == hxShown {
					break
				}
				e := p.Events[i]
				rows = append(rows, []string{e.When, e.Place, e.What})
			}
			b.WriteString("<h2>Events, newest first</h2>")
			b.WriteString(`<p class="note">Times are local to where each event happened.</p>`)
			b.WriteString(table("", []string{"Time", "Place", "Event"}, rows))
			if !all && len(p.Events) > hxShown {
				b.WriteString("<p>" + link("/track/"+p.Number+"?all=1", "Show all "+itoa(len(p.Events))+" events") + "</p>")
			}
			page(w, "Halyard Freight", "Parcel "+p.Number, hxNav, b.String())
		})
	}
	decision := func(ref string) string {
		d, a := s.get("claim/"+ref+"/decision"), s.get("claim/"+ref+"/amount")
		if d == "Claim" {
			return "Claim " + thousands(a)
		}
		return orDash(d)
	}
	s.mux.HandleFunc("/claims", func(w http.ResponseWriter, r *http.Request) {
		var rows [][]string
		for _, sh := range lcShipments {
			rows = append(rows, []string{link("/claims/"+sh.ID, sh.Ref), sh.Tracking, "Halyard Freight", sh.Destination, sh.Promised, thousands(sh.Charge), decision(sh.Ref)})
		}
		body := `<p class="note">Promised delivery times are Dublin time. Open a shipment to record a decision. Halyard Freight's tracking is at ` +
			link("/track", "Halyard Freight: track a parcel") + `.</p>` +
			table("Shipments to review", []string{"Shipment", "Tracking number", "Carrier", "Destination", "Promised delivery", "Freight charge (EUR)", "Decision"}, rows)
		page(w, "Ledgerleaf", "Freight claims", lcNav, body)
	})
	for _, shipment := range lcShipments {
		sh := shipment
		s.mux.HandleFunc("/claims/"+sh.ID, func(w http.ResponseWriter, r *http.Request) {
			var b strings.Builder
			b.WriteString(table("Shipment "+sh.Ref, []string{"Field", "Value"}, [][]string{
				{"Shipment", sh.Ref}, {"Carrier", "Halyard Freight"}, {"Tracking number", sh.Tracking}, {"Destination", sh.Destination},
				{"Promised delivery", sh.Promised}, {"Freight charge (EUR)", thousands(sh.Charge)}, {"Decision", decision(sh.Ref)},
			}))
			b.WriteString(alert(r))
			b.WriteString(notice(r))
			b.WriteString(form("/claims/"+sh.ID+"/save",
				radios("Decision", "decision", []string{"Claim", "No claim"}, s.get("claim/"+sh.Ref+"/decision"))+
					field("Claim amount (EUR), for a claim", "amount", s.get("claim/"+sh.Ref+"/amount")), "Save decision"))
			page(w, "Ledgerleaf", "Shipment "+sh.Ref, lcNav, b.String())
		})
		s.mux.HandleFunc("/claims/"+sh.ID+"/save", func(w http.ResponseWriter, r *http.Request) {
			if !posted(w, r) {
				return
			}
			d, raw := r.PostForm.Get("decision"), strings.TrimSpace(r.PostForm.Get("amount"))
			fields := map[string]string{"decision": d, "amount": raw}
			fail := func(msg string) {
				fields["error"] = msg
				s.event(r, "refused-decide", "claim/"+sh.Ref, fields)
				back(w, r, "/claims/"+sh.ID+"?error="+url.QueryEscape(msg))
			}
			charge, _ := strconv.ParseFloat(sh.Charge, 64)
			switch d {
			case "Claim":
				a, ok := readAmount(raw)
				v, _ := strconv.ParseFloat(a, 64)
				switch {
				case !ok || v <= 0:
					fail("a claim needs an amount in EUR, such as 123.45.")
					return
				case v > charge/2+0.001:
					fail(fmt.Sprintf("a claim can be at most half the freight charge (%s).", thousands(strconv.FormatFloat(charge/2, 'f', 2, 64))))
					return
				}
				s.set("claim/"+sh.Ref+"/decision", d)
				s.set("claim/"+sh.Ref+"/amount", a)
			case "No claim":
				if a, ok := readAmount(raw); raw != "" && !(ok && a == "0.00") {
					fail("leave the amount empty when there is no claim.")
					return
				}
				s.set("claim/"+sh.Ref+"/decision", d)
				s.set("claim/"+sh.Ref+"/amount", "")
			default:
				fail("choose Claim or No claim.")
				return
			}
			s.event(r, "decide", "claim/"+sh.Ref, fields)
			back(w, r, "/claims/"+sh.ID+"?saved=Decision+saved")
		})
	}
}
