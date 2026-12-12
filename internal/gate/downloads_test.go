//go:build darwin || linux

package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/downloadmark/marktest"
	"github.com/ergonlabs-io/omni/internal/event"
)

// A wrapped agent's call that names a file a browser saved taints the session before
// the agent sees the file, wherever it is: a read, an edit that quotes it, or a
// command whose words name it. One that names the person's own file doesn't.
func TestACallNamingADownloadTaints(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	for _, name := range []string{"statement.csv", "budget.csv"} {
		if err := os.WriteFile(filepath.Join(project, name), []byte("date,amount\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	marktest.Mark(t, filepath.Join(project, "statement.csv"))
	abs := strings.ReplaceAll(filepath.Join(project, "statement.csv"), `\`, `\\`)
	const mark = "a file that was downloaded or came by email/file:downloaded:"
	cases := []struct {
		agent, tool, input, mark string
	}{
		{Claude, "Read", `{"file_path":"statement.csv"}`, mark + "Read"},
		{Claude, "Read", `{"file_path":"` + abs + `"}`, mark + "Read"},
		{Claude, "Grep", `{"pattern":"x","path":"statement.csv"}`, mark + "Grep"},
		{Claude, "Edit", `{"file_path":"statement.csv","old_string":"a","new_string":"b"}`, mark + "Edit"},
		{Claude, "Bash", `{"command":"head -5 statement.csv | cut -d, -f2"}`, mark + "Bash"},
		{Codex, "exec_command", `{"cmd":"cat statement.csv"}`, mark + "exec_command"},
		{Codex, "exec_command", `{"cmd":"cat ../` + filepath.Base(project) + `/*.csv","workdir":"sub/.."}`, mark + "exec_command"},
		{Codex, "shell", `{"command":["bash","-lc","wc -l statement.csv"]}`, mark + "shell"},
		{Codex, "shell", `{"command":["cat","statement.csv"]}`, mark + "shell"},

		{Claude, "Read", `{"file_path":"budget.csv"}`, ""},
		{Claude, "Edit", `{"file_path":"budget.csv","old_string":"a","new_string":"b"}`, ""},
		{Claude, "Bash", `{"command":"cat budget.csv"}`, ""},
		{Codex, "exec_command", `{"cmd":"ls"}`, ""},
		// A folder: what Grep finds in it isn't seen. See the docs.
		{Claude, "Grep", `{"pattern":"x"}`, ""},
	}
	if err := os.Mkdir(filepath.Join(project, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		s := &fakeSession{answer: event.AllowOnce}
		g := gateFor(c.agent, s, true)
		g.Dir = project
		if a := g.Decide(context.Background(), call(c.tool, c.input)); !a.Allow {
			t.Fatalf("%s %s: %s", c.tool, c.input, a.Reason)
		}
		if got := strings.Join(s.marks, ","); got != c.mark {
			t.Errorf("%s %s marked %q, want %q", c.tool, c.input, got, c.mark)
		}
	}
}
