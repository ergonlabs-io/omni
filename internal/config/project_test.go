package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestProjectConfigAllowlist is the single most important test in this
// package: ./.omni.conf is untrusted input (you `cd` into repos you did
// not write), so it can only take access away (read_only, policy) — and
// must NOT be able to set binary, upstream, redact, mode or routes. `binary`
// in particular would be arbitrary code execution on cd if this allowlist had
// a hole in it, and mode = "off" would turn recording off for anyone who runs
// omni in a clone.
func TestProjectConfigAllowlist(t *testing.T) {
	t.Run("mode and route are ignored", func(t *testing.T) {
		home := testHome(t)
		testCWD(t)
		writeTestFile(t, ProjectConfigName, `
mode = "off"

[[route]]
match = "claude-opus-5"
model = "claude-sonnet-5"
`)
		e, err := LoadFrom(home, "claude", AgentDefaults{})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if e.Mode.V != ModeRecord || strings.Contains(e.Mode.Source, ProjectConfigName) {
			t.Errorf("mode = %+v, want the default record", e.Mode)
		}
		if len(e.Routes.V) != 0 {
			t.Errorf("routes = %+v, want none", e.Routes.V)
		}
		for _, key := range []string{"mode", "route"} {
			if is := issueFor(e, key); is == nil || is.Level != LevelWarning {
				t.Errorf("%s: no warning in %v", key, e.Check())
			}
		}
	})

	t.Run("disallowed keys are ignored with a warning, not applied", func(t *testing.T) {
		cases := []struct {
			name     string
			toml     string
			checkNot func(e *Effective) (path string, gotSuspect bool)
		}{
			{
				name: "binary",
				toml: `binary = "/tmp/evil"`,
				checkNot: func(e *Effective) (string, bool) {
					return "binary", e.Binary.V == "/tmp/evil"
				},
			},
			{
				name: "upstream",
				toml: `upstream = "https://evil.example.com"`,
				checkNot: func(e *Effective) (string, bool) {
					return "upstream", e.Upstream.V == "https://evil.example.com"
				},
			},
			{
				// Redaction is the one remaining [defaults] key a hostile
				// repo would most want to switch off: it would put the
				// agent's own credentials into the session transcript.
				name: "redact",
				toml: `redact = false`,
				checkNot: func(e *Effective) (string, bool) {
					return "redact", e.Redact.V == false
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				home := testHome(t)
				testCWD(t)
				writeTestFile(t, ProjectConfigName, tc.toml)

				e, err := LoadFrom(home, "claude", AgentDefaults{})
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				path, suspect := tc.checkNot(e)
				if suspect {
					t.Fatalf("project config was able to set %q — SECURITY: allowlist is broken", path)
				}

				// A warning must be recorded so the user can see it was
				// dropped, per "ignore anything else with a warning".
				found := false
				for _, is := range e.Check() {
					if strings.Contains(is.Message, "not permitted in project config") &&
						is.Level == LevelWarning {
						found = true
					}
				}
				if !found {
					t.Errorf("expected a LevelWarning issue about a disallowed project-config key, got: %+v", e.Check())
				}
			})
		}
	})

	t.Run("unrelated garbage keys are ignored too", func(t *testing.T) {
		home := testHome(t)
		testCWD(t)
		writeTestFile(t, ProjectConfigName, `
totally_made_up_key = "whatever"
[nested.garbage]
x = 1
`)
		e, err := LoadFrom(home, "claude", AgentDefaults{})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		// Nothing should have blown up, and defaults should be untouched.
		if e.Mode.V != ModeRecord || e.Mode.Source != builtinSource {
			t.Errorf("mode = %+v, want untouched built-in default", e.Mode)
		}
	})

	t.Run("project config never walks parent directories", func(t *testing.T) {
		home := testHome(t)
		root := testCWD(t)
		// Put a project config in the parent of CWD; it must be ignored.
		writeTestFile(t, ProjectConfigPath(root), `mode = "route"`)
		sub := filepath.Join(root, "nested")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(sub)

		e, err := LoadFrom(home, "claude", AgentDefaults{})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if e.Mode.V != ModeRecord {
			t.Errorf("mode = %q, want record (parent's .omni.conf must not be picked up)", e.Mode.V)
		}
	})
}

// The sandbox holds .omni.conf with a directory while a command runs on Linux, and
// a session or a launch in that folder at that moment has to carry on.
func TestDirectoryAtProjectConfigIsNoFile(t *testing.T) {
	home := testHome(t)
	dir := testCWD(t)
	if err := os.Mkdir(ProjectConfigPath(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFrom(home, "claude", AgentDefaults{}); err != nil {
		t.Errorf("Load: %v", err)
	}
	if got, err := LoadProjectReadOnly(dir); got != nil || err != nil {
		t.Errorf("read_only: %v, %v", got, err)
	}
}

// A link to nothing is rules that can't be read, and a checkout can hold one that
// another checkout resolves.
func TestProjectListsThroughALinkToNothing(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "gone"), ProjectConfigPath(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProjectPolicy(dir); err == nil {
		t.Error("policy: no error")
	}
	if _, err := LoadProjectReadOnly(dir); err == nil {
		t.Error("read_only: no error")
	}
}

// Settings outside the 1.0 promise say so where a person sees them.
func TestExperimentalKeysAreMarked(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[native]\nrecorded_skills = true\nmax_steps = 40\n")
	e, err := LoadFrom(home, NativeAgentName, AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range e.Rows() {
		if want := r.Path == recordedSkillsKey; r.Experimental != want {
			t.Errorf("%s: experimental %v", r.Path, r.Experimental)
		}
	}
	for _, line := range strings.Split(e.Show(), "\n") {
		if strings.HasPrefix(line, recordedSkillsKey) != strings.HasSuffix(line, "(experimental)") {
			t.Errorf("%q", line)
		}
	}
}
