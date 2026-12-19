package docs

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// fillForm fills a PDF's form into a new copy in the worker's output
// directory. It refuses, in plain words, a PDF it can't fill without harm: one
// with no form (a flat or scanned page), an XFA form, a signed or protected
// one. If any field can't be filled it saves nothing and names each, so the
// person's request can be put right in one go.
func (s *pdfSession) fillForm(req Request, j job, res *Result) error {
	if !sameHash(req.Hash, res.Hash) {
		return staleError(req.Input)
	}
	info, err := s.inventory()
	if err != nil {
		return err
	}
	name := s.name
	switch {
	case info.Encrypted:
		return errorf(Refused, "%s is protected with a password or restrictions, so omni can't fill it in without risking the file. %s", name, StopSentence)
	case info.Form == "":
		return errorf(Refused, "%s has no form fields to fill: it is a flat page or a scan, where the blanks are only drawn. omni can't fill it in. %s Tell the person that, and that they can type onto it in Preview (the Markup toolbar's Text tool) or print it and write on it. If they want help, read the page and tell them what each blank asks for.", name, StopSentence)
	case info.Form != "AcroForm":
		return errorf(Refused, "%s has an older kind of form (XFA) that only some programs can fill, and omni can't fill it. %s Tell the person that, and that Adobe Acrobat Reader can fill it.", name, StopSentence)
	case len(info.Signed) > 0:
		return errorf(Refused, "%s has been signed, and filling in a signed form would break its signature, so omni won't. %s", name, StopSentence)
	}
	// A check box asked for in words ("yes") is asked for as on or off.
	for i, f := range req.Fill {
		for _, pf := range info.Fields {
			if pf.Name == f.Name && pf.Type == "check box" && !f.IsOn {
				if on, ok := pdfium.OnOff(f.Text); ok {
					req.Fill[i].On, req.Fill[i].IsOn = on, true
				}
			}
		}
	}
	fills := make([]pdfium.Fill, len(req.Fill))
	for i, f := range req.Fill {
		fills[i] = pdfium.Fill{Name: f.Name, Text: f.Text, On: f.On, IsOn: f.IsOn}
	}
	var data []byte
	var filled []pdfium.Filled
	if err := s.do(func(d *pdfium.Document) (err error) {
		data, filled, err = d.FillForm(fills)
		return err
	}); err != nil {
		return err
	}
	if data == nil {
		res.PDF = info
		for _, f := range filled {
			res.Unfilled = append(res.Unfilled, FilledField{Name: f.Name, Problem: f.Problem, Options: f.Options})
		}
		return nil
	}
	if !looksPDF(data) {
		return errorf(Failed, "The PDF engine saved something that isn't a PDF, so nothing was changed.")
	}
	// The copy is opened again, as a person's reader would, and must hold what
	// was asked.
	back := &pdfSession{cfg: s.cfg, data: data, name: name}
	defer back.close()
	if err := back.start(); err != nil {
		return errorf(Failed, "The filled copy of %s couldn't be opened again, so nothing was changed.", name)
	}
	after, err := back.inventory()
	if err != nil {
		return errorf(Failed, "The filled copy of %s couldn't be read again, so nothing was changed.", name)
	}
	if bad := holdsFills(after.Fields, req.Fill); bad != "" {
		return errorf(Failed, "The filled copy of %s doesn't hold what was asked for %s, so nothing was changed.", name, quote(bad, 80))
	}
	out := filepath.Join(j.Dir, outDir)
	if err := os.Mkdir(out, 0o700); err != nil {
		return errorf(Failed, "The document worker couldn't make its output directory.")
	}
	saved := filepath.Join(out, "filled.pdf")
	if err := os.WriteFile(saved, data, 0o600); err != nil {
		return errorf(Failed, "The document worker couldn't write the filled copy.")
	}
	res.Saved, res.SavedHash = saved, HashOf(data)
	res.Applied = []Applied{{Op: "fill", Changes: len(req.Fill)}}
	return nil
}

// holdsFills is the name of the first field a re-read form doesn't hold the
// fill's value in, or empty if every one does.
func holdsFills(fields []PDFField, fills []FormFill) string {
	for _, f := range fills {
		var got *PDFField
		for i := range fields {
			if fields[i].Name == f.Name {
				got = &fields[i]
				break
			}
		}
		if got == nil {
			return f.Name
		}
		switch got.Type {
		case "check box":
			if got.Checked != f.On {
				return f.Name
			}
		case "radio button":
			if !got.Checked || !strings.EqualFold(strings.TrimSpace(got.Value), strings.TrimSpace(f.Text)) {
				return f.Name
			}
		case "combo box", "list box":
			if !strings.EqualFold(strings.TrimSpace(got.Value), strings.TrimSpace(f.Text)) {
				return f.Name
			}
		default:
			if pdfium.Lines(got.Value) != pdfium.Lines(f.Text) {
				return f.Name
			}
		}
	}
	return ""
}
