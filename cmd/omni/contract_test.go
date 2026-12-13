package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
)

// What `omni --help` shows is a promise, and so is how a command fails.

// helpCommands is every subcommand `omni --help` lists, the experimental ones aside.
func helpCommands(t *testing.T) []string {
	t.Helper()
	t.Setenv(experimentalEnv, "")
	_, list, ok := strings.Cut(helpText(), "\nSUBCOMMANDS\n")
	if !ok {
		t.Fatal("help has no SUBCOMMANDS")
	}
	list, _, _ = strings.Cut(list, "\nFLAGS\n")
	var names []string
	for _, line := range strings.Split(list, "\n") {
		if strings.HasPrefix(line, "    ") && len(line) > 17 && line[4] != ' ' && line[16] == ' ' {
			names = append(names, strings.Fields(line)[0])
		}
	}
	if len(names) < 30 {
		t.Fatalf("found only %d commands in help: %v", len(names), names)
	}
	return names
}

func TestEveryCommandIsListedOrHiddenOnPurpose(t *testing.T) {
	listed := helpCommands(t)
	// Names that refuse, or are another way of writing a listed one.
	hidden := []string{"ca", "completions", "route", "help", "version"}
	f, err := parser.ParseFile(token.NewFileSet(), "dispatch.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runSubcommand" {
			return true
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			cc, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, e := range cc.List {
				lit, ok := e.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				name, _ := strconv.Unquote(lit.Value)
				_, experimental := experimentalCommands[name]
				_, deprecated := deprecatedCommands[name]
				if !experimental && !deprecated && !slices.Contains(listed, name) &&
					!slices.Contains(internalCommands, name) && !slices.Contains(hidden, name) {
					t.Errorf("%q runs, and help neither lists it nor hides it on purpose", name)
				}
			}
			return true
		})
		return false
	})
	for _, stub := range []string{"not yet implemented", "completions", "--all-traffic", "--record-only"} {
		if strings.Contains(helpText(), stub) {
			t.Errorf("help still says %q", stub)
		}
	}
}

func TestHelpNamesACommandAndRunsNothing(t *testing.T) {
	home := filepath.Join(serveHome(t), "o")
	env := []string{config.HomeEnvVar + "=" + home, "HOME=" + t.TempDir()}
	top, _, err := omni(t, env, "help")
	if err != nil {
		t.Fatal(err)
	}
	names := helpCommands(t)
	for name := range experimentalCommands {
		names = append(names, name)
	}
	for _, name := range names {
		if name == "run" {
			continue
		}
		out, stderr, err := omni(t, append(env, experimentalEnv+"=1"), "help", name)
		if err != nil || out == "" || out == top {
			t.Errorf("help %s: %v, its own help? %t: %s", name, err, out != top, stderr)
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("asking for help made %s", home)
	}
	if _, _, err := omni(t, env, "help", "nosuch"); exitCode(t, err) != exitUsage {
		t.Errorf("help nosuch: %v", err)
	}
}

// One scheme: a command line omni won't take exits 64, whatever the command.
func TestABadCommandLineExitsUsage(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home, "HOME=" + t.TempDir()}
	for _, args := range [][]string{
		{"ca"}, {"completions"}, {"route", "list"},
		{"--all-traffic", "claude"}, {"--all-traffic", "codex"}, {"--record-only", "claude"},
		{"init", "extra"}, {"config"}, {"config", "nosuch"}, {"config", "show", "--agent"}, {"config", "show", "--agent="},
		{"config", "show", "--agent", "nosuch"}, {"config", "show", "extra"}, {"config", "show", "--nosuch"},
		{"config", "check", "--json"}, {"config", "show", "-c"}, {"config", "path", "--agent", "claude"},
		{"report", "--nosuch"}, {"report", "--since=bad"},
		{"session", "--nosuch"}, {"status", "--nosuch"}, {"tasks", "--nosuch"}, {"todo"},
		{"escalation", "--nosuch"}, {"inbox", "--nosuch"}, {"doc"},
	} {
		_, stderr, err := omni(t, env, args...)
		if code := exitCode(t, err); code != exitUsage || !strings.HasPrefix(stderr, "omni") {
			t.Errorf("%q: exit %d, want %d: %.200s", args, code, exitUsage, stderr)
		}
	}
}

func TestConfigShowTakesItsFlagsEitherWay(t *testing.T) {
	t.Parallel()
	env := []string{config.HomeEnvVar + "=" + serveHome(t), "HOME=" + t.TempDir()}
	for _, args := range [][]string{
		{"config", "show", "--agent=claude", "--json", "-c", "mode=off"},
		{"config", "--agent", "claude", "show", "-c=mode=off", "--json"},
		{"-c", "mode=off", "config", "show", "--json", "--agent", "claude"},
	} {
		out, stderr, err := omni(t, env, args...)
		var doc configDocument
		if err != nil || json.Unmarshal([]byte(out), &doc) != nil {
			t.Fatalf("%q: %v %s %s", args, err, out, stderr)
		}
		i := slices.IndexFunc(doc.Settings, func(s configSetting) bool { return s.Key == "mode" })
		if doc.SchemaVersion != 1 || doc.Agent != "claude" || i < 0 || doc.Settings[i].Value != `"off"` {
			t.Fatalf("%q: %+v", args, doc)
		}
	}
}

func TestOldNounsStillRunAndSaySo(t *testing.T) {
	t.Parallel()
	env := []string{config.HomeEnvVar + "=" + serveHome(t)}
	for old, now := range deprecatedCommands {
		_, stderr, err := omni(t, env, old, "--help")
		if err != nil || !strings.Contains(stderr, "omni "+old+" is now omni "+now) {
			t.Errorf("%s: %v %q", old, err, stderr)
		}
		if _, stderr, err := omni(t, env, now, "--help"); err != nil || stderr != "" {
			t.Errorf("%s: %v %q", now, err, stderr)
		}
	}
}

// A machine with no omni home is set up by its first agent, daemon and all, and
// stdout stays the agent's.
func TestAFirstLaunchSetsUpTheHomeAndStartsTheDaemon(t *testing.T) {
	t.Parallel()
	home := filepath.Join(serveHome(t), "o")
	agent := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\necho from-the-agent\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{config.HomeEnvVar + "=" + home, "HOME=" + t.TempDir(), "OMNI_AGENTS__CLAUDE__BINARY=" + agent}
	t.Cleanup(func() { omni(t, env, "daemon", "stop", "--force") })

	out, stderr, err := omni(t, env, "--no-bridge", "claude")
	if err != nil || strings.TrimSpace(out) != "from-the-agent" {
		t.Fatalf("%v, stdout %q, stderr %s", err, out, stderr)
	}
	if _, err := os.Stat(config.GlobalConfigPath(home)); err != nil {
		t.Fatalf("no omni.conf: %v", err)
	}
	if !daemon.Ready(home) {
		t.Fatalf("no daemon is running: %s", stderr)
	}
}
