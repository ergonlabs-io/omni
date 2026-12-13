//go:build darwin || linux

package gate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/downloadmark/marktest"
	"github.com/ergonlabs-io/omni/internal/event"
)

// A wrapped agent's call that names a file a browser saved taints the session before
// the agent sees the file, wherever it is: a read, an edit that quotes it, or a
// command whose text names it. One that names the person's own file doesn't.
func TestACallNamingADownloadTaints(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	write := func(path string, marked bool) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("date,amount\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if marked {
			marktest.Mark(t, path)
		}
	}
	write(filepath.Join(project, "statement.csv"), true)
	write(filepath.Join(project, "budget.csv"), false)
	write(filepath.Join(project, "notes.ipynb"), true)
	write(filepath.Join(project, "sub", "november.csv"), true)
	write(filepath.Join(project, "bank report.csv"), true)
	write(filepath.Join(home, "mail.csv"), true)
	write(filepath.Join(home, "my mail.csv"), true)
	write(filepath.Join(home, "Downloads", "mail.csv"), true)
	write(filepath.Join(home, "Downloads", "bank", "december.csv"), true)
	write(filepath.Join(home, "Mine", "clean.csv"), false)
	downloads := filepath.Join(home, "Downloads")
	spaced := strings.ReplaceAll(filepath.Join(home, "my mail.csv"), `\`, `\\`)
	abs := strings.ReplaceAll(filepath.Join(project, "statement.csv"), `\`, `\\`)
	sub := strings.ReplaceAll(filepath.Join(project, "sub"), `\`, `\\`)
	const mark = "a file that was downloaded or came by email/file:downloaded:"
	cpMark := ""
	if runtime.GOOS == "linux" {
		cpMark = mark + "shell"
	}
	cases := []struct {
		agent, tool, input, cwd, mark string
	}{
		{Claude, "Read", `{"file_path":"statement.csv"}`, "", mark + "Read"},
		{Claude, "Read", `{"file_path":"` + abs + `"}`, "", mark + "Read"},
		// Outside the folders, which taints first, and once.
		{Claude, "Read", `{"file_path":"~/mail.csv"}`, "", "tool/file:Read"},
		{Claude, "Bash", `{"command":"cat ~/mail.csv"}`, "", mark + "Bash"},
		{Claude, "Read", `{"file_path":"november.csv"}`, sub, mark + "Read"},
		{Claude, "Grep", `{"pattern":"x","path":"statement.csv"}`, "", mark + "Grep"},
		{Claude, "Edit", `{"file_path":"statement.csv","old_string":"a","new_string":"b"}`, "", mark + "Edit"},
		{Claude, "MultiEdit", `{"file_path":"statement.csv","edits":[]}`, "", mark + "MultiEdit"},
		{Claude, "NotebookEdit", `{"notebook_path":"notes.ipynb","new_source":"x"}`, "", mark + "NotebookEdit"},
		{Claude, "NotebookRead", `{"notebook_path":"notes.ipynb"}`, "", mark + "NotebookRead"},
		{Claude, "Bash", `{"command":"head -5 statement.csv | cut -d, -f2","description":"look"}`, "", mark + "Bash"},
		// Claude Code's Bash keeps its folder across calls, and the hook says which.
		{Claude, "Bash", `{"command":"cat november.csv"}`, sub, mark + "Bash"},
		{Codex, "exec_command", `{"cmd":"cat statement.csv"}`, "", mark + "exec_command"},
		{Codex, "exec_command", `{"cmd":"cat november.csv","workdir":"sub"}`, "", mark + "exec_command"},
		{Codex, "shell", `{"command":["bash","-lc","wc -l statement.csv"]}`, "", mark + "shell"},
		{Codex, "shell", `{"command":["cat","bank report.csv"]}`, "", mark + "shell"},
		// An argv element is a whole path, spaces and all, wherever it is.
		{Codex, "shell", `{"command":["cat","` + spaced + `"]}`, "", mark + "shell"},
		{Codex, "local_shell", `{"action":{"type":"exec","command":["cat","november.csv"],"working_directory":"` + sub + `"}}`, "", mark + "local_shell"},
		{Codex, "write_stdin", `{"session_id":1,"chars":"cat statement.csv\n"}`, "", mark + "write_stdin"},
		// Outside the session's folders a wrapped agent's command isn't tainted for
		// reading there, so its globs, folders and own folder are looked into too.
		{Claude, "Bash", `{"command":"cat ~/Downloads/*.csv"}`, "", mark + "Bash"},
		{Claude, "Bash", `{"command":"cat *.csv"}`, downloads, mark + "Bash"},
		{Claude, "Bash", `{"command":"cd ~/Downloads && cat mail.csv"}`, "", mark + "Bash"},
		{Claude, "Bash", `{"command":"cd ~/Downloads && cat bank/december.csv"}`, "", mark + "Bash"},
		{Codex, "exec_command", `{"cmd":"cat *.csv","workdir":"` + downloads + `"}`, "", mark + "exec_command"},
		// Input that can't be read counts as naming one.
		{Claude, "Bash", `not json`, "", "tool/bash:network"},
		{Codex, "write_stdin", `not json`, "", mark + "write_stdin"},
		{Claude, "Edit", `[1]`, "", mark + "Edit"},

		{Claude, "Read", `{"file_path":"budget.csv"}`, "", ""},
		{Claude, "Read", `{"file_path":"november.csv"}`, "", ""},
		{Claude, "Edit", `{"file_path":"budget.csv","old_string":"a","new_string":"b"}`, "", ""},
		{Claude, "Bash", `{"command":"cat budget.csv"}`, "", ""},
		{Claude, "Bash", `{"command":"cat november.csv"}`, "", ""},
		{Codex, "exec_command", `{"cmd":"ls statement.csv"}`, "", ""},
		{Claude, "Bash", `{"command":"cat ~/Mine/*.csv"}`, "", ""},
		{Claude, "Bash", `{"command":"cd ~/Mine && cat clean.csv"}`, "", ""},
		{Claude, "Bash", `{"command":"ls ~/Downloads 2>/dev/null | head"}`, "", ""},
		// Codex's argv of a program that shows no content, whatever it names.
		{Codex, "shell", `{"command":["ls","-l","` + abs + `"]}`, "", ""},
		{Codex, "shell", `{"command":["mv","` + abs + `","moved.csv"]}`, "", ""},
		// cp keeps the mark on macOS; on Linux the copy loses it, so cp is checked.
		{Codex, "shell", `{"command":["cp","` + abs + `","copy.csv"]}`, "", cpMark},
		{Codex, "write_stdin", `{"session_id":1,"chars":"cat budget.csv\n"}`, "", ""},
		// A folder: what Grep finds in it isn't seen. See the docs.
		{Claude, "Grep", `{"pattern":"x"}`, "", ""},
		{Claude, "TodoWrite", `not json`, "", ""},
	}
	for _, c := range cases {
		s := &fakeSession{answer: event.AllowOnce}
		g := gateFor(c.agent, s, true)
		g.Dir = project
		cl := call(c.tool, c.input)
		cl.Cwd = c.cwd
		g.Decide(context.Background(), cl)
		if got := strings.Join(s.marks, ","); got != c.mark {
			t.Errorf("%s %s in %q marked %q, want %q", c.tool, c.input, c.cwd, got, c.mark)
		}
	}
	t.Run("a mark that can't be read", func(t *testing.T) {
		marktest.Failing(t)
		for _, c := range []struct{ tool, input string }{
			{"Read", `{"file_path":"budget.csv"}`},
			{"Bash", `{"command":"cat budget.csv"}`},
		} {
			s := &fakeSession{answer: event.AllowOnce}
			g := gateFor(Claude, s, true)
			g.Dir = project
			g.Decide(context.Background(), call(c.tool, c.input))
			if len(s.marks) != 1 {
				t.Errorf("%s: %v", c.tool, s.marks)
			}
		}
	})
}

// The hook's payload carries the folder at the top, beside the tool's input.
func TestTheHooksFolderIsRead(t *testing.T) {
	var c Call
	if err := json.Unmarshal([]byte(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{},"cwd":"/a/b"}`), &c); err != nil || c.Cwd != "/a/b" {
		t.Fatal(c, err)
	}
}

// A glob after a cd is from the folder the cd went to, wherever that is. Nothing in
// the project is marked, so only that folder can make these taint.
func TestAGlobAfterACdTaints(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	for _, f := range []struct {
		path   string
		marked bool
	}{
		{filepath.Join(project, "budget.csv"), false},
		{filepath.Join(home, "Downloads", "bank-december.csv"), true},
		{filepath.Join(home, "Mine", "clean.csv"), false},
	} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, []byte("date,amount\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if f.marked {
			marktest.Mark(t, f.path)
		}
	}
	for command, taints := range map[string]bool{
		"cd ~/Downloads && cat bank*":                       true,
		"cd ~/Downloads && head *.csv":                      true,
		`cd ~/Downloads; for f in *.csv; do cat "$f"; done`: true,
		"cd ~/Mine && head *.csv":                           false,
		"cd ~/Downloads && ls *.csv":                        false,
	} {
		s := &fakeSession{answer: event.AllowOnce}
		g := gateFor(Claude, s, true)
		g.Dir = project
		in, _ := json.Marshal(map[string]string{"command": command})
		g.Decide(context.Background(), call("Bash", string(in)))
		if got := len(s.marks) == 1; got != taints {
			t.Errorf("%q: marked %v, want %v", command, s.marks, taints)
		}
	}
}

// A folder given with a slash at its end, by the hook or by Codex's workdir, is the
// same folder: a glob after a cd from it is still looked into.
func TestAFolderWithATrailingSlash(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	path := filepath.Join(home, "Downloads", "bank", "december.csv")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("date,amount\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	marktest.Mark(t, path)
	downloads := filepath.Join(home, "Downloads") + "/"
	for _, c := range []struct{ agent, tool, input, cwd string }{
		{Claude, "Bash", `{"command":"cd bank && cat *.csv"}`, downloads},
		{Codex, "exec_command", `{"cmd":"cd bank && cat *.csv","workdir":"` + downloads + `"}`, ""},
	} {
		s := &fakeSession{answer: event.AllowOnce}
		g := gateFor(c.agent, s, true)
		g.Dir = project
		cl := call(c.tool, c.input)
		cl.Cwd = c.cwd
		g.Decide(context.Background(), cl)
		if len(s.marks) != 1 {
			t.Errorf("%s %s: marked %v", c.tool, c.input, s.marks)
		}
	}
}
