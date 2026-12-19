package pdftest

import "fmt"

// Membership is a one-page library membership form with every kind of field a
// person fills: text fields "Full name" and "Email", a multi-line "Address", a
// check box "Newsletter" that is off, a radio group "Plan" (Basic or Family),
// a drop-down "Branch" and a list box "Interests". "Office use" is a
// read-only text field and "Staff note" a hidden one.
func Membership() []byte {
	w := &Writer{}
	font := w.Add(helv)
	on := w.AddStream([]byte("0 g 2 2 14 14 re f"), " /Type /XObject /Subtype /Form /BBox [0 0 18 18]", false)
	off := w.AddStream([]byte(""), " /Type /XObject /Subtype /Form /BBox [0 0 18 18]", false)
	// The page comes after the 12 field objects below and the content stream.
	page := len(w.objs) + 13
	da := "/DA (/F1 12 Tf 0 g)"
	name := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Tx /T (Full name) %s /Rect [150 680 450 700] /F 4 /P %d 0 R >>", da, page))
	email := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Tx /T (Email) %s /Rect [150 650 450 670] /F 4 /P %d 0 R >>", da, page))
	addr := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Tx /T (Address) /Ff 4096 %s /Rect [150 580 450 640] /F 4 /P %d 0 R >>", da, page))
	news := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Btn /T (Newsletter) /V /Off /AS /Off /AP << /N << /Yes %d 0 R /Off %d 0 R >> >> /Rect [150 550 168 568] /F 4 /P %d 0 R >>", on, off, page))
	// A radio group is a parent field with one widget for each choice.
	plan := len(w.objs) + 1
	w.Add(fmt.Sprintf("<< /FT /Btn /T (Plan) /Ff 49152 /V /Off /Kids [%d 0 R %d 0 R] >>", plan+1, plan+2))
	basic := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /Parent %d 0 R /AS /Off /AP << /N << /Basic %d 0 R /Off %d 0 R >> >> /Rect [150 520 168 538] /F 4 /P %d 0 R >>", plan, on, off, page))
	family := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /Parent %d 0 R /AS /Off /AP << /N << /Family %d 0 R /Off %d 0 R >> >> /Rect [250 520 268 538] /F 4 /P %d 0 R >>", plan, on, off, page))
	branch := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Ch /T (Branch) /Ff 131072 /Opt [(Central) (Eastside) (Harbour)] %s /Rect [150 480 350 500] /F 4 /P %d 0 R >>", da, page))
	interests := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Ch /T (Interests) /Opt [(Fiction) (History) (Gardening)] %s /Rect [150 400 350 460] /F 4 /P %d 0 R >>", da, page))
	office := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Tx /T (Office use) /V (card 0042) /Ff 1 %s /Rect [150 360 350 380] /F 4 /P %d 0 R >>", da, page))
	staff := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Tx /T (Staff note) /Ff 0 %s /Rect [150 330 350 350] /F 2 /P %d 0 R >>", da, page))
	content := Line("LIBRARY MEMBERSHIP", 740) + Text("Full name:", 72, 685, 12, "") + Text("Email:", 72, 655, 12, "") + Text("Address:", 72, 625, 12, "") +
		Text("Newsletter:", 72, 555, 12, "") + Text("Plan: Basic / Family", 72, 525, 12, "") + Text("Branch:", 72, 485, 12, "") + Text("Interests:", 72, 445, 12, "")
	p, cat := w.onePage(content, fmt.Sprintf("/Font << /F1 %d 0 R >>", font), fmt.Sprintf("/Annots [%d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R]", name, email, addr, news, basic, family, branch, interests, office, staff),
		fmt.Sprintf("/AcroForm << /Fields [%d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R %d 0 R] /DR << /Font << /F1 %d 0 R >> >> %s >>", name, email, addr, news, plan, branch, interests, office, staff, font, da))
	if p != page {
		panic(fmt.Sprintf("pdftest: membership page is %d, not %d", p, page))
	}
	return w.Build(cat, false, "")
}
