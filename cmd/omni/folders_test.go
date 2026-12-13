package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/event"
)

// argsAgent writes down what it was started with, and leaves when told.
const argsAgent = `#!/bin/sh
case "$1" in
--version) echo "2.1.318 (Claude Code)"; exit ;;
esac
for a in "$@"; do printf '%s\n' "$a"; done > "$ARGS_FILE.tmp"
mv "$ARGS_FILE.tmp" "$ARGS_FILE"
while [ ! -e "$ARGS_FILE.stop" ]; do sleep 0.02; done
`

// A session in a project of several folders starts the agent with all of them, and
// says at the start which read-only one the agent can't keep read-only.
func TestWrappedSessionsStartWithTheProjectsFolders(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			home := socketHome(t)
			dirs := make([]string, 3)
			for i := range dirs {
				dir, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				dirs[i] = dir
			}
			repo, shared, docs := dirs[0], dirs[1], dirs[2]
			vendor := filepath.Join(repo, "vendor")
			if err := os.Mkdir(vendor, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := daemon.NewProjects(home, nil).CreateProject("folders-test", "shop", []event.Folder{
				{Path: repo, Access: event.AccessRW},
				{Path: vendor, Access: event.AccessRO},
				{Path: shared, Access: event.AccessRW},
				{Path: docs, Access: event.AccessRO},
			}); err != nil {
				t.Fatal(err)
			}

			bin := filepath.Join(t.TempDir(), "agent.sh")
			if err := os.WriteFile(bin, []byte(argsAgent), 0o700); err != nil {
				t.Fatal(err)
			}
			conf := fmt.Sprintf("[agents.%s]\nbinary = %q\n", agent, bin)
			if err := os.WriteFile(filepath.Join(home, "omni.conf"), []byte(conf), 0o600); err != nil {
				t.Fatal(err)
			}
			argsFile := filepath.Join(t.TempDir(), "args")
			// Folders, not the bridge: this fake Codex doesn't answer the gate's preflight.
			cmd := exec.Command(os.Args[0], "--no-bridge", agent)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), leashEnv(t), config.HomeEnvVar+"="+home, "ARGS_FILE="+argsFile, "CODEX_HOME="+t.TempDir())
			var output strings.Builder
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cmd.Process.Kill() })
			// A session that saw no traffic goes when it ends, so its log is read now.
			// Codex can't keep a read-only folder from what it runs, and says so; Claude's
			// sandbox, which omni turns on, can, and the note is that it's on.
			said := "read_only_not_kept"
			if agent == "claude" {
				said = "sandbox_chosen"
			}
			waitUntil(t, "the session's log to say it", func() bool { return logSays(t, home, said) })
			waitUntil(t, "the agent to start", func() bool {
				_, err := os.Stat(argsFile)
				return err == nil
			})
			if err := os.WriteFile(argsFile+".stop", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v: %s", err, output.String())
			}
			out := output.String()
			data, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			gaps := warnings(out)

			switch agent {
			case "claude":
				for _, dir := range []string{repo, vendor, shared, docs} {
					if !slices.Contains(args, "--add-dir="+dir) {
						t.Errorf("no %s in %q", dir, args)
					}
				}
				settings := args[0]
				for _, rule := range []string{"Edit(/" + vendor + "/**)", "Edit(/" + docs + "/**)"} {
					if !strings.HasPrefix(settings, "--settings=") || !strings.Contains(settings, rule) {
						t.Errorf("no %s in %q", rule, settings)
					}
				}
				// Claude's sandbox, which omni turns on, keeps them from what it runs too.
				if len(gaps) != 0 {
					t.Errorf("warnings %q", gaps)
				}
				for _, dir := range []string{vendor, docs} {
					if !strings.Contains(settings, `"denyWrite":[`) || !strings.Contains(settings, dir) {
						t.Errorf("no %s in the sandbox's denyWrite: %q", dir, settings)
					}
				}
			case "codex":
				profile, rest := codexProfile(t, args)
				if !slices.Equal(rest, []string{"--add-dir=" + shared}) || !strings.Contains(profile, filepath.Join(home, "run")) {
					t.Errorf("args %q", args)
				}
				// docs is apart from what Codex may write, so its sandbox keeps it.
				if len(gaps) != 1 || !strings.Contains(gaps[0], vendor) || strings.Contains(gaps[0], docs) {
					t.Errorf("warnings %q", gaps)
				}
			}
		})
	}
}

// logSays looks through the files of a home's sessions for text.
func logSays(t *testing.T, home, text string) bool {
	t.Helper()
	found := false
	filepath.WalkDir(filepath.Join(home, "sessions"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || found {
			return nil
		}
		data, err := os.ReadFile(path)
		found = err == nil && strings.Contains(string(data), text)
		return nil
	})
	return found
}
