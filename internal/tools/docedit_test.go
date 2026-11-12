package tools

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func bashCall(t *testing.T, command string, extra map[string]any) json.RawMessage {
	t.Helper()
	in := map[string]any{"command": command}
	for k, v := range extra {
		in[k] = v
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPlainWordsReadsOnlyWhatTheShellWouldNotChange(t *testing.T) {
	for line, want := range map[string][]string{
		`omni doc edit r.docx --hash sha256:ab --edit '{"op":"replace","at":"p1","find":"a b","with":"$HOME"}'`: {"omni", "doc", "edit", "r.docx", "--hash", "sha256:ab", "--edit", `{"op":"replace","at":"p1","find":"a b","with":"$HOME"}`},
		`  omni doc edit "my file.docx" --hash=h --edit='{}'  `:                                                 {"omni", "doc", "edit", "my file.docx", "--hash=h", "--edit={}"},
		"omni\tdoc edit a/b-c_d.xlsx": {"omni", "doc", "edit", "a/b-c_d.xlsx"},
	} {
		got, ok := plainWords(line)
		if !ok || !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q %v\nwant %q", line, got, ok, want)
		}
	}
	for _, line := range []string{
		"",
		"omni doc edit r.docx; rm -rf x",
		"omni doc edit r.docx && touch ran",
		"omni doc edit r.docx | cat",
		"omni doc edit r.docx > out",
		"omni doc edit r.docx &",
		"omni doc edit $FILE",
		"omni doc edit `which r.docx`",
		"omni doc edit $(echo r.docx)",
		`omni doc edit "$FILE"`,
		`omni doc edit "a\"b"`,
		"omni doc edit *.docx",
		"omni doc edit r.docx --edit {a,b}",
		"omni doc edit ~/r.docx",
		`omni doc edit r\.docx`,
		"omni doc edit r.docx # comment",
		"omni doc edit r.docx\ntouch ran",
		"omni doc edit 'unclosed",
		`omni doc edit "unclosed`,
		"omni doc edit (r.docx)",
	} {
		if got, ok := plainWords(line); ok {
			t.Errorf("%q was read as plain: %q", line, got)
		}
	}
}

func TestPlainDocEditReadsTheRequestOmniDocWouldSend(t *testing.T) {
	ws := t.TempDir()
	env := Env{Workspace: ws, Sandbox: Unconfined{}}
	edit := `{"op":"replace","at":"p1","find":"a","with":"b"}`
	req, ok := plainDocEdit(bashCall(t, "omni doc edit r.docx --hash h --edit '"+edit+"' --out o.docx --json", nil), env)
	if !ok || req.Verb != "edit" || req.Cwd != ws || req.Hash != "h" || req.Out != "o.docx" || !req.JSON ||
		!slices.Equal(req.Files, []string{"r.docx"}) || len(req.Edits) != 1 || string(req.Edits[0]) != edit {
		t.Fatalf("%v %+v", ok, req)
	}

	// --edits is read from the workspace, now.
	if err := os.WriteFile(filepath.Join(ws, "edits.json"), []byte("["+edit+","+edit+"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	req, ok = plainDocEdit(bashCall(t, "omni doc edit r.docx --hash h --edits edits.json", nil), env)
	if !ok || len(req.Edits) != 2 {
		t.Fatalf("%v %+v", ok, req)
	}

	for name, c := range map[string]struct {
		command string
		extra   map[string]any
		env     Env
	}{
		"another verb":         {command: "omni doc read r.docx"},
		"another program":      {command: "omni-doc edit r.docx --hash h --edit '{}'"},
		"an assignment":        {command: "X=1 omni doc edit r.docx --hash h --edit '{}'"},
		"a path to omni":       {command: "./omni doc edit r.docx --hash h --edit '{}'"},
		"no hash":              {command: "omni doc edit r.docx --edit '{}'"},
		"help":                 {command: "omni doc edit --help"},
		"bad edit":             {command: "omni doc edit r.docx --hash h --edit '[1,'"},
		"stdin edits":          {command: "omni doc edit r.docx --hash h --edits -"},
		"missing edits":        {command: "omni doc edit r.docx --hash h --edits none.json"},
		"background":           {command: "omni doc edit r.docx --hash h --edit '{}'", extra: map[string]any{"background": true}},
		"escalated":            {command: "omni doc edit r.docx --hash h --edit '{}'", extra: map[string]any{"escalate": "network", "justification": "x"}},
		"a terminal":           {command: "omni doc edit r.docx --hash h --edit '{}'", extra: map[string]any{"tty": true}},
		"unreadable edits":     {command: "omni doc edit r.docx --hash h --edits edits.json", env: Env{Workspace: ws, Sandbox: denyReads{}}},
		"no workspace":         {command: "omni doc edit r.docx --hash h --edit '{}'", env: Env{Sandbox: Unconfined{}}},
		"a compound":           {command: "omni doc edit r.docx --hash h --edit '{}' && touch ran"},
		"a directory of edits": {command: "omni doc edit r.docx --hash h --edits ."},
	} {
		e := env
		if c.env.Sandbox != nil {
			e = c.env
		}
		if req, ok := plainDocEdit(bashCall(t, c.command, c.extra), e); ok {
			t.Errorf("%s: read as %+v", name, req)
		}
	}
}

// denyReads is a sandbox that lets nothing be read.
type denyReads struct{ Unconfined }

func (denyReads) CheckRead(string) error { return errors.New("not readable") }
