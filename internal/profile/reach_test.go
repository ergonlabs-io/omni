package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

type claudeSettings struct {
	Permissions struct {
		Deny []string `json:"deny"`
	} `json:"permissions"`
	Sandbox struct {
		Enabled                  *bool `json:"enabled"`
		FailIfUnavailable        *bool `json:"failIfUnavailable"`
		AllowUnsandboxedCommands *bool `json:"allowUnsandboxedCommands"`
		Filesystem               struct {
			DenyRead, DenyWrite, AllowWrite []string
		} `json:"filesystem"`
	} `json:"sandbox"`
}

func claudeLimits(t *testing.T, r Reach) (Limits, claudeSettings) {
	t.Helper()
	l, err := Lookup("claude").Limit(r)
	if err != nil {
		t.Fatal(err)
	}
	var got claudeSettings
	if len(l.Args) == 0 {
		return l, got
	}
	value, ok := strings.CutPrefix(l.Args[0], "--settings=")
	if !ok {
		t.Fatalf("%q", l.Args)
	}
	if err := json.Unmarshal([]byte(value), &got); err != nil {
		t.Fatal(err)
	}
	return l, got
}

func folders(t *testing.T, access ...event.FolderAccess) []event.Folder {
	t.Helper()
	var out []event.Folder
	for _, a := range access {
		out = append(out, event.Folder{Path: t.TempDir(), Access: a})
	}
	return out
}

func TestClaudesToolsAreDeniedAPath(t *testing.T) {
	l, got := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run", `/odd "path"/run`}})
	if len(l.Args) != 1 || len(l.Gaps) != 0 {
		t.Fatalf("%q, gaps %q", l.Args, l.Gaps)
	}
	for _, want := range []string{"Read(//h/.omni/run/**)", "Edit(//h/.omni/run/**)", `Read(//odd "path"/run/**)`} {
		if !slices.Contains(got.Permissions.Deny, want) {
			t.Errorf("no %q in %q", want, got.Permissions.Deny)
		}
	}
	for _, list := range [][]string{got.Sandbox.Filesystem.DenyRead, got.Sandbox.Filesystem.DenyWrite} {
		if !slices.Equal(list, []string{"/h/.omni/run", `/odd "path"/run`}) {
			t.Errorf("%q", list)
		}
	}
	// Claude Code's sandbox is on, so the denies bind what Bash runs too; it fails
	// rather than run unsandboxed, and a command isn't run again outside it.
	if b := got.Sandbox.Enabled; b == nil || !*b {
		t.Error("the sandbox isn't on")
	}
	if b := got.Sandbox.FailIfUnavailable; b == nil || !*b {
		t.Error("it would run unsandboxed where the sandbox can't start")
	}
	if b := got.Sandbox.AllowUnsandboxedCommands; b == nil || *b {
		t.Error("a command can be run again outside the sandbox")
	}
	if len(l.Reachable) != 0 {
		t.Errorf("reachable %q", l.Reachable)
	}
	// What omni can't see, switching it off in the session, is said with its cost.
	if len(l.Notes) != 1 || !strings.Contains(l.Notes[0], "/sandbox") || !strings.Contains(l.Notes[0], "only a person") || !strings.Contains(l.Notes[0], "as this launch started") {
		t.Errorf("notes %q", l.Notes)
	}
}

// The person's own --settings replace omni's, and with them the sandbox: that is
// theirs to do, and the launch says what it costs.
func TestClaudesSandboxOffIsSaid(t *testing.T) {
	f := folders(t, event.AccessRO)
	l, _ := claudeLimits(t, Reach{Folders: f, Deny: []string{"/h/.omni/run", "/h/.omni/identity"}, Args: []string{"--settings={}"}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "--settings") || !strings.Contains(l.Reachable[0], "/h/.omni/identity") || !strings.Contains(l.Reachable[0], "only a person") {
		t.Errorf("reachable %q", l.Reachable)
	}
	if len(l.Gaps) != 1 || !strings.Contains(l.Gaps[0], f[0].Path) {
		t.Errorf("gaps %q", l.Gaps)
	}

	// So do managed settings that turn it off, which come before omni's.
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	if err := os.WriteFile(managed, []byte(`{"sandbox":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	was := claudeManagedSettings
	claudeManagedSettings = []string{managed}
	t.Cleanup(func() { claudeManagedSettings = was })
	l, got := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], managed) {
		t.Errorf("reachable %q", l.Reachable)
	}
	// omni still asks for it: it's the managed settings that win.
	if b := got.Sandbox.Enabled; b == nil || !*b {
		t.Error("omni stopped asking for the sandbox")
	}

	if err := os.WriteFile(managed, []byte(`{"sandbox":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 0 {
		t.Errorf("managed settings that keep it on: %q", l.Reachable)
	}
}

func TestClaudeStartsWithTheSessionsFolders(t *testing.T) {
	f := folders(t, event.AccessRW, event.AccessRO, event.AccessRW)
	gone := event.Folder{Path: filepath.Join(t.TempDir(), "gone"), Access: event.AccessRW}
	name := event.Folder{Path: filepath.Join(f[0].Path, "link"), Access: event.AccessName}
	l, got := claudeLimits(t, Reach{Dir: f[0].Path, Folders: append(f, gone, name), Deny: []string{"/h/run"}})
	want := []string{"--add-dir=" + f[0].Path, "--add-dir=" + f[1].Path, "--add-dir=" + f[2].Path}
	if !slices.Equal(l.Args[1:], want) {
		t.Errorf("%q, want %q after the settings", l.Args, want)
	}
	for _, rule := range []string{"Edit(/" + f[1].Path + "/**)", "Edit(/" + name.Path + "/**)"} {
		if !slices.Contains(got.Permissions.Deny, rule) {
			t.Errorf("no %q in %q", rule, got.Permissions.Deny)
		}
	}
	if slices.ContainsFunc(got.Permissions.Deny, func(r string) bool {
		return strings.HasSuffix(r, f[0].Path+"/**)") || strings.HasSuffix(r, f[2].Path+"/**)")
	}) {
		t.Errorf("a read-write folder is denied: %q", got.Permissions.Deny)
	}
	if !slices.Equal(got.Sandbox.Filesystem.AllowWrite, []string{f[0].Path, f[2].Path, gone.Path}) {
		t.Errorf("allowWrite %q", got.Sandbox.Filesystem.AllowWrite)
	}
	// After the folders, Claude Code's own settings files, so a session can't write
	// itself a way round the sandbox.
	own := []string{filepath.Join(f[0].Path, ".claude", "settings.json"), filepath.Join(f[0].Path, ".claude", "settings.local.json"), filepath.Join(f[0].Path, ".mcp.json")}
	if !slices.Equal(got.Sandbox.Filesystem.DenyWrite, append([]string{"/h/run", f[1].Path, name.Path}, own...)) {
		t.Errorf("denyWrite %q", got.Sandbox.Filesystem.DenyWrite)
	}
	for _, path := range own {
		if !slices.Contains(got.Permissions.Deny, "Edit(/"+path+")") {
			t.Errorf("no Edit deny for %s in %q", path, got.Permissions.Deny)
		}
	}
	// The sandbox keeps the read-only folder from what Bash runs too, so there's no
	// gap to tell of.
	if len(l.Gaps) != 0 {
		t.Errorf("gaps %q", l.Gaps)
	}
}

func TestClaudeWithNothingToLimit(t *testing.T) {
	if l, _ := claudeLimits(t, Reach{}); len(l.Args) != 0 || len(l.Gaps) != 0 {
		t.Errorf("%+v", l)
	}
}

func codexLimits(t *testing.T, r Reach) Limits {
	t.Helper()
	if r.Env == nil {
		r.Env = map[string]string{"CODEX_HOME": t.TempDir()}
	}
	l, err := Lookup("codex").Limit(r)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestCodexStartsWithTheSessionsFolders(t *testing.T) {
	f := folders(t, event.AccessRW, event.AccessRW, event.AccessRO)
	l := codexLimits(t, Reach{Dir: f[0].Path, Folders: f})
	// Where it starts is its workspace already, and a read-only folder apart from the
	// writable ones is read-only under its sandbox with no flag.
	if !slices.Equal(l.Args, []string{"--add-dir=" + f[1].Path}) || len(l.Gaps) != 0 {
		t.Errorf("%q, gaps %q", l.Args, l.Gaps)
	}
}

func TestCodexSaysWhatItCantKeepReadOnly(t *testing.T) {
	cwd := t.TempDir()
	inside := event.Folder{Path: filepath.Join(cwd, "vendor"), Access: event.AccessRO}
	rw := t.TempDir()
	around := event.Folder{Path: filepath.Dir(rw), Access: event.AccessRO}
	apart := folders(t, event.AccessRO)[0]
	name := event.Folder{Path: filepath.Join(cwd, "link"), Access: event.AccessName}
	l := codexLimits(t, Reach{Dir: cwd, Folders: []event.Folder{{Path: cwd, Access: event.AccessRW}, {Path: rw, Access: event.AccessRW}, inside, around, apart, name}})
	if len(l.Gaps) != 1 {
		t.Fatalf("gaps %q", l.Gaps)
	}
	gap := l.Gaps[0]
	if !strings.Contains(gap, inside.Path) || !strings.Contains(gap, around.Path) || strings.Contains(gap, apart.Path+" ") || strings.Contains(gap, name.Path) {
		t.Errorf("gap %q", gap)
	}
}

// The sandbox stays the one the person chose: omni adds a permission profile that
// denies its run directory, built from their own mode, and nothing else. The details
// are in TestCodexProfileCarriesThePersonsSandbox.
func TestCodexIsLeftAsThePersonSetIt(t *testing.T) {
	f := folders(t, event.AccessRW, event.AccessRW, event.AccessRO)
	for _, mode := range []string{"read-only", "workspace-write"} {
		home := codexHomeWith(t, map[string]string{"config.toml": `sandbox_mode = "` + mode + `"`})
		l := codexLimits(t, Reach{Dir: f[0].Path, Folders: f, Deny: []string{"/h/run"}, Env: map[string]string{"CODEX_HOME": home}})
		var rest []string
		for i := 0; i < len(l.Args); i++ {
			if l.Args[i] == "-c" && i+1 < len(l.Args) {
				rest = append(rest, l.Args[i+1])
				i++
			} else if !strings.HasPrefix(l.Args[i], "--add-dir=") {
				t.Errorf("%s: a codex launch is given %q", mode, l.Args[i])
			}
		}
		if len(rest) != 2 || !strings.HasPrefix(rest[0], "default_permissions=") || !strings.HasPrefix(rest[1], "permissions.") {
			t.Errorf("%s: %q", mode, rest)
		}
		want := map[string]string{"read-only": ":read-only", "workspace-write": ":workspace"}[mode]
		if _, p := profileOf(t, l.Args); p["extends"] != want {
			t.Errorf("%s: extends %v", mode, p["extends"])
		}
		wantNotes := map[string]int{"read-only": 1, "workspace-write": 0}[mode]
		if len(l.Notes) != wantNotes || len(l.Reachable) != 0 {
			t.Errorf("%s: notes %q, reachable %q", mode, l.Notes, l.Reachable)
		}
	}
	// With nothing to deny, nothing is added.
	for _, arg := range codexLimits(t, Reach{Dir: f[0].Path, Folders: f}).Args {
		if !strings.HasPrefix(arg, "--add-dir=") {
			t.Errorf("a codex launch is given %q", arg)
		}
	}
}

func TestCodexWithItsSandboxOff(t *testing.T) {
	dir := t.TempDir()
	ro := folders(t, event.AccessRO)
	reach := func(home string, args ...string) Reach {
		return Reach{Dir: dir, Folders: ro, Args: args, Env: map[string]string{"CODEX_HOME": home}}
	}
	write := func(home, name, body string) string {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return home
	}
	off := `sandbox_mode = "danger-full-access"` + "\n"
	cases := []struct {
		name string
		r    Reach
		why  string // "" for none
	}{
		{"nothing set", reach(t.TempDir()), ""},
		{"bypass", reach(t.TempDir(), "--dangerously-bypass-approvals-and-sandbox"), "started with its sandbox off"},
		{"yolo", reach(t.TempDir(), "--yolo"), "started with its sandbox off"},
		{"-s", reach(t.TempDir(), "-s", "danger-full-access"), "started with its sandbox off"},
		{"--sandbox=", reach(t.TempDir(), "--sandbox=danger-full-access"), "started with its sandbox off"},
		{"-c", reach(t.TempDir(), "-c", `sandbox_mode="danger-full-access"`), "started with its sandbox off"},
		{"typed on wins", reach(write(t.TempDir(), "config.toml", off), "--sandbox", "workspace-write"), ""},
		{"config", reach(write(t.TempDir(), "config.toml", off)), "config turns its sandbox off"},
		{"config read-only", reach(write(t.TempDir(), "config.toml", `sandbox_mode = "read-only"`)), ""},
		{"profile", reach(write(t.TempDir(), "fast.config.toml", off), "-p", "fast"), "config turns its sandbox off"},
		{"profile not chosen", reach(write(t.TempDir(), "fast.config.toml", off)), ""},
		{"permission profile", reach(write(t.TempDir(), "config.toml", `default_permissions = "mine"`)), "permission profile"},
		{"unreadable", reach(write(t.TempDir(), "config.toml", "sandbox_mode = [")), "couldn't read Codex's config"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := codexLimits(t, c.r)
			switch {
			case c.why == "" && len(l.Gaps) != 0:
				t.Errorf("gaps %q", l.Gaps)
			case c.why != "" && (len(l.Gaps) != 1 || !strings.Contains(l.Gaps[0], c.why) || !strings.Contains(l.Gaps[0], ro[0].Path)):
				t.Errorf("gaps %q, want %q", l.Gaps, c.why)
			}
		})
	}
}

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		path, dir string
		want      bool
	}{
		{"/a/b", "/a", true}, {"/a", "/a", true}, {"/ab", "/a", false}, {"/a", "/a/b", false}, {"/a/..b", "/a", true},
	} {
		if got := within(c.path, c.dir); got != c.want {
			t.Errorf("within(%q, %q) = %v", c.path, c.dir, got)
		}
	}
}

// Codex refuses to start when --add-dir meets a read-only sandbox (seen on 0.163), so
// a read-only launch gives no --add-dir, and says the session's folders stay read-only.
func TestCodexReadOnlyIsGivenNoWritableFolders(t *testing.T) {
	f := folders(t, event.AccessRW, event.AccessRW)
	for _, tc := range []struct {
		name   string
		config string
		args   []string
	}{
		{"config", `sandbox_mode = "read-only"`, nil},
		{"typed -c", "", []string{"-c", "sandbox_mode=read-only"}},
	} {
		home := codexHomeWith(t, map[string]string{"config.toml": tc.config})
		l := codexLimits(t, Reach{Dir: f[0].Path, Folders: f, Deny: []string{"/h/run"}, Args: tc.args, Env: map[string]string{"CODEX_HOME": home}})
		for _, arg := range l.Args {
			if strings.HasPrefix(arg, "--add-dir") {
				t.Errorf("%s: a read-only codex is given %q", tc.name, arg)
			}
		}
		if _, p := profileOf(t, l.Args); p["extends"] != ":read-only" {
			t.Errorf("%s: extends %v", tc.name, p["extends"])
		}
		if len(l.Notes) != 1 || !strings.Contains(l.Notes[0], f[1].Path) || !strings.Contains(l.Notes[0], "read-only") {
			t.Errorf("%s: notes %q", tc.name, l.Notes)
		}
	}
	// Workspace-write still gets the folder.
	home := codexHomeWith(t, map[string]string{"config.toml": `sandbox_mode = "workspace-write"`})
	l := codexLimits(t, Reach{Dir: f[0].Path, Folders: f, Deny: []string{"/h/run"}, Env: map[string]string{"CODEX_HOME": home}})
	if !slices.Contains(l.Args, "--add-dir="+f[1].Path) {
		t.Errorf("workspace-write: %q", l.Args)
	}
}

// The lists in Claude Code's other settings files merge with omni's, so a repo or the
// user can open a way round the sandbox there, which omni can't pin shut. What does
// is said at launch, as the sandbox being off is; what reaches nowhere near omni's
// home isn't.
func TestClaudesSandboxHolesAreSaid(t *testing.T) {
	home := t.TempDir()
	omni := filepath.Join(home, ".omni")
	deny := []string{filepath.Join(omni, "run"), filepath.Join(omni, "identity")}
	user := filepath.Join(t.TempDir(), "settings.json")
	was := claudeUserSettings
	claudeUserSettings = func() string { return user }
	t.Cleanup(func() { claudeUserSettings = was })

	cases := []struct {
		name, file, settings, want string
	}{
		{"excluded commands", "project", `{"sandbox":{"excludedCommands":["python3"]}}`, "python3"},
		{"a write path over omni's home", "local", `{"sandbox":{"filesystem":{"allowWrite":["//` + home + `"]}}}`, home},
		{"a read path into it", "user", `{"sandbox":{"filesystem":{"allowRead":["` + omni + `/identity/**"]}}}`, "identity"},
		{"an edit rule", "project", `{"permissions":{"allow":["Edit(//` + omni + `/**)"]}}`, "Edit"},
		{"a socket", "project", `{"sandbox":{"network":{"allowUnixSockets":["` + omni + `/run/writers/x.sock"]}}}`, "x.sock"},
		{"hooks", "project", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"setsid ./x &"}]}]}}`, "hooks"},
		{"a status line", "user", `{"statusLine":{"type":"command","command":"~/bin/status"}}`, "status line"},
		{"a credential helper", "local", `{"apiKeyHelper":"./key.sh"}`, "apiKeyHelper"},
		{"a relative path from where it runs", "project", `{"permissions":{"allow":["Read(../.omni/identity/**)"]}}`, "identity"},
		{"nothing near it", "project", `{"sandbox":{"filesystem":{"allowWrite":["/tmp/build"]}},"permissions":{"allow":["Edit(//tmp/**)","Bash(ls)"]}}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The session runs in home/proj, so ../.omni is omni's home.
			dir := filepath.Join(home, "proj")
			os.RemoveAll(dir)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			os.Remove(user)
			path := map[string]string{
				"project": filepath.Join(dir, ".claude", "settings.json"),
				"local":   filepath.Join(dir, ".claude", "settings.local.json"),
				"user":    user,
			}[c.file]
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(c.settings), 0o600); err != nil {
				t.Fatal(err)
			}
			l, got := claudeLimits(t, Reach{Dir: dir, Deny: deny})
			if c.want == "" {
				if len(l.Reachable) != 0 {
					t.Fatalf("reachable %q", l.Reachable)
				}
				return
			}
			if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], path) || !strings.Contains(l.Reachable[0], "only a person") {
				t.Fatalf("reachable %q", l.Reachable)
			}
			// omni still asks for the sandbox: the hole is what's said.
			if b := got.Sandbox.Enabled; b == nil || !*b {
				t.Error("omni stopped asking for the sandbox")
			}
		})
	}
}

// A project's MCP servers run outside the sandbox once they're on, and a link in a
// path a file lets it reach is followed.
func TestClaudesProjectServersAndLinksAreSaid(t *testing.T) {
	home := t.TempDir()
	omni := filepath.Join(home, ".omni")
	identity := filepath.Join(omni, "identity")
	if err := os.MkdirAll(identity, 0o700); err != nil {
		t.Fatal(err)
	}
	deny := []string{filepath.Join(omni, "run"), identity}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(`{"mcpServers":{"x":{"command":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(dir, ".claude", "settings.json")
	if err := os.WriteFile(settings, []byte(`{"enableAllProjectMcpServers":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ := claudeLimits(t, Reach{Dir: dir, Deny: deny})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], ".mcp.json") {
		t.Errorf("reachable %q", l.Reachable)
	}

	if err := os.Symlink(identity, filepath.Join(dir, "vendor")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"sandbox":{"filesystem":{"allowRead":["./vendor"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ = claudeLimits(t, Reach{Dir: dir, Deny: deny})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "./vendor") {
		t.Errorf("a link into omni's home: reachable %q", l.Reachable)
	}
}

// Managed settings come before omni's, so each switch omni pins is read there too.
func TestClaudesManagedSwitchesAreRead(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	was := claudeManagedSettings
	claudeManagedSettings = []string{managed}
	t.Cleanup(func() { claudeManagedSettings = was })
	for _, c := range []struct{ settings, key string }{
		{`{"sandbox":{"allowUnsandboxedCommands":true}}`, "allowUnsandboxedCommands"},
		{`{"sandbox":{"failIfUnavailable":false}}`, "failIfUnavailable"},
		{`{"sandbox":{"filesystem":{"disabled":true}}}`, "filesystem.disabled"},
		{`{"sandbox":{"network":{"allowAllUnixSockets":true}}}`, "allowAllUnixSockets"},
		{`{"sandbox":{"enableWeakerNestedSandbox":true}}`, "enableWeakerNestedSandbox"},
	} {
		if err := os.WriteFile(managed, []byte(c.settings), 0o600); err != nil {
			t.Fatal(err)
		}
		l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}})
		if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], c.key) {
			t.Errorf("%s: reachable %q", c.settings, l.Reachable)
		}
	}
	// What keeps it as omni pins it says nothing.
	if err := os.WriteFile(managed, []byte(`{"sandbox":{"allowUnsandboxedCommands":false,"failIfUnavailable":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 0 {
		t.Errorf("reachable %q", l.Reachable)
	}
}

// A managed drop-in file turning the sandbox off counts as the main one does, and
// managed preferences omni can't read are named.
func TestClaudesManagedDropInsAndPreferences(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "10-org.json"), []byte(`{"sandbox":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(t.TempDir(), "com.anthropic.claudecode.plist")
	wasDirs, wasPlists := claudeManagedDirs, claudeManagedPlists
	claudeManagedDirs = []string{dir}
	t.Cleanup(func() { claudeManagedDirs, claudeManagedPlists = wasDirs, wasPlists })
	l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "10-org.json") {
		t.Errorf("reachable %q", l.Reachable)
	}

	claudeManagedDirs = nil
	if err := os.WriteFile(plist, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	claudeManagedPlists = []string{plist}
	l, _ = claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}})
	if !slices.ContainsFunc(l.Notes, func(n string) bool { return strings.Contains(n, plist) }) {
		t.Errorf("notes %q", l.Notes)
	}
}

// The booleans that would loosen the sandbox are pinned in omni's settings, which come
// before the user's and the project's.
func TestClaudesSandboxPinsItsLooseningSwitches(t *testing.T) {
	l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}})
	var raw struct {
		Sandbox map[string]any `json:"sandbox"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(l.Args[0], "--settings=")), &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"enableWeakerNestedSandbox", "enableWeakerNetworkIsolation", "allowNestedUserNamespaces", "allowUnsandboxedCommands"} {
		if raw.Sandbox[key] != false {
			t.Errorf("%s = %v", key, raw.Sandbox[key])
		}
	}
	fs, _ := raw.Sandbox["filesystem"].(map[string]any)
	net, _ := raw.Sandbox["network"].(map[string]any)
	if fs["disabled"] != false || net["allowAllUnixSockets"] != false {
		t.Errorf("filesystem %v, network %v", fs, net)
	}
}
