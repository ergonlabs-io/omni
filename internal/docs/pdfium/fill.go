package pdfium

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/klippa-app/go-pdfium/enums"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
)

// Fill is one value to put in one form field.
type Fill struct {
	// Name is the field's name, as Active lists it.
	Name string
	// Text is the value of a text field, or the choice a radio group, drop-down
	// or list box is set to: a choice's own words.
	Text string
	// On is whether a check box is ticked. IsOn says the fill is for a check
	// box at all: text isn't taken for a check box, nor on or off for text.
	On, IsOn bool
}

// Filled says what became of one Fill.
type Filled struct {
	Name string
	// Problem is why the field was left alone, in a phrase. Empty means the
	// field holds what was asked.
	Problem string
	// Options are the choices of a field that has them, listed when the one
	// asked for isn't among them.
	Options []string

	kind    string
	matched bool
}

// choiceFlagEdit is a drop-down that takes any text, not only its choices.
const choiceFlagEdit = 1 << 18

// FillForm puts values in a document's AcroForm fields the way a person typing
// into them would, and returns the document saved with them. The save is
// incremental: the document's own bytes, unchanged, with the changes added
// after them, so nothing already in the file is lost. If any field can't be
// filled, nothing is saved and every field says what is wrong with it, so one
// call can fix them all.
//
// The form environment is the one Active reads with: its callbacks do
// nothing, so no script, action or submission runs. Typing goes through
// PDFium's own text editing, which also draws the field's new look.
func (d *Document) FillForm(fills []Fill) (saved []byte, out []Filled, err error) {
	inst := d.e.inst
	var form *references.FPDF_FORMHANDLE
	defer func() {
		if form != nil && d.e.broken == nil {
			_ = d.e.guard(func() error {
				_, err := inst.FPDFDOC_ExitFormFillEnvironment(&requests.FPDFDOC_ExitFormFillEnvironment{FormHandle: *form})
				return err
			})
		}
	}()
	out = make([]Filled, len(fills))
	want := map[string]int{}
	for i, f := range fills {
		out[i].Name = f.Name
		want[f.Name] = i
	}
	err = d.e.guard(func() error {
		form = d.formHandle()
		if form == nil {
			return &Error{Kind: Failed, raw: fmt.Errorf("no form")}
		}
		for i := 0; i < d.Pages; i++ {
			if err := d.fillPage(i, *form, fills, want, out); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, out, err
	}
	bad := false
	for i := range out {
		switch {
		case out[i].kind == "":
			out[i].Problem = "there is no field with this name"
		case out[i].kind == "radio button" && !out[i].matched && out[i].Problem == "":
			out[i].Problem = "it has no such choice"
		}
		if out[i].Problem == "" {
			out[i].Options = nil
		}
		bad = bad || out[i].Problem != ""
	}
	if bad {
		return nil, out, nil
	}
	var buf bytes.Buffer
	err = d.e.guard(func() error {
		_, err := inst.FPDF_SaveAsCopy(&requests.FPDF_SaveAsCopy{Document: d.ref, Flags: requests.SaveFlagIncremental, FileWriter: &buf})
		return err
	})
	if err != nil {
		return nil, out, err
	}
	return buf.Bytes(), out, nil
}

func (d *Document) fillPage(i int, form references.FPDF_FORMHANDLE, fills []Fill, want map[string]int, out []Filled) error {
	inst := d.e.inst
	lp, err := inst.FPDF_LoadPage(&requests.FPDF_LoadPage{Document: d.ref, Index: i})
	if err != nil {
		return err
	}
	defer inst.FPDF_ClosePage(&requests.FPDF_ClosePage{Page: lp.Page})
	pg := requests.Page{ByReference: &lp.Page}
	if _, err := inst.FORM_OnAfterLoadPage(&requests.FORM_OnAfterLoadPage{Page: pg, FormHandle: form}); err != nil {
		return err
	}
	defer inst.FORM_OnBeforeClosePage(&requests.FORM_OnBeforeClosePage{Page: pg, FormHandle: form})
	c, err := inst.FPDFPage_GetAnnotCount(&requests.FPDFPage_GetAnnotCount{Page: pg})
	if err != nil {
		return nil
	}
	for k := 0; k < min(c.Count, 10*MaxListed); k++ {
		an, err := inst.FPDFPage_GetAnnot(&requests.FPDFPage_GetAnnot{Page: pg, Index: k})
		if err != nil {
			continue
		}
		func() {
			defer inst.FPDFPage_CloseAnnot(&requests.FPDFPage_CloseAnnot{Annotation: an.Annotation})
			s, err := inst.FPDFAnnot_GetSubtype(&requests.FPDFAnnot_GetSubtype{Annotation: an.Annotation})
			if err != nil || s.Subtype != enums.FPDF_ANNOT_SUBTYPE_WIDGET {
				return
			}
			n, err := inst.FPDFAnnot_GetFormFieldName(&requests.FPDFAnnot_GetFormFieldName{FormHandle: form, Annotation: an.Annotation})
			if err != nil {
				return
			}
			if idx, ok := want[n.FormFieldName]; ok {
				d.fillWidget(form, pg, an.Annotation, fills[idx], &out[idx])
			}
		}()
	}
	return nil
}

// fillWidget fills one widget, if it is the one the fill is for: a field shown
// in several places, or a radio group's one choice, has several.
func (d *Document) fillWidget(form references.FPDF_FORMHANDLE, pg requests.Page, an references.FPDF_ANNOTATION, f Fill, out *Filled) {
	inst := d.e.inst
	if out.Problem != "" {
		return
	}
	typ, err := inst.FPDFAnnot_GetFormFieldType(&requests.FPDFAnnot_GetFormFieldType{FormHandle: form, Annotation: an})
	if err != nil {
		out.kind, out.Problem = "other", "omni can't tell what kind of field it is"
		return
	}
	kind := fieldTypes[typ.FormFieldType]
	if kind == "" {
		kind = "other"
	}
	if out.kind != "" && out.kind != kind {
		return
	}
	first := out.kind == ""
	out.kind = kind
	if first {
		if fl, err := inst.FPDFAnnot_GetFlags(&requests.FPDFAnnot_GetFlags{Annotation: an}); err == nil && fl.Flags&(enums.FPDF_ANNOT_FLAG_HIDDEN|enums.FPDF_ANNOT_FLAG_NOVIEW) != 0 {
			out.Problem = "it is hidden: a person filling the form can't see it"
			return
		}
		if fl, err := inst.FPDFAnnot_GetFormFieldFlags(&requests.FPDFAnnot_GetFormFieldFlags{FormHandle: form, Annotation: an}); err == nil && fl.Flags&enums.FPDF_FORMFLAG_READONLY != 0 {
			out.Problem = "it is read-only"
			return
		}
	}
	r, err := inst.FPDFAnnot_GetRect(&requests.FPDFAnnot_GetRect{Annotation: an})
	if err != nil {
		out.Problem = "it has no place on the page"
		return
	}
	x, y := float64(r.Rect.Left+r.Rect.Right)/2, float64(r.Rect.Top+r.Rect.Bottom)/2
	click := func() {
		inst.FORM_OnLButtonDown(&requests.FORM_OnLButtonDown{FormHandle: form, Page: pg, PageX: x, PageY: y})
		inst.FORM_OnLButtonUp(&requests.FORM_OnLButtonUp{FormHandle: form, Page: pg, PageX: x, PageY: y})
	}
	key := func(k enums.FWL_VKEYCODE) {
		inst.FORM_OnKeyDown(&requests.FORM_OnKeyDown{FormHandle: form, Page: pg, NKeyCode: k})
		inst.FORM_OnKeyUp(&requests.FORM_OnKeyUp{FormHandle: form, Page: pg, NKeyCode: k})
	}
	focus := func() bool {
		_, err := inst.FORM_SetFocusedAnnot(&requests.FORM_SetFocusedAnnot{FormHandle: form, Annotation: an})
		return err == nil
	}
	blur := func() { inst.FORM_ForceToKillFocus(&requests.FORM_ForceToKillFocus{FormHandle: form}) }
	value := func() string {
		v, err := inst.FPDFAnnot_GetFormFieldValue(&requests.FPDFAnnot_GetFormFieldValue{FormHandle: form, Annotation: an})
		if err != nil {
			return ""
		}
		return v.FormFieldValue
	}
	typeText := func() {
		if !focus() {
			out.Problem = "omni couldn't put the cursor in it"
			return
		}
		inst.FORM_SelectAllText(&requests.FORM_SelectAllText{FormHandle: form, Page: pg})
		inst.FORM_ReplaceSelection(&requests.FORM_ReplaceSelection{FormHandle: form, Page: pg, Text: f.Text})
		blur()
		if Lines(value()) != Lines(f.Text) {
			out.Problem = "omni couldn't type that into it: it may be longer than the field takes"
		}
	}
	if kind == "check box" && !f.IsOn {
		// A check box asked for in words: "yes", "off".
		f.On, f.IsOn = OnOff(f.Text)
	}
	// Whether the fill is of the right shape for the field.
	if kind == "check box" && !f.IsOn {
		out.Problem = "it is a check box: it takes true or false"
		return
	}
	if kind != "check box" && f.IsOn {
		out.Problem = "it isn't a check box: it takes text, not true or false"
		return
	}
	switch kind {
	case "text":
		typeText()
	case "check box":
		cur, err := inst.FPDFAnnot_IsChecked(&requests.FPDFAnnot_IsChecked{FormHandle: form, Annotation: an})
		if err != nil {
			out.Problem = "omni can't tell whether it is ticked"
			return
		}
		if cur.IsChecked != f.On {
			click()
			blur()
		}
		if now, err := inst.FPDFAnnot_IsChecked(&requests.FPDFAnnot_IsChecked{FormHandle: form, Annotation: an}); err != nil || now.IsChecked != f.On {
			out.Problem = "omni couldn't change it"
		}
	case "radio button":
		ev, err := inst.FPDFAnnot_GetFormFieldExportValue(&requests.FPDFAnnot_GetFormFieldExportValue{FormHandle: form, Annotation: an})
		if err != nil {
			return
		}
		out.Options = append(out.Options, ev.Value)
		if !strings.EqualFold(strings.TrimSpace(f.Text), ev.Value) {
			return
		}
		out.matched = true
		if c, err := inst.FPDFAnnot_IsChecked(&requests.FPDFAnnot_IsChecked{FormHandle: form, Annotation: an}); err == nil && !c.IsChecked {
			click()
			blur()
		}
		if now, err := inst.FPDFAnnot_IsChecked(&requests.FPDFAnnot_IsChecked{FormHandle: form, Annotation: an}); err != nil || !now.IsChecked {
			out.Problem = "omni couldn't pick it"
		}
	case "combo box", "list box":
		oc, err := inst.FPDFAnnot_GetOptionCount(&requests.FPDFAnnot_GetOptionCount{FormHandle: form, Annotation: an})
		if err != nil {
			out.Problem = "omni can't read its choices"
			return
		}
		var opts []string
		at := -1
		for i := 0; i < oc.OptionCount && i < MaxListed; i++ {
			l, err := inst.FPDFAnnot_GetOptionLabel(&requests.FPDFAnnot_GetOptionLabel{FormHandle: form, Annotation: an, Index: i})
			label := ""
			if err == nil {
				label = l.OptionLabel
			}
			opts = append(opts, label)
			if at < 0 && label != "" && strings.EqualFold(strings.TrimSpace(f.Text), strings.TrimSpace(label)) {
				at = i
			}
		}
		out.Options = opts
		edits := false
		if fl, err := inst.FPDFAnnot_GetFormFieldFlags(&requests.FPDFAnnot_GetFormFieldFlags{FormHandle: form, Annotation: an}); err == nil {
			edits = kind == "combo box" && int(fl.Flags)&choiceFlagEdit != 0
		}
		switch {
		case at < 0 && edits:
			typeText()
		case at < 0:
			out.Problem = "it has no such choice"
		case kind == "list box":
			// A list takes the keyboard: Home to the first choice, Down to the
			// one wanted.
			if !focus() {
				out.Problem = "omni couldn't put the cursor in it"
				return
			}
			key(enums.FWL_VKEY_Home)
			for i := 0; i < at; i++ {
				key(enums.FWL_VKEY_Down)
			}
			blur()
			if s, err := inst.FPDFAnnot_IsOptionSelected(&requests.FPDFAnnot_IsOptionSelected{FormHandle: form, Annotation: an, Index: at}); err != nil || !s.IsOptionSelected {
				out.Problem = "omni couldn't pick it"
			}
		default:
			// A drop-down shows the choice it is on in its text as the arrow
			// keys move through them, so walk until it is the one wanted: down
			// from where it is, then up if that didn't find it.
			if !focus() {
				out.Problem = "omni couldn't put the cursor in it"
				return
			}
			shown := func() string {
				t, err := inst.FORM_GetFocusedText(&requests.FORM_GetFocusedText{FormHandle: form, Page: pg})
				if err != nil {
					return ""
				}
				return strings.TrimSpace(t.FocusedText)
			}
			target := strings.TrimSpace(opts[at])
			for _, k := range []enums.FWL_VKEYCODE{enums.FWL_VKEY_Down, enums.FWL_VKEY_Up} {
				for n := 0; n <= len(opts) && !strings.EqualFold(shown(), target); n++ {
					key(k)
				}
			}
			blur()
			if !strings.EqualFold(strings.TrimSpace(value()), target) {
				out.Problem = "omni couldn't pick it"
			}
		}
	default:
		out.Problem = "omni can't fill a " + kind + " field"
	}
}

// Lines is text with every kind of line end as a plain newline.
func Lines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// OnOff reads a word for a check box that is ticked or not.
func OnOff(s string) (on, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "yes", "y", "on", "true", "ticked", "checked", "x", "1":
		return true, true
	case "no", "n", "off", "false", "unticked", "unchecked", "0":
		return false, true
	}
	return false, false
}
