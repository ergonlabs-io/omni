package tools

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	req, ok, err := plainDocEdit(bashCall(t, "omni doc edit r.docx --hash h --edit '"+edit+"' --out o.docx --json", nil), env)
	if !ok || err != nil || req.Verb != "edit" || req.Cwd != ws || req.Hash != "h" || req.Out != "o.docx" || !req.JSON ||
		!slices.Equal(req.Files, []string{"r.docx"}) || len(req.Edits) != 1 || string(req.Edits[0]) != edit {
		t.Fatalf("%v %+v", ok, req)
	}

	// --edits is read from the workspace, now.
	if err := os.WriteFile(filepath.Join(ws, "edits.json"), []byte("["+edit+","+edit+"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	req, ok, err = plainDocEdit(bashCall(t, "omni doc edit r.docx --hash h --edits edits.json", nil), env)
	if !ok || err != nil || len(req.Edits) != 2 {
		t.Fatalf("%v %v %+v", ok, err, req)
	}

	// Models write a cd to the folder they are in first: it is read, and the edit is
	// made from there, as the command would have been. The recorded case: a cd, a
	// name with a space, and a value with & in it.
	sub := filepath.Join(ws, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "edits.json"), []byte(edit), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ command, cwd string }{
		{"cd " + ws + ` && omni doc edit "museum hours.xlsx" --hash h --edit '{"op":"set","at":"Sheet1!A2","values":[["V&A && co"]]}'`, ws},
		{"  cd '" + sub + "/' &&omni doc edit r.docx --hash h --edits edits.json", sub},
		{`omni doc edit r.docx --hash h --edit '{"op":"replace","at":"p1","find":"a && b","with":"c"}'`, ws},
	} {
		req, ok, err := plainDocEdit(bashCall(t, c.command, map[string]any{"ask_person": true}), env)
		if !ok || err != nil || req.Cwd != c.cwd || len(req.Edits) != 1 {
			t.Errorf("%s: %v %v %+v", c.command, ok, err, req)
		}
	}

	for name, c := range map[string]struct {
		command string
		extra   map[string]any
		env     Env
	}{
		"another verb":          {command: "omni doc read r.docx"},
		"another program":       {command: "omni-doc edit r.docx --hash h --edit '{}'"},
		"an assignment":         {command: "X=1 omni doc edit r.docx --hash h --edit '{}'"},
		"a path to omni":        {command: "./omni doc edit r.docx --hash h --edit '{}'"},
		"help":                  {command: "omni doc edit --help"},
		"background":            {command: "omni doc edit r.docx --hash h --edit '{}'", extra: map[string]any{"background": true}},
		"escalated":             {command: "omni doc edit r.docx --hash h --edit '{}'", extra: map[string]any{"escalate": "network", "justification": "x"}},
		"a terminal":            {command: "omni doc edit r.docx --hash h --edit '{}'", extra: map[string]any{"tty": true}},
		"no workspace":          {command: "omni doc edit r.docx --hash h --edit '{}'", env: Env{Sandbox: Unconfined{}}},
		"no sandbox":            {command: "omni doc edit r.docx --hash h --edit '{}'", env: Env{Workspace: ws}},
		"a compound":            {command: "omni doc edit r.docx --hash h --edit '{}' && touch ran"},
		"a relative cd":         {command: "cd sub && omni doc edit r.docx --hash h --edit '{}'"},
		"a cd home":             {command: "cd ~ && omni doc edit r.docx --hash h --edit '{}'"},
		"a cd back":             {command: "cd - && omni doc edit r.docx --hash h --edit '{}'"},
		"a cd to a variable":    {command: "cd $HOME && omni doc edit r.docx --hash h --edit '{}'"},
		"two cds":               {command: "cd " + ws + " && cd /tmp && omni doc edit r.docx --hash h --edit '{}'"},
		"a cd and more":         {command: "cd " + ws + " && omni doc edit r.docx --hash h --edit '{}' && touch ran"},
		"a cd with a semicolon": {command: "cd " + ws + "; omni doc edit r.docx --hash h --edit '{}'"},
		"a cd with options":     {command: "cd -P " + ws + " && omni doc edit r.docx --hash h --edit '{}'"},
		"a cd to nothing":       {command: "cd && omni doc edit r.docx --hash h --edit '{}'"},
		"a cd then new":         {command: "cd " + ws + " && omni doc new r.xlsx"},
	} {
		e := env
		if c.env.Sandbox != nil || c.env.Workspace != "" {
			e = c.env
		}
		if req, ok, err := plainDocEdit(bashCall(t, c.command, c.extra), e); ok || err != nil {
			t.Errorf("%s: read as %+v, %v", name, req, err)
		}
	}

	// An edit omni doc would refuse before changing anything is said to be one, with
	// its words, so nobody is asked about a step that can only fail.
	for name, c := range map[string]struct {
		command string
		env     Env
		says    string
	}{
		"no hash":          {command: "cd " + ws + " && omni doc edit r.docx --edit '{}'", says: "needs --hash"},
		"bad edit":         {command: "omni doc edit r.docx --hash h --edit '[1,'", says: "--edit"},
		"stdin edits":      {command: "omni doc edit r.docx --hash h --edits -", says: "stdin"},
		"missing edits":    {command: "omni doc edit r.docx --hash h --edits none.json", says: "none.json"},
		"unreadable edits": {command: "omni doc edit r.docx --hash h --edits edits.json", env: Env{Workspace: ws, Sandbox: denyReads{}}, says: "edits.json"},
		"a directory":      {command: "omni doc edit r.docx --hash h --edits .", says: "--edits"},
	} {
		e := env
		if c.env.Sandbox != nil {
			e = c.env
		}
		req, ok, err := plainDocEdit(bashCall(t, c.command, nil), e)
		if ok || err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v %v %+v", name, ok, err, req)
		}
	}
}

// denyReads is a sandbox that lets nothing be read.
type denyReads struct{ Unconfined }

func (denyReads) CheckRead(string) error { return errors.New("not readable") }
