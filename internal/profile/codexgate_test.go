package profile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/headless/fakeagent"
)

// The test binary stands in for Codex when a test runs it as one: never the real one.
func TestMain(m *testing.M) {
	if os.Getenv(fakeagent.Env) != "" {
		os.Exit(fakeagent.Main())
	}
	// Nothing here reads the person's own Claude Code settings, or the machine's.
	// Only a directory a test names with CLAUDE_CONFIG_DIR is read.
	claudeUserDir = func(env map[string]string) string { return env["CLAUDE_CONFIG_DIR"] }
	claudeUserState = func(map[string]string) string { return "" }
	claudeManagedSettings, claudeManagedDirs, claudeManagedPlists = nil, nil, nil
	os.Exit(m.Run())
}

func TestCodexGateTrustsItsHookOnTheCommandLine(t *testing.T) {
	launch, err := codexGate(gateSpec("exec", "hello"))
	if err != nil {
		t.Fatal(err)
	}
	if len(launch.Args) != 4 || launch.Args[0] != "-c" || launch.Args[1] != "features.hooks=true" || launch.Args[2] != "-c" {
		t.Fatalf("%q", launch.Args)
	}
	hooks := launch.Args[3]
	for _, want := range []string{
		`matcher="*"`,
		`command="'/opt/omni bin/omni' gate '` + gateURL + `'"`,
		`timeout=3600`,
		`"/<session-flags>/config.toml:pre_tool_use:0:0"={trusted_hash="sha256:`,
	} {
		if !strings.Contains(hooks, want) {
			t.Errorf("no %s in %s", want, hooks)
		}
	}
	if strings.Contains(strings.Join(launch.Args, " "), "dangerously") {
		t.Fatal("trust is seeded, not bypassed")
	}
	if launch.Preflight == nil {
		t.Fatal("Codex drops a hook it doesn't trust without a word, so it has to be asked")
	}
}

func TestCodexGateRefusesWhatWouldSwitchItOff(t *testing.T) {
	for _, args := range [][]string{
		{"--dangerously-bypass-hook-trust"},
		{"-c", "features.hooks=false"},
		{"-cfeatures.hooks=false"},
		{"--config=features.hooks=false"},
		{"-c", "features={hooks=false}"},
		{"-c", "hooks={}"},
		{"-c", "hooks.state={}"},
		{"--disable", "hooks"},
		{"--disable=hooks"},
	} {
		_, err := codexGate(gateSpec(args...))
		var refused *Refused
		if !errors.As(err, &refused) || refused.What != refusedGate {
			t.Errorf("%q: %v", args, err)
		}
	}
	if _, err := codexGate(gateSpec("-c", "model=gpt-5", "--disable", "web_search")); err != nil {
		t.Fatalf("other settings are the person's: %v", err)
	}
}

// fakeCodex is a script that runs this test binary as Codex, with a fake home.
func fakeCodex(t *testing.T, config string, env ...string) PreflightRun {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	if err := os.WriteFile(bin, []byte(fakeagent.Script(os.Args[0], "codex")), 0o700); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(dir, "codex-home")
	os.MkdirAll(codexHome, 0o700)
	if config != "" {
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return PreflightRun{Binary: bin, Dir: dir, Env: append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "CODEX_HOME=" + codexHome, "SHELL=/bin/sh"}, env...)}
}

// A deny Codex reads, as the gate gives it.
const denyAnswer = `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"omni: no"}}`

// fakeGate is a hook command standing in for `omni gate`, which answers with out.
func fakeGate(t *testing.T, out string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "omni gate")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s' '" + out + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return shellQuote(path) + " gate " + shellQuote(gateURL)
}

func TestCodexPreflight(t *testing.T) {
	cases := []struct {
		name, config string
		env          []string
		typed        []string
		answer       string
		missing      bool
		ok           bool
		warns        bool
	}{
		{name: "trusted", answer: denyAnswer, ok: true},
		// The person turned hooks off in their own config. omni's -c turns them on for
		// this launch, which is what Codex was seen to do.
		{name: "a person's features.hooks=false", config: "[features]\nhooks = false\n", answer: denyAnswer, ok: true},
		{name: "a later Codex hashes differently", env: []string{fakeagent.HashEnv + "=drifted"}, answer: denyAnswer, ok: true},
		{name: "a hook of the person's own", config: "[[hooks.PreToolUse]]\nmatcher = \"Bash\"\n[[hooks.PreToolUse.hooks]]\ntype = \"command\"\ncommand = \"mine\"\n", answer: denyAnswer, ok: true, warns: true},
		// What a person types comes after omni's -c and wins. The launch refuses it
		// before this, and the preflight would catch it too: hooks off list nothing.
		{name: "switched off after omni's", typed: []string{"-c", "features.hooks=false"}, ok: false},
		// The hook runs through the person's login shell, as Codex runs it. Anything
		// that keeps Codex from reading a deny lets every tool through, so it refuses.
		{name: "a shell that prints on startup", answer: "Welcome!\n" + denyAnswer, ok: false},
		{name: "a hook that prints nothing", answer: "", ok: false},
		{name: "a hook that allows the probe", answer: "{}", ok: false},
		{name: "a hook that can't run", missing: true, ok: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := fakeCodex(t, c.config, c.env...)
			command := fakeGate(t, c.answer)
			if c.missing {
				command = shellQuote(filepath.Join(t.TempDir(), "omni")) + " gate " + shellQuote(gateURL)
			}
			hook := codexHook{command: command, hash: codexHookHash(command)}
			args, warnings, err := codexPreflight(context.Background(), run, hook, codexUserConfig(c.typed))
			if c.ok != (err == nil) {
				t.Fatalf("%v", err)
			}
			if err != nil {
				var refused *Refused
				if !errors.As(err, &refused) || refused.What != refusedGate {
					t.Fatalf("%T %v", err, err)
				}
				return
			}
			if (len(warnings) > 0) != c.warns {
				t.Fatalf("%q", warnings)
			}
			// What comes back is what Codex trusts, so the launch uses it.
			again, _, err := codexPreflight(context.Background(), run, codexHook{command: command, hash: hashIn(t, args)}, nil)
			if err != nil || strings.Join(again, " ") != strings.Join(args, " ") {
				t.Fatalf("%v %q", err, again)
			}
		})
	}
}

func hashIn(t *testing.T, args []string) string {
	t.Helper()
	_, rest, ok := strings.Cut(args[3], `trusted_hash="`)
	if !ok {
		t.Fatalf("%q", args)
	}
	hash, _, _ := strings.Cut(rest, `"`)
	return hash
}

func TestCodexPreflightWithNoCodexRefuses(t *testing.T) {
	run := PreflightRun{Binary: filepath.Join(t.TempDir(), "codex"), Dir: t.TempDir()}
	command := "x gate y"
	_, _, err := codexPreflight(context.Background(), run, codexHook{command: command, hash: codexHookHash(command)}, nil)
	var refused *Refused
	if !errors.As(err, &refused) || refused.What != refusedGate {
		t.Fatalf("%v", err)
	}
}

// A Codex that answers nothing useful is a refusal, not a pass.
func TestCodexPreflightWithAnAgentThatDoesntKnowHooksRefuses(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	os.WriteFile(bin, []byte("#!/bin/sh\nread line\necho '{\"id\":1,\"result\":{}}'\nread line\nread line\necho '{\"id\":2,\"error\":{\"message\":\"no method\"}}'\n"), 0o700)
	command := "x gate y"
	_, _, err := codexPreflight(context.Background(), PreflightRun{Binary: bin, Dir: dir}, codexHook{command: command, hash: codexHookHash(command)}, nil)
	if err == nil || !strings.Contains(err.Error(), "no method") {
		t.Fatalf("%v", err)
	}
}

// The start hooks go in beside the gate and are trusted the same way, a hash Codex
// computes differently included. A Codex that won't run them still starts, with a
// warning: without them every conversation counts as resumed, which only taints.
func TestCodexPreflightTrustsTheStartHooks(t *testing.T) {
	for _, c := range []struct {
		name   string
		env    []string
		starts bool
	}{
		{"seeded", nil, true},
		{"a later Codex hashes differently", []string{fakeagent.HashEnv + "=drifted"}, true},
		{"a Codex without them", []string{fakeagent.NoStartHooksEnv + "=1"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := fakeCodex(t, "", c.env...)
			command := fakeGate(t, denyAnswer)
			hook := codexHook{command: command, hash: codexHookHash(command),
				sessionHash: codexEventHash("session_start", command, startHookTimeout), subagentHash: codexEventHash("subagent_start", command, startHookTimeout)}
			args, warnings, err := codexPreflight(context.Background(), run, hook, nil)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(args, " ")
			has := strings.Contains(joined, "SessionStart=[") && strings.Contains(joined, "SubagentStart=[") &&
				strings.Contains(joined, codexSessionStartKey) && strings.Contains(joined, codexSubagentStartKey)
			if has != c.starts || (len(warnings) > 0) == c.starts {
				t.Fatalf("%q %q", args, warnings)
			}
			if !c.starts && !strings.Contains(warnings[0], "tainted by its first tool call") {
				t.Fatalf("%q", warnings)
			}
			// What comes back is what Codex trusts: asked again, it says so with no
			// warning about the start hooks.
			if c.starts {
				again, err := codexHooksList(context.Background(), run, args)
				if err != nil {
					t.Fatal(err)
				}
				for _, h := range again {
					if h.TrustStatus != "trusted" || h.Command != command {
						t.Fatalf("%+v", h)
					}
				}
				if len(again) != 3 {
					t.Fatalf("%v", again)
				}
			}
		})
	}
}
