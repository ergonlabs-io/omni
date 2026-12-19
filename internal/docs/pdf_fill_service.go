package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// MaxFillFields bounds the fields one fill names.
const MaxFillFields = 500

const fillShape = `{"op":"fill","fields":{"Full name":"Maren Holloway","Newsletter":true,"Branch":"Eastside"}}`

// fillOf reads a PDF edit's JSON: {"op":"fill","fields":{name: value}}, a
// string for text and choices, true or false for a check box. More than one
// edit is more fields.
func fillOf(raw []json.RawMessage) ([]FormFill, error) {
	if len(raw) == 0 {
		return nil, usage("omni doc edit needs a fill: --edit '%s'", fillShape)
	}
	byName := map[string]FormFill{}
	for i, r := range raw {
		bad := func(format string, args ...any) error {
			return usage("edit %d: "+format, append([]any{i + 1}, args...)...)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(r, &keys); err != nil || keys == nil {
			return nil, bad(`it isn't a JSON object such as %s`, fillShape)
		}
		var op string
		if raw, ok := keys["op"]; !ok || json.Unmarshal(raw, &op) != nil || op == "" {
			return nil, bad(`a PDF edit says what it does with "op": the only edit of a PDF is "fill", as %s`, fillShape)
		}
		if op != "fill" {
			return nil, bad(`there is no %s edit of a PDF: the only one is "fill", as %s. A PDF's text can't be changed, and %s`, quote(op, 40), fillShape, StopSentence)
		}
		for k := range keys {
			if k != "op" && k != "fields" {
				return nil, bad(`a fill takes "op" and "fields", not %s`, quote(k, 40))
			}
		}
		fields, ok := keys["fields"]
		if !ok {
			return nil, bad(`a fill needs "fields": the form's field names and what each is to hold, as %s`, fillShape)
		}
		dec := json.NewDecoder(bytes.NewReader(fields))
		dec.UseNumber()
		var vals map[string]any
		if err := dec.Decode(&vals); err != nil || vals == nil {
			return nil, bad(`"fields" is an object of field names and values, as %s`, fillShape)
		}
		for name, v := range vals {
			f := FormFill{Name: name}
			switch x := v.(type) {
			case string:
				f.Text = x
			case bool:
				f.On, f.IsOn = x, true
			case json.Number:
				f.Text = x.String()
			default:
				return nil, bad(`%s needs text, or true or false for a check box. To empty a field give ""`, quote(name, 60))
			}
			byName[name] = f
		}
	}
	if len(byName) == 0 {
		return nil, usage(`a fill names at least one field, as %s`, fillShape)
	}
	if len(byName) > MaxFillFields {
		return nil, usage("a fill names at most %d fields", MaxFillFields)
	}
	out := make([]FormFill, 0, len(byName))
	for _, k := range slices.Sorted(maps.Keys(byName)) {
		out = append(out, byName[k])
	}
	return out, nil
}

// applyFill fills a PDF's form into a new copy, as applyEdit makes an Office
// edit: the result waits in the worker's output until it is installed. A PDF
// is never filled over itself: the person's own copy stays as it is.
func (s *Service) applyFill(ctx context.Context, req docwire.CLIRequest, env tools.Env, file string) (*editJob, error) {
	fill, err := fillOf(req.Edits)
	if err != nil {
		return nil, err
	}
	if req.Out == "" {
		return nil, usage("a PDF is filled into a new file, never over the one it came from: add --out with a new name, such as --out %s", quote(strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))+" filled.pdf", 80))
	}
	target, outWant, err := s.editTarget(req, env, file, isPDF, "PDF")
	if err != nil {
		return nil, err
	}
	if same, err := sameFile(file, target); err != nil || same {
		return nil, usage("--out is the form itself: a PDF is filled into a new file, never over the one it came from, so give --out a new name")
	}
	res, err := s.Client.Do(ctx, Request{Op: OpEdit, Input: file, Hash: req.Hash, Fill: fill})
	if err != nil {
		return nil, err
	}
	if len(res.Unfilled) > 0 {
		res.RemoveOutput()
		return nil, unfilled(filepath.Base(file), res)
	}
	if res.Saved == "" {
		res.RemoveOutput()
		return nil, errorf(Failed, "The document engine saved nothing, so nothing was changed.")
	}
	return &editJob{file: file, target: target, hash: req.Hash, json: req.JSON, res: res, outWant: outWant, check: env.Sandbox.CheckWrite, pdf: true, fill: fill}, nil
}

// unfilled says why a form wasn't filled: each field that couldn't be, and
// what the form has to choose from.
func unfilled(name string, res *Result) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Nothing was filled in %s, and no file was written, because ", name)
	if len(res.Unfilled) == 1 {
		b.WriteString("one field couldn't be:")
	} else {
		b.WriteString("some fields couldn't be:")
	}
	var names []string
	for _, f := range res.Unfilled {
		if f.Problem == "" {
			continue
		}
		fmt.Fprintf(&b, " %s: %s", quote(f.Name, 80), f.Problem)
		if len(f.Options) > 0 {
			q := make([]string, len(f.Options))
			for i, o := range f.Options {
				q[i] = quote(o, 60)
			}
			fmt.Fprintf(&b, " (its choices are %s)", strings.Join(q, ", "))
		}
		b.WriteString(".")
		if strings.HasPrefix(f.Problem, "there is no field") {
			names = append(names, f.Name)
		}
	}
	if len(names) > 0 && res.PDF != nil && len(res.PDF.Fields) > 0 {
		var fs []string
		for _, f := range res.PDF.Fields {
			if f.Hidden || f.ReadOnly || f.Type == "push button" || f.Type == "signature" {
				continue
			}
			fs = append(fs, fmt.Sprintf("%s (%s)", quote(f.Name, 60), f.Type))
		}
		fmt.Fprintf(&b, " The fields it has to fill are: %s. Names are matched exactly.", strings.Join(fs, ", "))
	}
	b.WriteString(" Fix them and run the same command again.")
	return errorf(Invalid, "%s", b.String())
}

// fillReply is what an installed fill says.
func (j *editJob) fillReply() (string, error) {
	if j.json {
		a := editAnswer{Saved: j.target, Hash: j.res.SavedHash, Applied: []appliedEdit{{Op: "fill", Changes: len(j.fill)}}}
		return jsonText("edit", a)
	}
	return fmt.Sprintf("Saved %s, a new copy of the form with %d %s filled in. The original is untouched. The copy has the hash %s. To check it, run omni doc render on it and look at the page.\n",
		filepath.Base(j.target), len(j.fill), map[bool]string{true: "field", false: "fields"}[len(j.fill) == 1], j.res.SavedHash), nil
}

// sameFile tells whether two paths are one file, by name or by link. A path that
// isn't there is no one's.
func sameFile(a, b string) (bool, error) {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true, nil
	}
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, nil
	}
	return os.SameFile(ai, bi), nil
}
