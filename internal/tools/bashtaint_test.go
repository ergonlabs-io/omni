//go:build unix

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// granting is a sandbox whose commands can read folders a person granted beyond the
// project, as a session's can after a folder grant.
type granting struct {
	Unconfined
	reads []string
}

func (g granting) Confine(cmd Command) (Command, error) {
	cmd.Reads = g.reads
	return cmd, nil
}

// grantedFolder makes a folder outside the project, with a file in it, and a sandbox
// that lets commands read it.
func grantedFolder(t *testing.T, env *Env) (dir, file string) {
	t.Helper()
	dir, err := project.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file = writeFile(t, dir, "notes.md", "downloaded words\n")
	env.Sandbox = granting{reads: []string{dir}}
	return dir, file
}

// The same outside file taints the session whether read shows it or a command prints it.
func TestReadAndBashTaintAlikeForAGrantedFile(t *testing.T) {
	env, sink := newEnv(t)
	_, file := grantedFolder(t, &env)
	if _, res := runRead(t, env, readInput{Path: file}); res.IsError {
		t.Fatal(string(res.Output))
	}
	markedBeforeOutput(t, sink.snapshot(), "file:read")

	sink = &recordingSink{}
	env.Sink = sink
	out, res := runBash(t, newBash(t), env, bashInput{Command: "cat " + file})
	if res.IsError || !strings.Contains(out.Output, "downloaded words") {
		t.Fatal(string(res.Output))
	}
	markedBeforeOutput(t, sink.snapshot(), "file:bash")
}

func TestBashReadingAGrantedFolderTaints(t *testing.T) {
	env, _ := newEnv(t)
	dir, file := grantedFolder(t, &env)
	if err := os.Symlink(file, filepath.Join(env.Workspace, "notes.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(env.Workspace, "downloads")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, env.Workspace, "a.txt", "mine\n")
	for name, command := range map[string]string{
		"by its path":                   "cat " + file,
		"a search of the folder":        "grep -rn words " + dir,
		"through a link in the project": "cat notes.md",
		"through a linked folder":       "head downloads/notes.md",
		"by a flag's value":             "grep --file=" + file + " a.txt",
		"a path stuck to a flag":        "grep -f" + file + " a.txt",
		"a glob":                        "cat *.md",
		"from home":                     "cat ~/notes.md",
		"in a pipeline":                 "cat a.txt | grep -rn words " + dir,
		"following links below it":      "grep -Rn words .",
		"a command that isn't read-only, over the project only": "cp a.txt b.txt && cat b.txt",
		"a shell expansion": `cat "$(echo ` + file + `)"`,
	} {
		t.Run(name, func(t *testing.T) {
			sink := &recordingSink{}
			env.Sink = sink
			if _, res := runBash(t, newBash(t), env, bashInput{Command: command}); res.Output == nil {
				t.Fatal("no result")
			}
			markedBeforeOutput(t, sink.snapshot(), "file:bash")
		})
	}
}

// A command that only reads the project shows nothing from outside it, grant or no.
func TestBashOverTheProjectOnlyDoesntTaint(t *testing.T) {
	env, _ := newEnv(t)
	grantedFolder(t, &env)
	writeFile(t, env.Workspace, "a.txt", "mine\n")
	writeFile(t, env.Workspace, "sub/b.txt", "mine too\n")
	if err := os.Symlink(filepath.Join(env.Workspace, "a.txt"), filepath.Join(env.Workspace, "c.txt")); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		"cat a.txt",
		"cat " + filepath.Join(env.Workspace, "sub", "b.txt"),
		"cat c.txt",
		"grep -rn mine .",
		"ls -la sub && wc -l a.txt sub/b.txt",
		"head -n 1 a.txt | tr a-z A-Z",
		"grep -e missing-file-name a.txt",
		"find . -name b.txt",
	} {
		t.Run(command, func(t *testing.T) {
			sink := &recordingSink{}
			env.Sink = sink
			runBash(t, newBash(t), env, bashInput{Command: command})
			if got := taints(sink.snapshot()); len(got) != 0 {
				t.Fatal(got)
			}
		})
	}
}

// The system, toolchains and the like are readable by every command, so they are no
// reason to taint: only what a person granted is.
func TestBashReadingTheSystemDoesntTaint(t *testing.T) {
	// No grant: nothing a command can read beyond the project is a person's.
	env, sink := newEnv(t)
	env.Sandbox = granting{}
	runBash(t, newBash(t), env, bashInput{Command: "cat /etc/hosts > copy.txt; ls /usr/bin | head -n 1"})
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatal(got)
	}
	// With one, a read-only look at the system still names nothing of it.
	grantedFolder(t, &env)
	runBash(t, newBash(t), env, bashInput{Command: "cat /etc/hosts; ls /usr/bin"})
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatal(got)
	}
}

// A command in the background, or one that moves there, is marked before it starts,
// so what it prints, read as a task's output later, comes after the mark.
func TestBashInTheBackgroundWithAGrantTaintsBeforeItsOutput(t *testing.T) {
	for name, in := range map[string]bashInput{
		"background": {Command: "cat a.txt", Background: true},
		"moved":      {Command: "cat a.txt; sleep 1", TimeoutMs: 50},
	} {
		t.Run(name, func(t *testing.T) {
			env, sink := newEnv(t)
			grantedFolder(t, &env)
			writeFile(t, env.Workspace, "a.txt", "mine\n")
			b := newBash(t)
			out, res := runBash(t, b, env, in)
			if res.IsError || out.TaskID == "" {
				t.Fatal(string(res.Output))
			}
			if got := taints(sink.snapshot()); len(got) != 1 || got[0] != "file:bash" {
				t.Fatal(got)
			}
			eventually(t, "the task ends", func() bool {
				st, ok := b.Processes.Status(out.TaskID)
				return ok && st.State != event.TaskRunning
			})
			if read, res := runBash(t, b, env, bashInput{Task: out.TaskID}); res.IsError || !strings.Contains(read.Output, "mine") {
				t.Fatal(string(res.Output))
			}
			markedBeforeOutput(t, sink.snapshot(), "file:bash")
		})
	}
}

// A mark that can't be written means the command doesn't run.
func TestABashReadWhoseTaintCantBeRecordedDoesntRun(t *testing.T) {
	env, _ := newEnv(t)
	_, file := grantedFolder(t, &env)
	sink := &unmarkable{}
	env.Sink = sink
	res, err := newBash(t).Run(context.Background(), newCall(t, "bash", bashInput{Command: "cat " + file}), env)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || strings.Contains(string(res.Output), "downloaded words") {
		t.Fatal(string(res.Output))
	}
	for _, item := range sink.snapshot() {
		if c, ok := item.Body.(event.ToolCall); ok && strings.Contains(string(c.RawOutput), "downloaded words") {
			t.Fatalf("%+v", c)
		}
	}
}
