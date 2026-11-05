package profile

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// codexHomeWith is a fake CODEX_HOME holding files, by name.
func codexHomeWith(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func trustFor(dir, level string) string {
	return "[projects." + strings.ReplaceAll(`"`+dir+`"`, `\`, `\\`) + "]\ntrust_level = \"" + level + "\"\n"
}

// The sandbox mode Codex would use without omni: what was typed first, then the
// config, then the trust a project was given, as measured on codex-cli 0.163.
func TestCodexSandboxModeIsReadLikeCodex(t *testing.T) {
	dir := t.TempDir()
	ro := `sandbox_mode = "read-only"` + "\n"
	ws := `sandbox_mode = "workspace-write"` + "\n"
	off := `sandbox_mode = "danger-full-access"` + "\n"
	mine := "default_permissions = \"mine\"\n[permissions.mine]\nextends = \":read-only\"\n"
	cases := []struct {
		name    string
		files   map[string]string
		args    []string
		mode    string
		extends string
		config  bool // the mode came from a config file
		flag    bool // a typed --sandbox
		bypass  bool
		typed   bool // a typed -c default_permissions
	}{
		{name: "nothing set", mode: ""},
		{name: "config", files: map[string]string{"config.toml": ro}, mode: codexReadOnly, config: true},
		{name: "-s over config", files: map[string]string{"config.toml": ro}, args: []string{"-s", "workspace-write"}, mode: codexWorkspace, flag: true},
		{name: "--sandbox= over config", files: map[string]string{"config.toml": off}, args: []string{"--sandbox=read-only"}, mode: codexReadOnly, flag: true},
		{name: "-sread-only", args: []string{"-sread-only"}, mode: codexReadOnly, flag: true},
		{name: "-c over config", files: map[string]string{"config.toml": ro}, args: []string{"-c", `sandbox_mode="workspace-write"`}, mode: codexWorkspace},
		{name: "-c unquoted", args: []string{"--config", "sandbox_mode=read-only"}, mode: codexReadOnly},
		{name: "-c=", args: []string{"--config=sandbox_mode='danger-full-access'"}, mode: codexFull},
		{name: "-s over -c", args: []string{"-c", `sandbox_mode="read-only"`, "-s", "workspace-write"}, mode: codexWorkspace, flag: true},
		{name: "--profile file over config", files: map[string]string{"config.toml": ro, "fast.config.toml": ws}, args: []string{"-p", "fast"}, mode: codexWorkspace, config: true},
		{name: "profile file not chosen", files: map[string]string{"config.toml": ro, "fast.config.toml": ws}, mode: codexReadOnly, config: true},
		{name: "--approve-for-me over config", files: map[string]string{"config.toml": ro}, args: []string{"--approve-for-me"}, mode: codexWorkspace},
		{name: "--approve-for-me over -c", args: []string{"--approve-for-me", "-c", `sandbox_mode="read-only"`}, mode: codexWorkspace},
		{name: "--full-auto", args: []string{"--full-auto"}, mode: codexWorkspace},
		{name: "bypass", files: map[string]string{"config.toml": ro}, args: []string{"--dangerously-bypass-approvals-and-sandbox"}, mode: codexFull, bypass: true},
		{name: "yolo over -s", args: []string{"-s", "read-only", "--yolo"}, mode: codexFull, bypass: true},
		{name: "config off", files: map[string]string{"config.toml": off}, mode: codexFull, config: true},
		{name: "trusted", files: map[string]string{"config.toml": trustFor(dir, "trusted")}, mode: codexWorkspace, config: true},
		{name: "untrusted is workspace-write too", files: map[string]string{"config.toml": trustFor(dir, "untrusted")}, mode: codexWorkspace, config: true},
		{name: "trust for another folder", files: map[string]string{"config.toml": trustFor(t.TempDir(), "trusted")}, mode: ""},
		{name: "config mode over trust", files: map[string]string{"config.toml": ro + trustFor(dir, "trusted")}, mode: codexReadOnly, config: true},
		{name: "their own profile", files: map[string]string{"config.toml": mine}, extends: "mine", config: true},
		{name: "their profile over sandbox_mode", files: map[string]string{"config.toml": ws + mine}, extends: "mine", config: true},
		{name: "their profile over -c sandbox_mode", files: map[string]string{"config.toml": mine}, args: []string{"-c", `sandbox_mode="danger-full-access"`}, extends: "mine", config: true},
		{name: "a built-in profile", files: map[string]string{"config.toml": `default_permissions = ":workspace"`}, extends: ":workspace", mode: codexWorkspace, config: true},
		{name: "the full-access profile", files: map[string]string{"config.toml": `default_permissions = ":danger-full-access"`}, extends: ":danger-full-access", mode: codexFull, config: true},
		{name: "typed profile", args: []string{"-c", `default_permissions=":read-only"`}, extends: ":read-only", mode: codexReadOnly, typed: true},
		{name: "-s over their profile", files: map[string]string{"config.toml": mine}, args: []string{"-s", "read-only"}, mode: codexReadOnly, flag: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := readCodexSandbox(Reach{Dir: dir, Args: c.args, Env: map[string]string{"CODEX_HOME": codexHomeWith(t, c.files)}})
			if s.mode != c.mode || s.extends != c.extends || s.fromConfig != c.config || s.sandboxFlag != c.flag || s.bypass != c.bypass || s.typedProfile != c.typed || s.unreadable {
				t.Errorf("%+v", s)
			}
		})
	}
}

// Codex looks trust up by where it starts and by the repository, and a linked
// worktree's by the repository it belongs to.
func TestCodexTrustGoesByTheRepository(t *testing.T) {
	repo := t.TempDir()
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "worktrees", "wt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	gitdir := filepath.Join(repo, ".git", "worktrees", "wt")
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := codexHomeWith(t, map[string]string{"config.toml": trustFor(repo, "trusted")})
	for _, dir := range []string{repo, sub, wt} {
		if s := readCodexSandbox(Reach{Dir: dir, Env: map[string]string{"CODEX_HOME": home}}); s.mode != codexWorkspace {
			t.Errorf("%s: %+v", dir, s)
		}
	}
	outside := t.TempDir()
	if s := readCodexSandbox(Reach{Dir: outside, Env: map[string]string{"CODEX_HOME": home}}); s.mode != "" {
		t.Errorf("a folder outside the repository: %+v", s)
	}
}

// profileOf decodes the permission profile a launch is given, the way Codex parses
// -c: a key, and a TOML value.
func profileOf(t *testing.T, args []string) (name string, profile map[string]any) {
	t.Helper()
	var sets []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" {
			sets = append(sets, args[i+1])
			i++
		}
	}
	if len(sets) != 2 {
		t.Fatalf("%q", args)
	}
	var top map[string]any
	if _, err := toml.Decode(strings.Join(sets, "\n"), &top); err != nil {
		t.Fatalf("Codex couldn't read %q: %v", sets, err)
	}
	name, _ = top["default_permissions"].(string)
	all, _ := top["permissions"].(map[string]any)
	profile, _ = all[name].(map[string]any)
	if name == "" || profile == nil {
		t.Fatalf("%v", top)
	}
	return name, profile
}

// The profile is the person's sandbox with the deny added: their mode, their network,
// the folders sandbox_workspace_write gives or holds back, or their own profile.
func TestCodexProfileCarriesThePersonsSandbox(t *testing.T) {
	deny := []string{"/h/.omni/run", `/odd "path"/run`}
	extra := t.TempDir()
	ws := "sandbox_mode = \"workspace-write\"\n[sandbox_workspace_write]\nnetwork_access = true\n" +
		"writable_roots = [\"" + extra + "\"]\nexclude_slash_tmp = true\nexclude_tmpdir_env_var = true\n"
	cases := []struct {
		name    string
		files   map[string]string
		args    []string
		extends string
		network bool
		fsys    map[string]string // beyond the deny
		addDirs []string
		note    bool
		gap     string
	}{
		{name: "read-only", files: map[string]string{"config.toml": `sandbox_mode = "read-only"`}, extends: ":read-only"},
		{name: "read-only ignores workspace settings", files: map[string]string{"config.toml": strings.Replace(ws, "workspace-write", "read-only", 1)}, extends: ":read-only"},
		{name: "workspace-write", files: map[string]string{"config.toml": ws}, extends: ":workspace", network: true,
			fsys: map[string]string{":slash_tmp": "read", ":tmpdir": "read"}, addDirs: []string{extra}},
		{name: "network typed", args: []string{"-c", `sandbox_mode="workspace-write"`, "-c", "sandbox_workspace_write.network_access=true"}, extends: ":workspace", network: true},
		{name: "network off", files: map[string]string{"config.toml": "sandbox_mode = \"workspace-write\"\n[sandbox_workspace_write]\nnetwork_access = false\n"}, extends: ":workspace"},
		{name: "their own profile", files: map[string]string{"config.toml": "default_permissions = \"mine\"\n" + ws[strings.Index(ws, "[sandbox"):]}, extends: "mine"},
		{name: "unknown", extends: ":workspace", note: true},
		{name: "typed --sandbox", args: []string{"--sandbox", "read-only"}, extends: ":read-only", gap: "typed --sandbox replace"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := codexLimits(t, Reach{Dir: t.TempDir(), Deny: deny, Args: c.args, Env: map[string]string{"CODEX_HOME": codexHomeWith(t, c.files)}})
			_, p := profileOf(t, l.Args)
			if p["extends"] != c.extends {
				t.Errorf("extends %v, want %q", p["extends"], c.extends)
			}
			net, _ := p["network"].(map[string]any)
			if got := net["enabled"] == true; got != c.network || (!c.network && p["network"] != nil) {
				t.Errorf("network %v, want %v", p["network"], c.network)
			}
			fsys, _ := p["filesystem"].(map[string]any)
			want := map[string]any{deny[0]: "none", deny[1]: "none"}
			for k, v := range c.fsys {
				want[k] = v
			}
			if len(fsys) != len(want) {
				t.Errorf("filesystem %v, want %v", fsys, want)
			}
			for k, v := range want {
				if fsys[k] != v {
					t.Errorf("filesystem %v, want %v", fsys, want)
				}
			}
			var dirs []string
			for _, a := range l.Args {
				if d, ok := strings.CutPrefix(a, "--add-dir="); ok {
					dirs = append(dirs, d)
				}
			}
			if !slices.Equal(dirs, c.addDirs) {
				t.Errorf("--add-dir %q, want %q", dirs, c.addDirs)
			}
			if (len(l.Notes) == 1 && strings.Contains(l.Notes[0], "workspace-write")) != c.note || len(l.Notes) > 1 {
				t.Errorf("notes %q", l.Notes)
			}
			switch {
			case c.gap == "" && len(l.Reachable) != 0:
				t.Errorf("reachable %q", l.Reachable)
			case c.gap != "" && (len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], c.gap) || !strings.Contains(l.Reachable[0], deny[0])):
				t.Errorf("reachable %q, want %q", l.Reachable, c.gap)
			}
		})
	}
}

// With the sandbox off, omni doesn't add a profile, which would turn it on, and says
// the deny can't apply. Nor does it where it can't build one.
func TestCodexWithNoProfileToGive(t *testing.T) {
	deny := []string{"/h/.omni/run"}
	cases := []struct {
		name  string
		files map[string]string
		args  []string
		why   string
	}{
		{name: "bypass", args: []string{"--dangerously-bypass-approvals-and-sandbox"}, why: "started with its sandbox off"},
		{name: "yolo", args: []string{"--yolo"}, why: "started with its sandbox off"},
		{name: "-s", args: []string{"-s", "danger-full-access"}, why: "started with its sandbox off"},
		{name: "-c", args: []string{"-c", `sandbox_mode="danger-full-access"`}, why: "started with its sandbox off"},
		{name: "config", files: map[string]string{"config.toml": `sandbox_mode = "danger-full-access"`}, why: "config turns its sandbox off"},
		{name: "full-access profile", files: map[string]string{"config.toml": `default_permissions = ":danger-full-access"`}, why: "config turns its sandbox off"},
		{name: "typed profile", args: []string{"-c", `default_permissions="mine"`}, why: "your -c default_permissions replaces"},
		{name: "unreadable", files: map[string]string{"config.toml": "sandbox_mode = ["}, why: "couldn't read Codex's config"},
		{name: "a mode omni doesn't know", args: []string{"-c", `sandbox_mode="something-new"`}, why: "doesn't know Codex's sandbox mode something-new"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := codexLimits(t, Reach{Dir: t.TempDir(), Deny: deny, Args: c.args, Env: map[string]string{"CODEX_HOME": codexHomeWith(t, c.files)}})
			if len(l.Args) != 0 {
				t.Errorf("a codex launch is given %q", l.Args)
			}
			if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], c.why) || !strings.Contains(l.Reachable[0], deny[0]) {
				t.Errorf("reachable %q, want %q", l.Reachable, c.why)
			}
		})
	}
}

// omni's profile has a name of its own, never the person's, which it extends.
func TestCodexProfileNameIsOmnis(t *testing.T) {
	home := codexHomeWith(t, map[string]string{"config.toml": `default_permissions = "omni_launch"`})
	l := codexLimits(t, Reach{Dir: t.TempDir(), Deny: []string{"/h/run"}, Env: map[string]string{"CODEX_HOME": home}})
	name, p := profileOf(t, l.Args)
	if name == "omni_launch" || p["extends"] != "omni_launch" {
		t.Errorf("%s extends %v", name, p["extends"])
	}
}
