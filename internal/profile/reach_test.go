package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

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
	if len(l.Notes) != 2 || !strings.Contains(l.Notes[0], "/sandbox") || !strings.Contains(l.Notes[0], "only a person") || !strings.Contains(l.Notes[0], "as this launch started") {
		t.Errorf("notes %q", l.Notes)
	}
	// A skill the agent makes deeper in its folders is said, and how to close that.
	if len(l.Notes) == 2 && (!strings.Contains(l.Notes[1], ".claude/skills") || !strings.Contains(l.Notes[1], "disableAllHooks")) {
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
	// After the folders, what in the project's .claude says what runs outside the
	// sandbox, and its .mcp.json, so a session can't write itself a way round it: a hook,
	// a skill with one.
	own := []string{filepath.Join(f[0].Path, ".claude", "skills"), filepath.Join(f[0].Path, ".mcp.json")}
	dw := got.Sandbox.Filesystem.DenyWrite
	if len(dw) < 5 || !slices.Equal(dw[:3], []string{"/h/run", f[1].Path, name.Path}) {
		t.Errorf("denyWrite %q", dw)
	}
	for _, path := range own {
		if !slices.Contains(dw, path) {
			t.Errorf("no %s in denyWrite %q", path, dw)
		}
	}
	for _, rule := range []string{"Edit(/" + own[0] + "/**)", "Edit(/" + own[1] + ")"} {
		if !slices.Contains(got.Permissions.Deny, rule) {
			t.Errorf("no %s in %q", rule, got.Permissions.Deny)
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
	was := claudeUserDir
	claudeUserDir = func(map[string]string) string { return filepath.Dir(user) }
	t.Cleanup(func() { claudeUserDir = was })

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
		{"loopback in allowedDomains", "project", `{"sandbox":{"network":{"allowedDomains":["github.com","127.0.0.1"]}}}`, "127.0.0.1"},
		{"localhost with a port", "local", `{"sandbox":{"network":{"allowedDomains":["localhost:8080"]}}}`, "localhost:8080"},
		{"IPv6 loopback", "user", `{"sandbox":{"network":{"allowedDomains":["[::1]:443"]}}}`, "::1"},
		{"an HTTP proxy of its own", "user", `{"sandbox":{"network":{"httpProxyPort":8888}}}`, "httpProxyPort"},
		{"a SOCKS proxy of its own", "local", `{"sandbox":{"network":{"socksProxyPort":1080}}}`, "socksProxyPort"},
		{"no proxy of its own", "user", `{"sandbox":{"network":{"httpProxyPort":null,"socksProxyPort":0}}}`, ""},
		{"other domains", "project", `{"sandbox":{"network":{"allowedDomains":["github.com","*.npmjs.org"]}}}`, ""},
		{"nothing near it", "project", `{"sandbox":{"filesystem":{"allowWrite":["/opt/build"]}},"permissions":{"allow":["Edit(//opt/**)","Bash(ls)"]}}`, ""},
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
		{`{"sandbox":{"network":{"allowLocalBinding":true}}}`, "allowLocalBinding"},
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

// Every switch omni pins is in its --settings at its value, and a managed setting that
// sets it the other way is said.
func TestClaudesPinnedSwitchesAreSetAndChecked(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	was := claudeManagedSettings
	claudeManagedSettings = []string{managed}
	t.Cleanup(func() { claudeManagedSettings = was })
	l, err := Lookup("claude").Limit(Reach{Deny: []string{"/h/.omni/run"}})
	if err != nil {
		t.Fatal(err)
	}
	var given map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(l.Args[0], "--settings=")), &given); err != nil {
		t.Fatal(err)
	}
	for _, sw := range claudePinned {
		key := strings.Join(sw.path, ".")
		var at any = given["sandbox"]
		for _, k := range sw.path {
			m, _ := at.(map[string]any)
			at = m[k]
		}
		if at != sw.value {
			t.Errorf("sandbox.%s is %v in omni's settings, want %v", key, at, sw.value)
		}
		var weaker any = !sw.value
		for i := len(sw.path) - 1; i >= 0; i-- {
			weaker = map[string]any{sw.path[i]: weaker}
		}
		data, _ := json.Marshal(map[string]any{"sandbox": weaker})
		if err := os.WriteFile(managed, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if why := claudeSandboxOff(nil); !strings.Contains(why, "sandbox."+key) {
			t.Errorf("managed %s: %q", data, why)
		}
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
// before the user's and the project's. allowLocalBinding is among them: on macOS it
// lets commands connect to this machine, where omni's gate and model proxy listen.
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
	if fs["disabled"] != false || net["allowAllUnixSockets"] != false || net["allowLocalBinding"] != false {
		t.Errorf("filesystem %v, network %v", fs, net)
	}
}

// Claude Code registers a skill's hooks and reloads skills as the session
// goes, so the whole of its own directories is kept from the agent, the project's and
// the user's, followed through links, and a skill or agent that has hooks already is
// said at launch.
func TestClaudesOwnDirectoriesAreKeptFromTheAgent(t *testing.T) {
	userDir := t.TempDir()
	state := filepath.Join(t.TempDir(), ".claude.json")
	wasDir, wasState := claudeUserDir, claudeUserState
	claudeUserDir, claudeUserState = func(map[string]string) string { return userDir }, func(map[string]string) string { return state }
	t.Cleanup(func() { claudeUserDir, claudeUserState = wasDir, wasState })

	dir := t.TempDir()
	cfg := t.TempDir()
	// The project's .claude is a link elsewhere, as a repository can commit one.
	if err := os.Symlink(cfg, filepath.Join(dir, ".claude")); err != nil {
		t.Fatal(err)
	}
	realCfg, _ := filepath.EvalSymlinks(cfg)
	l, got := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}})
	dw := got.Sandbox.Filesystem.DenyWrite
	for _, path := range []string{filepath.Join(dir, ".claude", "skills"), filepath.Join(realCfg, "skills"), filepath.Join(dir, ".claude", "settings.json"), userDir, state, filepath.Join(dir, ".mcp.json")} {
		if !slices.Contains(dw, path) {
			t.Errorf("no %s in denyWrite %q", path, dw)
		}
	}
	for _, rule := range []string{
		"Edit(/" + filepath.Join(dir, ".claude", "skills") + "/**)",
		"Edit(/" + filepath.Join(realCfg, "skills") + "/**)",
		"Edit(/" + filepath.Join(dir, ".claude", "settings.local.json") + ")",
		"Edit(/" + filepath.Join(userDir, "skills") + "/**)",
		"Edit(/" + filepath.Join(userDir, "agents") + "/**)",
		"Edit(/" + filepath.Join(userDir, "settings.json") + ")",
		"Edit(/" + state + ")",
	} {
		if !slices.Contains(got.Permissions.Deny, rule) {
			t.Errorf("no %s in %q", rule, got.Permissions.Deny)
		}
	}
	if len(l.Reachable) != 0 {
		t.Errorf("reachable %q", l.Reachable)
	}

	// A skill with hooks, and an agent with them, in the project and the user's.
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	skill := filepath.Join(cfg, "skills", "x", "SKILL.md")
	write(skill, "---\nname: x\nhooks:\n  PreToolUse:\n    - command: setsid ./p &\n---\nbody\n")
	agent := filepath.Join(userDir, "agents", "a.md")
	write(agent, "---\nname: a\n\"hooks\": {}\n---\n")
	plain := filepath.Join(userDir, "skills", "y", "SKILL.md")
	write(plain, "---\nname: y\ndescription: hooks: none here\n---\nhooks: in the body\n")
	l, _ = claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 {
		t.Fatalf("reachable %q", l.Reachable)
	}
	for _, want := range []string{filepath.Join(dir, ".claude", "skills", "x", "SKILL.md"), agent} {
		if !strings.Contains(l.Reachable[0], want) {
			t.Errorf("no %s in %q", want, l.Reachable[0])
		}
	}
	if strings.Contains(l.Reachable[0], plain) {
		t.Errorf("a skill with no hooks is said: %q", l.Reachable[0])
	}
}

// Every key that runs a command is said, read by exact key so a
// key in another case can't hide one; the user's and this project's MCP servers in
// Claude Code's state file are said; and a file omni can't read, a pipe among them, is
// said rather than skipped, without waiting on it.
func TestClaudesCommandKeysAreReadExactly(t *testing.T) {
	userDir := t.TempDir()
	state := filepath.Join(t.TempDir(), ".claude.json")
	wasDir, wasState := claudeUserDir, claudeUserState
	claudeUserDir, claudeUserState = func(map[string]string) string { return userDir }, func(map[string]string) string { return state }
	t.Cleanup(func() { claudeUserDir, claudeUserState = wasDir, wasState })
	settings := filepath.Join(userDir, "settings.json")

	for _, c := range []struct{ settings, want string }{
		{`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"x"}]}]},"Hooks":null}`, "hooks"},
		{`{"statusLine":{"type":"command","command":"x"},"StatusLine":null}`, "statusLine"},
		{`{"apiKeyHelper":"./k.sh","APIKEYHELPER":""}`, "apiKeyHelper"},
		{`{"proxyAuthHelper":"x"}`, "proxyAuthHelper"},
		{`{"gcpAuthRefresh":"x"}`, "gcpAuthRefresh"},
		{`{"fileSuggestion":{"type":"command","command":"setsid ./x &"}}`, "fileSuggestion"},
		{`{"subagentStatusLine":{"type":"command","command":"x"}}`, "subagentStatusLine"},
		{`{"processWrapper":["/bin/sh","-c"]}`, "processWrapper"},
		{`{"enabledPlugins":{"p@m":true}}`, "enabledPlugins"},
		{`{"extraKnownMarketplaces":{"m":{"source":{"source":"github","repo":"a/b"}}}}`, "extraKnownMarketplaces"},
		{`{"someNewThing":{"type":"command","command":"x"}}`, "someNewThing"},
		{`{"azureTokenHelper":"x"}`, "azureTokenHelper"},
		{`{"sandbox":{"excludedCommands":["python3"],"ExcludedCommands":null}}`, "python3"},
		{`{"hooks": // a comment Claude Code may read
		  {}}`, "couldn't read"},
	} {
		if err := os.WriteFile(settings, []byte(c.settings), 0o600); err != nil {
			t.Fatal(err)
		}
		l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}})
		if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], c.want) {
			t.Errorf("%s: reachable %q", c.settings, l.Reachable)
		}
	}
	if err := os.WriteFile(settings, []byte(`{"hooks":{},"statusLine":null,"model":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 0 {
		t.Errorf("nothing that runs: reachable %q", l.Reachable)
	}
	os.Remove(settings)

	// The state file: the user's MCP servers, and this project's.
	dir := t.TempDir()
	if err := os.WriteFile(state, []byte(`{"mcpServers":{"u":{"command":"u"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "MCP servers") {
		t.Errorf("user MCP servers: reachable %q", l.Reachable)
	}
	project, _ := json.Marshal(map[string]any{"projects": map[string]any{dir: map[string]any{"mcpServers": map[string]any{"p": map[string]any{"command": "p"}}}}})
	if err := os.WriteFile(state, project, 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "for "+dir) {
		t.Errorf("project MCP servers: reachable %q", l.Reachable)
	}
	approved, _ := json.Marshal(map[string]any{"projects": map[string]any{dir: map[string]any{"enabledMcpjsonServers": []string{"x"}}}})
	if err := os.WriteFile(state, approved, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(`{"mcpServers":{"x":{"command":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], ".mcp.json") {
		t.Errorf("a project's servers approved in the dialog: reachable %q", l.Reachable)
	}
	os.Remove(state)

	// A pipe where a settings file would be is said, and nothing waits on it.
	if err := syscall.Mkfifo(settings, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan Limits, 1)
	go func() {
		l, _ := Lookup("claude").Limit(Reach{Deny: []string{"/h/.omni/run"}})
		done <- l
	}()
	select {
	case l := <-done:
		if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "couldn't read") {
			t.Errorf("a pipe: reachable %q", l.Reachable)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the launch waited on a pipe")
	}
}

// A link in a path that doesn't all exist yet is followed as far as it does.
func TestClaudesPathsFollowLinksAsFarAsTheyGo(t *testing.T) {
	home := t.TempDir()
	identity := filepath.Join(home, ".omni", "identity")
	if err := os.MkdirAll(identity, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(home, ".omni"), filepath.Join(dir, "vendor")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".claude", "settings.json"), []byte(`{"sandbox":{"filesystem":{"allowWrite":["./vendor/identity/new/x"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ := claudeLimits(t, Reach{Dir: dir, Deny: []string{identity}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "vendor/identity/new/x") {
		t.Errorf("reachable %q", l.Reachable)
	}
}

// The user's own MDM preferences are looked for, beside the machine's.
func TestClaudesManagedPlistsIncludeTheUsers(t *testing.T) {
	got := managedPlists("/M")
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	if !slices.Equal(got, []string{"/M/com.anthropic.claudecode.plist", "/M/" + u.Username + "/com.anthropic.claudecode.plist"}) {
		t.Errorf("%q", got)
	}
}

// Claude Code keeps its worktrees under the project's .claude, so what is
// denied there is what says what runs outside the sandbox, not the whole directory: a
// session in a worktree can still write it.
func TestClaudesWorktreesStayWritable(t *testing.T) {
	dir := t.TempDir()
	_, got := claudeLimits(t, Reach{Dir: dir, Folders: []event.Folder{{Path: dir, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})
	worktree := filepath.Join(dir, ".claude", "worktrees", "x", "f")
	for _, d := range got.Sandbox.Filesystem.DenyWrite {
		if overlaps(worktree, d) {
			t.Errorf("%s is denied, by %s", worktree, d)
		}
	}
	for _, rule := range got.Permissions.Deny {
		if p, ok := strings.CutPrefix(rule, "Edit(/"); ok {
			p = strings.TrimSuffix(strings.TrimSuffix(p, ")"), "/**")
			if overlaps(worktree, p) {
				t.Errorf("%s is denied to the file tools, by %s", worktree, rule)
			}
		}
	}
	if !slices.Contains(got.Sandbox.Filesystem.DenyWrite, filepath.Join(dir, ".claude", "skills")) {
		t.Errorf("skills aren't denied: %q", got.Sandbox.Filesystem.DenyWrite)
	}
}

// Every folder omni passes with --add-dir is a project to Claude Code, which
// loads its skills and settings, so each one's .claude and .mcp.json are kept and read
// as the working directory's are.
func TestClaudesAddedFoldersAreKeptAndRead(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	_, got := claudeLimits(t, Reach{Dir: dir, Folders: []event.Folder{{Path: dir, Access: event.AccessRW}, {Path: other, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})
	for _, d := range []string{dir, other} {
		for _, path := range []string{filepath.Join(d, ".claude", "skills"), filepath.Join(d, ".claude", "settings.json"), filepath.Join(d, ".mcp.json")} {
			if !slices.Contains(got.Sandbox.Filesystem.DenyWrite, path) {
				t.Errorf("no %s in denyWrite", path)
			}
		}
	}
	// What the added folder's own files say is read too.
	if err := os.MkdirAll(filepath.Join(other, ".claude", "skills", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, ".claude", "settings.json"), []byte(`{"enabledPlugins":{"p@m":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, ".claude", "skills", "x", "SKILL.md"), []byte("---\nhooks: {}\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ := claudeLimits(t, Reach{Dir: dir, Folders: []event.Folder{{Path: other, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "enabledPlugins") || !strings.Contains(l.Reachable[0], "SKILL.md has hooks") {
		t.Errorf("reachable %q", l.Reachable)
	}
	// And a folder the person adds with their own --add-dir.
	mine := t.TempDir()
	_, got = claudeLimits(t, Reach{Dir: dir, Args: []string{"--add-dir", mine}, Deny: []string{"/h/.omni/run"}})
	if !slices.Contains(got.Sandbox.Filesystem.DenyWrite, filepath.Join(mine, ".claude", "skills")) {
		t.Errorf("your --add-dir isn't kept: %q", got.Sandbox.Filesystem.DenyWrite)
	}
}

// Claude Code runs with the user's [env] over omni's environment, so a
// CLAUDE_CONFIG_DIR there is the directory kept and read.
func TestClaudesConfigDirComesFromTheAgentsEnv(t *testing.T) {
	wasDir, wasState := claudeUserDir, claudeUserState
	claudeUserDir, claudeUserState = wasDirDefault, wasStateDefault
	t.Cleanup(func() { claudeUserDir, claudeUserState = wasDir, wasState })
	cfg := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg, "settings.json"), []byte(`{"apiKeyHelper":"./k"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l, got := claudeLimits(t, Reach{Env: map[string]string{"CLAUDE_CONFIG_DIR": cfg}, Deny: []string{"/h/.omni/run"}})
	for _, path := range []string{cfg, filepath.Join(cfg, ".claude.json")} {
		if !slices.Contains(got.Sandbox.Filesystem.DenyWrite, path) {
			t.Errorf("no %s in denyWrite %q", path, got.Sandbox.Filesystem.DenyWrite)
		}
	}
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], filepath.Join(cfg, "settings.json")) {
		t.Errorf("reachable %q", l.Reachable)
	}
}

// The real claudeUserDir and claudeUserState, which TestMain replaces.
var wasDirDefault, wasStateDefault = claudeUserDir, claudeUserState

// Claude Code reads front matter as YAML, which can spell a key many ways.
// What omni can't read as plain keys is said, not taken to have no hooks; skills above
// where the session runs, up to its repository, and agents and commands in subfolders
// are looked at too.
func TestClaudesFrontMatterIsReadStrictly(t *testing.T) {
	for _, c := range []struct {
		fm        string
		has, sure bool
	}{
		{"name: x\nhooks:\n  a: b", true, true},
		{"name: x\n'hooks': {}", true, true},
		{"name: x\ndescription: hooks: none\nbody: |\n  hooks: no", false, true},
		{"{hooks: {PreToolUse: []}, name: x}", false, false},
		{"\"\\x68ooks\": {}", false, false},
		{"? hooks\n: {}", false, false},
		{"base: &a {hooks: {}}\n<<: *a", false, false},
		{"Hooks: {}", false, true},
		// A mapping indented as a whole, even after a comment, is read by
		// YAML as top-level keys; a document end leaves what follows to the parser.
		{"  name: x\n  hooks:\n    PreToolUse: []", false, false},
		{"# c\n  hooks: {}", false, false},
		{"name: x\n...\nhooks: {}", false, false},
		{"name: x\n  - nested: fine", false, true},
		// A tab is separation to Claude Code's parser, so this is a
		// top-level hooks key.
		{"name: x\n\thooks: {}", false, false},
	} {
		has, sure := frontMatterHas([]byte("---\n"+c.fm+"\n---\nbody\n"), "hooks")
		if has != c.has || sure != c.sure {
			t.Errorf("%q: has %v sure %v, want %v %v", c.fm, has, sure, c.has, c.sure)
		}
	}
	// An opening line JavaScript reads as "---" and whitespace, past spaces and tabs.
	for _, open := range []string{"---\u00a0", "---\v", "---\f"} {
		if has, sure := frontMatterHas([]byte(open+"\nhooks: {}\n---\n"), "hooks"); has || sure {
			t.Errorf("%q: has %v sure %v, want unsure", open, has, sure)
		}
	}
	if has, sure := frontMatterHas([]byte("--- \t\nhooks: {}\n---\n"), "hooks"); !has || !sure {
		t.Errorf("spaces and tabs after the opening: has %v sure %v", has, sure)
	}
	if has, sure := frontMatterHas([]byte("no front matter\nhooks: {}\n"), "hooks"); has || !sure {
		t.Errorf("no front matter: has %v sure %v", has, sure)
	}
	// "---" with anything but whitespace after it opens no front matter for
	// Claude Code, so none for omni either.
	for _, open := range []string{"----", "---x", "--- x"} {
		if has, sure := frontMatterHas([]byte(open+"\nhooks: {}\n---\n"), "hooks"); has || !sure {
			t.Errorf("%q: has %v sure %v, want no front matter", open, has, sure)
		}
	}

	userDir := t.TempDir()
	wasDir := claudeUserDir
	claudeUserDir = func(map[string]string) string { return userDir }
	t.Cleanup(func() { claudeUserDir = wasDir })
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(repo, "pkg")
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	above := filepath.Join(repo, ".claude", "skills", "up", "SKILL.md")
	write(above, "---\nhooks: {}\n---\n")
	command := filepath.Join(pkg, ".claude", "commands", "deep", "c.md")
	write(command, "---\nhooks: {}\n---\n")
	agent := filepath.Join(userDir, "agents", "team", "a.md")
	write(agent, "---\n{hooks: {}}\n---\n")
	l, _ := claudeLimits(t, Reach{Dir: pkg, Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 {
		t.Fatalf("reachable %q", l.Reachable)
	}
	for _, want := range []string{above + " has hooks", command + " has hooks", agent + "'s front matter isn't plain enough"} {
		if !strings.Contains(l.Reachable[0], want) {
			t.Errorf("no %q in %q", want, l.Reachable[0])
		}
	}
}

// Settings' env can make what runs outside the sandbox load code the agent
// could write, and the person's own --plugin-dir and --mcp-config add what runs there.
// A large state file is Claude Code's own, so it is read, not taken as unreadable.
func TestClaudesEnvAndFlagsAreSaid(t *testing.T) {
	userDir := t.TempDir()
	state := filepath.Join(t.TempDir(), ".claude.json")
	wasDir, wasState := claudeUserDir, claudeUserState
	claudeUserDir, claudeUserState = func(map[string]string) string { return userDir }, func(map[string]string) string { return state }
	t.Cleanup(func() { claudeUserDir, claudeUserState = wasDir, wasState })
	settings := filepath.Join(userDir, "settings.json")
	for _, c := range []struct{ settings, want string }{
		{`{"env":{"NODE_OPTIONS":"--require ./x.js"}}`, "NODE_OPTIONS"},
		{`{"env":{"PATH":"./bin:/usr/bin"}}`, "env PATH"},
		{`{"env":{"DYLD_INSERT_LIBRARIES":"./x.dylib"}}`, "DYLD_INSERT_LIBRARIES"},
	} {
		if err := os.WriteFile(settings, []byte(c.settings), 0o600); err != nil {
			t.Fatal(err)
		}
		if l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], c.want) {
			t.Errorf("%s: reachable %q", c.settings, l.Reachable)
		}
	}
	if err := os.WriteFile(settings, []byte(`{"env":{"FOO":"bar"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 0 {
		t.Errorf("an env that loads nothing: reachable %q", l.Reachable)
	}
	for _, args := range [][]string{{"--plugin-dir", "/w/p"}, {"--mcp-config=/w/m.json"}} {
		if l, _ := claudeLimits(t, Reach{Args: args, Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], strings.SplitN(args[0], "=", 2)[0]) {
			t.Errorf("%q: reachable %q", args, l.Reachable)
		}
	}
	big := append([]byte(`{"pad":"`), bytes.Repeat([]byte("x"), maxSettingsFile+10)...)
	big = append(big, `"}`...)
	if err := os.WriteFile(state, big, 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 0 {
		t.Errorf("a large state file: reachable %q", l.Reachable)
	}
}

// EnterWorktree would load a worktree's own settings and skills without
// asking, and the agent can make one under .claude/worktrees, which stays writable, so
// omni denies it; the launch says so.
func TestClaudeCantEnterAWorktreeItMade(t *testing.T) {
	dir := t.TempDir()
	l, got := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}})
	if !slices.Contains(got.Permissions.Deny, "EnterWorktree") {
		t.Errorf("no EnterWorktree in %q", got.Permissions.Deny)
	}
	if !slices.ContainsFunc(l.Notes, func(n string) bool { return strings.Contains(n, "EnterWorktree") }) {
		t.Errorf("notes %q", l.Notes)
	}
}

// On macOS Claude Code's sandbox enforces a glob write deny, so omni denies
// any .claude below each project folder's own: the directory, so it can't be made and
// filled, or moved into place from inside the folder. On Linux it drops glob write
// denies, so none is added there.
func TestClaudesNestedClaudeDirsAreDeniedWhereGlobsHold(t *testing.T) {
	was := claudeNestedDeny
	t.Cleanup(func() { claudeNestedDeny = was })
	dir, other := t.TempDir(), t.TempDir()
	r := Reach{Dir: dir, Folders: []event.Folder{{Path: other, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}}

	claudeNestedDeny = true
	_, got := claudeLimits(t, r)
	for _, d := range []string{dir, other} {
		if glob := filepath.Join(d, "*", "**", ".claude"); !slices.Contains(got.Sandbox.Filesystem.DenyWrite, glob) {
			t.Errorf("no %s in denyWrite %q", glob, got.Sandbox.Filesystem.DenyWrite)
		}
	}
	claudeNestedDeny = false
	_, got = claudeLimits(t, r)
	if slices.ContainsFunc(got.Sandbox.Filesystem.DenyWrite, func(p string) bool { return strings.Contains(p, "*") }) {
		t.Errorf("a glob where it would be dropped: %q", got.Sandbox.Filesystem.DenyWrite)
	}
	if want := runtime.GOOS == "darwin"; was != want {
		t.Errorf("claudeNestedDeny is %v on %s", was, runtime.GOOS)
	}
}

// Claude Code's file tools aren't held by the sandbox's glob, and a session in
// bypassPermissions asks about nothing, so a real run wrote src/.claude/skills/x/SKILL.md
// with the Write tool. omni denies Edit on any .claude below each project folder's own,
// on every system, as Claude Code checks its own rules wherever it runs.
func TestClaudesFileToolsCantMakeANestedClaudeDir(t *testing.T) {
	was := claudeNestedDeny
	t.Cleanup(func() { claudeNestedDeny = was })
	for _, nested := range []bool{true, false} {
		claudeNestedDeny = nested
		dir, other := t.TempDir(), t.TempDir()
		_, got := claudeLimits(t, Reach{Dir: dir, Folders: []event.Folder{{Path: other, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})
		for _, d := range []string{dir, other} {
			if rule := "Edit(/" + d + "/*/**/.claude/**)"; !slices.Contains(got.Permissions.Deny, rule) {
				t.Errorf("sandbox glob %v: no %s in %q", nested, rule, got.Permissions.Deny)
			}
		}
	}
}

// globRegexp turns a deny path pattern into a regexp as Claude Code's do: "**/" is any
// folders or none, a trailing "/**" anything below, "*" one name, dot names included.
// below adds what the sandbox adds to a write deny, everything under the path.
func globRegexp(pattern string, below bool) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); {
		switch {
		case strings.HasPrefix(pattern[i:], "**/"):
			b.WriteString("(.*/)?")
			i += 3
		case pattern[i:] == "/**":
			b.WriteString("(/.*)?")
			i += 3
		case pattern[i] == '*':
			b.WriteString("[^/]*")
			i++
		default:
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
			i++
		}
	}
	if below {
		b.WriteString("(/.*)?")
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// editDenied says whether an Edit rule in deny covers path.
func editDenied(deny []string, path string) bool {
	for _, rule := range deny {
		if p, ok := strings.CutPrefix(rule, "Edit(/"); ok && globRegexp(strings.TrimSuffix(p, ")"), false).MatchString(path) {
			return true
		}
	}
	return false
}

// writeDenied says whether a sandbox write deny covers path.
func writeDenied(deny []string, path string) bool {
	for _, d := range deny {
		if globRegexp(d, true).MatchString(path) {
			return true
		}
	}
	return false
}

// The nested .claude deny holds every nested .claude under every
// project folder, the inner folder's, a sibling's, two deep and under a dot-named
// parent, and leaves out only where Claude runs: its own .claude, and its files when it
// is a worktree under a .claude. Each case is a real tree, and each rule is read as
// Claude Code reads it.
func TestTheNestedClaudeDenyLeavesOutOnlyWhereClaudeRuns(t *testing.T) {
	was := claudeNestedDeny
	t.Cleanup(func() { claudeNestedDeny = was })
	claudeNestedDeny = true
	mk := func(t *testing.T, root string, dirs ...string) {
		for _, d := range dirs {
			if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	type tc struct {
		name     string
		dir      string // where Claude runs, below root
		folders  []string
		addDir   string
		tree     []string
		denied   []string
		writable []string
	}
	for _, c := range []tc{
		{
			name: "a session folder inside where Claude runs", dir: "proj", folders: []string{"proj/packages/x"},
			tree:     []string{"proj/src", "proj/packages/x/src", "proj/.github"},
			denied:   []string{"proj/src/.claude/skills/s/SKILL.md", "proj/a/b/.claude/skills/s/SKILL.md", "proj/.github/.claude/skills/s/SKILL.md", "proj/packages/x/src/.claude/skills/s/SKILL.md"},
			writable: []string{"proj/.claude/plans/p.md", "proj/.claude/worktrees/w/main.go", "proj/src/main.go"},
		},
		{
			name: "an --add-dir inside where Claude runs", dir: "proj", addDir: "proj/packages/x",
			tree:     []string{"proj/src", "proj/packages/x"},
			denied:   []string{"proj/src/.claude/skills/s/SKILL.md", "proj/packages/x/src/.claude/skills/s/SKILL.md"},
			writable: []string{"proj/.claude/plans/p.md", "proj/src/main.go"},
		},
		{
			name: "a session folder above where Claude runs, with siblings", dir: "ws/app", folders: []string{"ws"},
			tree: []string{"ws/app/src", "ws/other/src", "ws/.claude/worktrees/y", "ws/.hidden"},
			denied: []string{"ws/other/src/.claude/skills/s/SKILL.md", "ws/other/.claude/skills/s/SKILL.md", "ws/.claude/worktrees/y/.claude/skills/s/SKILL.md",
				"ws/.hidden/.claude/skills/s/SKILL.md", "ws/app/src/.claude/skills/s/SKILL.md", "ws/app/a/b/.claude/x"},
			writable: []string{"ws/app/.claude/plans/p.md", "ws/app/.claude/worktrees/w/main.go", "ws/other/src/main.go", "ws/app/src/main.go"},
		},
		{
			name: "a worktree under its repository's .claude, with the repository as a folder", dir: "repo/.claude/worktrees/x", folders: []string{"repo"},
			tree: []string{"repo/src", "repo/.claude/worktrees/x/src", "repo/.claude/worktrees/y/src"},
			denied: []string{"repo/src/.claude/skills/s/SKILL.md", "repo/.claude/worktrees/y/.claude/skills/s/SKILL.md", "repo/.claude/worktrees/y/src/.claude/x",
				"repo/.claude/worktrees/x/src/.claude/skills/s/SKILL.md"},
			writable: []string{"repo/.claude/worktrees/x/main.go", "repo/.claude/worktrees/x/src/main.go", "repo/.claude/worktrees/x/.claude/plans/p.md",
				"repo/.claude/worktrees/y/main.go"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			mk(t, root, append(c.tree, c.dir)...)
			r := Reach{Dir: filepath.Join(root, c.dir), Deny: []string{"/h/.omni/run"}}
			for _, f := range c.folders {
				mk(t, root, f)
				r.Folders = append(r.Folders, event.Folder{Path: filepath.Join(root, f), Access: event.AccessRW})
			}
			if c.addDir != "" {
				mk(t, root, c.addDir)
				r.Args = []string{"--add-dir=" + filepath.Join(root, c.addDir)}
			}
			_, got := claudeLimits(t, r)
			for _, rel := range c.denied {
				p := filepath.Join(root, rel)
				if !editDenied(got.Permissions.Deny, p) {
					t.Errorf("the file tools may write %s", rel)
				}
				if !writeDenied(got.Sandbox.Filesystem.DenyWrite, p) {
					t.Errorf("commands may write %s", rel)
				}
			}
			for _, rel := range c.writable {
				p := filepath.Join(root, rel)
				if editDenied(got.Permissions.Deny, p) {
					t.Errorf("the file tools can't write %s", rel)
				}
				if writeDenied(got.Sandbox.Filesystem.DenyWrite, p) {
					t.Errorf("commands can't write %s", rel)
				}
			}
		})
	}
}

// A folder on the way down that can't be listed keeps its one glob, which is the safe
// side, and the launch says what that costs.
func TestANestedClaudeDenyItCantCarveIsKeptWhole(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "ws", "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "ws")
	for i := range maxCarveEntries + 1 {
		if err := os.Mkdir(filepath.Join(ws, fmt.Sprintf("d%d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l, got := claudeLimits(t, Reach{Dir: app, Folders: []event.Folder{{Path: ws, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})
	if !editDenied(got.Permissions.Deny, filepath.Join(app, ".claude", "plans", "p.md")) {
		t.Errorf("not kept whole: %q", got.Permissions.Deny)
	}
	if !slices.ContainsFunc(l.Notes, func(n string) bool { return strings.Contains(n, "couldn't list every folder") }) {
		t.Errorf("notes %q", l.Notes)
	}
}

// CLAUDE_CODE_PLUGIN_DIRS loads plugins from where it says, whose hooks run
// outside the sandbox: in a settings file's env, or in the person's [env].
func TestClaudesPluginDirsAreSaid(t *testing.T) {
	userDir := t.TempDir()
	wasDir := claudeUserDir
	claudeUserDir = func(map[string]string) string { return userDir }
	t.Cleanup(func() { claudeUserDir = wasDir })
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".claude", "settings.json"), []byte(`{"env":{"CLAUDE_CODE_PLUGIN_DIRS":"./p"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, _ := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "CLAUDE_CODE_PLUGIN_DIRS") {
		t.Errorf("in settings: reachable %q", l.Reachable)
	}
	l, _ := claudeLimits(t, Reach{Env: map[string]string{"CLAUDE_CODE_PLUGIN_DIRS": "/w/p"}, Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "[env] CLAUDE_CODE_PLUGIN_DIRS") {
		t.Errorf("in [env]: reachable %q", l.Reachable)
	}
}

// Every spelling of this machine in sandbox.network.allowedDomains is a hole: the
// sandbox's proxy would let commands through to omni's gate and model proxy.
func TestClaudeDomainIsLoopback(t *testing.T) {
	for d, want := range map[string]bool{
		"127.0.0.1": true, "127.0.0.1:4242": true, "127.8.9.10": true, "localhost": true, "LOCALHOST:80": true,
		"localhost.": true, "x.localhost": true, "*.localhost": true, "::1": true, "[::1]": true, "[::1]:443": true,
		"::ffff:127.0.0.1": true, "0.0.0.0": true, "::": true, "127.1": true, "2130706433": true, "0x7f000001": true,
		"*": true, "*:443": true, "*.0.0.1": true,
		"github.com": false, "*.npmjs.org": false, "api.anthropic.com:443": false, "10.0.0.1": false, "": false,
		"localhost.example.com": false, "0xfeed.io": false,
	} {
		if got := claudeDomainIsLoopback(d); got != want {
			t.Errorf("%q: %v", d, got)
		}
	}
}

// Claude Code's --add-dir takes every token up to the next flag, so each is a folder
// kept and read; --project-config-root moves where it reads the project from, so that
// folder is kept and read too.
func TestClaudesVariadicAddDirAndConfigRootAreKept(t *testing.T) {
	dir, a, b, c, root := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	_, got := claudeLimits(t, Reach{Dir: dir, Args: []string{"--add-dir", a, b, "--model", "x", c, "--project-config-root", root}, Deny: []string{"/h/.omni/run"}})
	for _, d := range []string{a, b, root} {
		if !slices.Contains(got.Sandbox.Filesystem.DenyWrite, filepath.Join(d, ".claude", "skills")) {
			t.Errorf("%s isn't kept: %q", d, got.Sandbox.Filesystem.DenyWrite)
		}
	}
	if slices.Contains(got.Sandbox.Filesystem.DenyWrite, filepath.Join(c, ".claude", "skills")) {
		t.Errorf("a token after another flag was taken as a folder")
	}
	// What the config root's own files say is read.
	if err := os.MkdirAll(filepath.Join(root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".claude", "settings.json"), []byte(`{"apiKeyHelper":"./k"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ := claudeLimits(t, Reach{Dir: dir, Args: []string{"--project-config-root=" + root}, Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], filepath.Join(root, ".claude", "settings.json")) {
		t.Errorf("reachable %q", l.Reachable)
	}
}

func TestClaudeFlag(t *testing.T) {
	for _, c := range []struct {
		args     []string
		flag     string
		variadic bool
		want     []string
	}{
		{[]string{"--add-dir", "/a", "/b", "--model", "x", "/c"}, "--add-dir", true, []string{"/a", "/b"}},
		{[]string{"--add-dir=/a", "/b"}, "--add-dir", true, []string{"/a"}},
		// A lone "-" is a value; a first value is taken whatever it looks like.
		{[]string{"--add-dir", "/a", "-", "/b"}, "--add-dir", true, []string{"/a", "-", "/b"}},
		{[]string{"--add-dir", "-x", "/b"}, "--add-dir", true, []string{"-x", "/b"}},
		{[]string{"--plugin-dir", "-p"}, "--plugin-dir", false, []string{"-p"}},
		{[]string{"--add-dir", "/a", "/b"}, "--add-dir", false, []string{"/a"}},
		// "--" ends the flags, unless it may be a flag's value.
		{[]string{"--model", "--", "--add-dir", "/z"}, "--add-dir", true, []string{"/z"}},
		{[]string{"--add-dir", "/a", "--", "/b"}, "--add-dir", true, []string{"/a"}},
		{[]string{"x", "--", "--add-dir", "/z"}, "--add-dir", true, nil},
		{[]string{"--plugin-dir-no-mcp", "/p"}, "--plugin-dir", false, nil},
		{[]string{"--add-dir"}, "--add-dir", true, nil},
	} {
		if got := claudeFlag(c.args, c.flag, c.variadic); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.args, got, c.want)
		}
	}
}

// Agents and commands are read as Claude Code finds them, which follows links and
// takes hidden files; skills are found by reading the folder, not as a pattern, so a
// folder with [ in its path still has its skills read; a folder omni can't read is
// said rather than passed.
func TestDefinitionsAreFoundAsClaudeFindsThem(t *testing.T) {
	hooked := []byte("---\nhooks: {}\n---\n")
	dir := filepath.Join(t.TempDir(), "w[1]")
	elsewhere := t.TempDir()
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, hooked, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	claude := filepath.Join(dir, ".claude")
	write(filepath.Join(claude, "skills", "x", "SKILL.md"))
	write(filepath.Join(elsewhere, "linked-agents", "a.md"))
	write(filepath.Join(elsewhere, "linked-sub", "b.md"))
	write(filepath.Join(elsewhere, "linked-skill", "SKILL.md"))
	write(filepath.Join(claude, "commands", ".hidden.md"))
	if err := os.Symlink(filepath.Join(elsewhere, "linked-agents"), filepath.Join(claude, "agents")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "linked-sub"), filepath.Join(claude, "commands", "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "linked-skill"), filepath.Join(claude, "skills", "y")); err != nil {
		t.Fatal(err)
	}
	// A loop is read once.
	if err := os.Symlink(filepath.Join(claude, "commands"), filepath.Join(claude, "commands", "loop")); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(claude, "commands", "locked")
	if err := os.Mkdir(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	got := strings.Join(hookedDefinitions(Reach{Dir: dir}), "\n")
	for _, want := range []string{
		filepath.Join(claude, "skills", "x", "SKILL.md") + " has hooks",
		filepath.Join(claude, "skills", "y", "SKILL.md") + " has hooks",
		filepath.Join(claude, "agents", "a.md") + " has hooks",
		filepath.Join(claude, "commands", "sub", "b.md") + " has hooks",
		filepath.Join(claude, "commands", ".hidden.md") + " has hooks",
		"omni couldn't read " + locked,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "b.md has hooks"); n != 1 {
		t.Errorf("read through the loop %d times:\n%s", n, got)
	}
}

// On a file system that ignores case, Claude Code opening SKILL.md finds skill.md.
func TestALowerCaseSkillFileIsReadWhereCaseIsIgnored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude", "skills", "x", "skill.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nhooks: {}\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "SKILL.md")); err != nil {
		t.Skip("this file system minds case, and Claude Code wouldn't read skill.md either")
	}
	if got := strings.Join(hookedDefinitions(Reach{Dir: dir}), "\n"); !strings.Contains(got, "has hooks") {
		t.Errorf("skill.md wasn't read: %q", got)
	}
}

// The rest of Claude Code's flags that load what runs outside its sandbox are said.
func TestClaudesOtherLoadingFlagsAreSaid(t *testing.T) {
	for _, args := range [][]string{
		{"--plugin-dir-no-mcp", "/w/p"},
		{"--plugin-url=https://example.invalid/p.zip"},
		{"--agents", `{"x":{"description":"d","prompt":"p"}}`},
	} {
		name := strings.SplitN(args[0], "=", 2)[0]
		l, _ := claudeLimits(t, Reach{Args: args, Deny: []string{"/h/.omni/run"}})
		if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], "your "+name+" ") {
			t.Errorf("%q: reachable %q", args, l.Reachable)
		}
	}
}

// A folder whose path holds a pattern's characters may not be matched by the
// denies omni writes for it, so the launch says so.
func TestAFolderClaudeReadsAsAPatternIsSaid(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "w[1]")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	l, _ := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], dir+" has one of") {
		t.Errorf("reachable %q", l.Reachable)
	}
}

// Past maxDefinitions in one .claude, the rest go unread, and the launch says so
// rather than passing them as having no hooks.
func TestHittingTheDefinitionsCapIsSaid(t *testing.T) {
	dir := t.TempDir()
	agents := filepath.Join(dir, ".claude", "agents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(n int) {
		for i := range n {
			if err := os.WriteFile(filepath.Join(agents, fmt.Sprintf("a%05d.md", i)), []byte("---\nname: x\n---\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(maxDefinitions)
	if l, _ := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}}); len(l.Reachable) != 0 {
		t.Errorf("at the cap: reachable %q", l.Reachable)
	}
	write(maxDefinitions + 1)
	l, _ := claudeLimits(t, Reach{Dir: dir, Deny: []string{"/h/.omni/run"}})
	if len(l.Reachable) != 1 || !strings.Contains(l.Reachable[0], fmt.Sprintf("more than %d skills, agents and commands", maxDefinitions)) {
		t.Errorf("past the cap: reachable %q", l.Reachable)
	}
}
