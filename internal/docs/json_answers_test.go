package docs_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// pinned are the fields testdata/json-fields.txt lists for a verb's result.
func pinned(t *testing.T, verb string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "json-fields.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if v, path, _ := strings.Cut(line, "\t"); v == verb {
			out = append(out, path)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no fields are listed for %s", verb)
	}
	return out
}

// printedPaths are the paths of a decoded JSON value, as the list writes them.
func printedPaths(v any, at string, out map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			path := k
			if at != "" {
				path = at + "." + k
			}
			printedPaths(child, path, out)
		}
	case []any:
		for _, child := range v {
			printedPaths(child, at+"[]", out)
		}
		if len(v) == 0 {
			out[at+"[]"] = true
		}
	default:
		out[at] = true
	}
}

// answered decodes a --json answer and checks that it is the envelope, and that
// everything in its result is a field the list pins for the verb.
func answered(t *testing.T, as string, reply docwire.CLIReply, verb string) map[string]any {
	t.Helper()
	var a struct {
		Version int
		Verb    string
		Result  map[string]any
		Error   any
	}
	if err := json.Unmarshal([]byte(reply.Stdout), &a); err != nil {
		t.Fatalf("%s: %v in %q (%s)", as, err, reply.Stdout, reply.Error)
	}
	if a.Version != docwire.JSONVersion || a.Verb != verb || a.Result == nil || a.Error != nil {
		t.Fatalf("%s: the envelope is %q (%s)", as, reply.Stdout, reply.Error)
	}
	want := pinned(t, as)
	got := map[string]bool{}
	printedPaths(a.Result, "", got)
	for path := range got {
		// A list printed empty, or as null, names no item's fields.
		under := func(w string) bool {
			return w == path || strings.HasPrefix(w, path+".") || strings.HasPrefix(w, path+"[]")
		}
		if !slices.ContainsFunc(want, under) && !slices.ContainsFunc(want, func(w string) bool { return under(w + "[]") }) {
			t.Errorf("%s --json prints %q, which isn't a field its result is pinned to", as, path)
		}
	}
	return a.Result
}

// What each verb prints with --json is the result the field list pins, in the
// envelope: nothing is printed from a type the list doesn't cover.
func TestEveryVerbPrintsItsPinnedResult(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	put(t, r.project, "report.docx", richDocx().zip(t))
	put(t, r.project, "before.docx", richDocx().zip(t))

	read := answered(t, "read", call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{"report.docx"}, JSON: true}), "read")
	hash, _ := read["hash"].(string)
	if !strings.HasPrefix(hash, "sha256:") || read["text"] == "" {
		t.Fatalf("read: %v", read)
	}

	edit := docwire.CLIRequest{Verb: "edit", Files: []string{"report.docx"}, Hash: hash, JSON: true,
		Edits: rawEdits(`{"op":"replace","at":"p3","find":"2025","with":"2026"}`, `{"op":"insert","after":"p3","text":"Added."}`)}
	saved := answered(t, "edit", call(t, svc, s, edit), "edit")
	// An edit is named as the command names it, never as the worker does.
	var ops []string
	for _, a := range saved["applied"].([]any) {
		ops = append(ops, a.(map[string]any)["op"].(string))
	}
	if strings.Join(ops, ",") != "replace,insert" || saved["saved"] != filepath.Join(r.project, "report.docx") {
		t.Fatalf("edit: %v", saved)
	}
	edit.JSON, edit.Hash = false, saved["hash"].(string)
	edit.Edits = rawEdits(`{"op":"replace","at":"p3","find":"2026","with":"2027"}`)
	if reply := call(t, svc, s, edit); reply.Exit != 0 || !strings.Contains(reply.Stdout, "  replace at p3: 1 change\n") {
		t.Fatalf("edit, as text: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}

	reply := call(t, svc, s, docwire.CLIRequest{Verb: "diff", Files: []string{"before.docx", "report.docx"}, JSON: true})
	if d := answered(t, "diff", reply, "diff"); reply.Exit != docwire.ExitFound || d["total"] == float64(0) {
		t.Fatalf("diff: %d %v", reply.Exit, d)
	}

	check := answered(t, "check", call(t, svc, s, docwire.CLIRequest{Verb: "check", Files: []string{"report.docx"}, JSON: true}), "check")
	if check["hash"] == "" || check["check"] == nil {
		t.Fatalf("check: %v", check)
	}

	render := call(t, svc, s, docwire.CLIRequest{Verb: "render", Files: []string{"report.docx"}, Pages: []int{1}, JSON: true})
	if render.Exit != 0 {
		t.Fatalf("render: %d %q", render.Exit, render.Error)
	}
	if got := answered(t, "render", render, "render"); len(got["pages"].([]any)) != 1 {
		t.Fatalf("render: %v", got)
	}
}

// A call that fails with --json prints why in the envelope, with a kind from the
// list docwire keeps, and says and exits as it does without --json.
func TestAFailedCallSaysWhyInJSON(t *testing.T) {
	sr := newServiceRig(t)
	put(t, sr.r.project, "report.docx", richDocx().zip(t))
	put(t, sr.r.project, "notes.txt", []byte("not a document"))
	hash := "sha256:" + strings.Repeat("0", 64)
	for name, c := range map[string]struct {
		req  docwire.CLIRequest
		exit int
		kind string
	}{
		"a missing file":     {docwire.CLIRequest{Verb: "read", Files: []string{"missing.docx"}}, docwire.ExitFailed, docwire.KindInvalid},
		"not a document":     {docwire.CLIRequest{Verb: "check", Files: []string{"notes.txt"}}, docwire.ExitFailed, docwire.KindInvalid},
		"a verb":             {docwire.CLIRequest{Verb: "shred"}, docwire.ExitUsage, docwire.KindUsage},
		"two files":          {docwire.CLIRequest{Verb: "render", Files: []string{"a.docx", "b.docx"}}, docwire.ExitUsage, docwire.KindUsage},
		"an edit's key":      {docwire.CLIRequest{Verb: "edit", Files: []string{"report.docx"}, Hash: hash, Edits: rawEdits(`{"op":"insert","at":"p1"}`)}, docwire.ExitUsage, docwire.KindUsage},
		"no engine":          {docwire.CLIRequest{Verb: "edit", Files: []string{"report.docx"}, Hash: hash, Edits: rawEdits(`{"op":"replace","at":"p1","find":"a","with":"b"}`)}, docwire.ExitUnavailable, docwire.KindUnavailable},
		"no turn to compare": {docwire.CLIRequest{Verb: "diff", Turn: "current"}, docwire.ExitUnavailable, docwire.KindUnavailable},
	} {
		plain := call(t, sr.svc, sr.s, c.req)
		if plain.Exit != c.exit || plain.Error == "" || plain.Stdout != "" {
			t.Errorf("%s: %d %q, printing %q", name, plain.Exit, plain.Error, plain.Stdout)
		}
		c.req.JSON = true
		reply := call(t, sr.svc, sr.s, c.req)
		var a docwire.JSONAnswer
		if err := json.Unmarshal([]byte(reply.Stdout), &a); err != nil {
			t.Errorf("%s: %v in %q", name, err, reply.Stdout)
			continue
		}
		if reply.Exit != c.exit || reply.Error != plain.Error || a.Version != docwire.JSONVersion || a.Verb != c.req.Verb ||
			a.Result != nil || a.Error == nil || a.Error.Kind != c.kind || a.Error.Message != plain.Error {
			t.Errorf("%s with --json: %d %q", name, reply.Exit, reply.Stdout)
		}
		var none struct{}
		if err := docwire.DecodeJSON(reply.Stdout, &none); err == nil || err.Error() != plain.Error {
			t.Errorf("%s: DecodeJSON gave %v", name, err)
		}
	}
}
