package profile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Codex's sandbox modes, as its --sandbox and sandbox_mode name them.
const (
	codexReadOnly  = "read-only"
	codexWorkspace = "workspace-write"
	codexFull      = "danger-full-access"
)

// codexSandbox is the sandbox a Codex launch would run under without omni, read from
// its arguments and config the way codex-cli 0.163 reads them. Measured there, with a
// fake CODEX_HOME and a local stand-in for the model:
//
//   - --dangerously-bypass-approvals-and-sandbox turns the sandbox off, whatever else
//     is set, and so does --sandbox danger-full-access.
//   - --sandbox replaces a permission profile, even one set with -c on the same launch.
//   - --approve-for-me means workspace-write, over -c sandbox_mode and the config.
//   - default_permissions, the person's own profile, wins over sandbox_mode wherever
//     either is set. Its network is its own, and sandbox_workspace_write's isn't read.
//   - Otherwise -c sandbox_mode, then sandbox_mode in config.toml and the --profile
//     file over it.
//   - Otherwise a trust_level for the folder Codex starts in or its repository, trusted
//     or untrusted, means workspace-write.
//   - Otherwise Codex asks whether to trust the folder. omni can't know the answer, so
//     the mode is unknown and omni uses workspace-write, which both answers give.
//
// sandbox_workspace_write's network_access, writable_roots and the two /tmp exclusions
// apply to workspace-write alone.
type codexSandbox struct {
	// mode is one of the three above, or "" when nothing said. With extends set it's
	// the profile's, which may not be any of them.
	mode string
	// extends is the person's own default_permissions, which omni's profile builds on.
	extends string
	// bypass is a typed --dangerously-bypass-approvals-and-sandbox or --yolo.
	bypass bool
	// sandboxFlag is a typed --sandbox, which Codex lets replace any profile.
	sandboxFlag bool
	// typedProfile is a typed -c default_permissions, which comes after omni's and so
	// replaces it.
	typedProfile bool
	// fromConfig says the mode came from a config file rather than an argument.
	fromConfig bool
	// workspace is sandbox_workspace_write, merged from every layer.
	workspace codexWorkspaceWrite
	// unreadable is set when a config file is there but isn't TOML omni can read.
	// Codex refuses to start on one it can't parse, so nothing else here is known.
	unreadable bool
}

type codexWorkspaceWrite struct {
	NetworkAccess   *bool    `toml:"network_access"`
	WritableRoots   []string `toml:"writable_roots"`
	ExcludeTmpdir   *bool    `toml:"exclude_tmpdir_env_var"`
	ExcludeSlashTmp *bool    `toml:"exclude_slash_tmp"`
}

// codexLayer is what omni reads from one config file or one typed -c. Later layers
// win, key by key.
type codexLayer struct {
	SandboxMode        *string                 `toml:"sandbox_mode"`
	DefaultPermissions *string                 `toml:"default_permissions"`
	Workspace          codexWorkspaceWrite     `toml:"sandbox_workspace_write"`
	Projects           map[string]codexProject `toml:"projects"`
}

// codexProject is one of config.toml's [projects."<path>"] tables.
type codexProject struct {
	TrustLevel string `toml:"trust_level"`
}

func (l *codexLayer) over(top codexLayer) {
	if top.SandboxMode != nil {
		l.SandboxMode = top.SandboxMode
	}
	if top.DefaultPermissions != nil {
		l.DefaultPermissions = top.DefaultPermissions
	}
	w := top.Workspace
	if w.NetworkAccess != nil {
		l.Workspace.NetworkAccess = w.NetworkAccess
	}
	if w.WritableRoots != nil {
		l.Workspace.WritableRoots = w.WritableRoots
	}
	if w.ExcludeTmpdir != nil {
		l.Workspace.ExcludeTmpdir = w.ExcludeTmpdir
	}
	if w.ExcludeSlashTmp != nil {
		l.Workspace.ExcludeSlashTmp = w.ExcludeSlashTmp
	}
	for k, v := range top.Projects {
		if l.Projects == nil {
			l.Projects = map[string]codexProject{}
		}
		l.Projects[k] = v
	}
}

// typedCodexSetting reads one -c key=value as Codex does: the value is TOML, or a
// plain string when it isn't. A key it doesn't know is no error.
func typedCodexSetting(kv string) (codexLayer, bool) {
	var l codexLayer
	k, v, ok := strings.Cut(kv, "=")
	k, v = strings.TrimSpace(k), strings.TrimSpace(v)
	if !ok || k == "" {
		return l, false
	}
	if _, err := toml.Decode(k+" = "+v, &l); err == nil {
		return l, true
	}
	quoted, _ := json.Marshal(v)
	if _, err := toml.Decode(k+" = "+string(quoted), &l); err == nil {
		return l, true
	}
	return codexLayer{}, false
}

// readCodexSandbox works out the sandbox r's launch would run under.
func readCodexSandbox(r Reach) codexSandbox {
	var s codexSandbox
	var typed codexLayer
	var typedMode, flagMode, profile string
	approveForMe := false
	for i := 0; i < len(r.Args); i++ {
		arg := r.Args[i]
		value := func(long, short string) (string, bool) {
			switch {
			case arg == long || (short != "" && arg == short):
				if i+1 < len(r.Args) {
					i++
					return r.Args[i], true
				}
			case strings.HasPrefix(arg, long+"="):
				return arg[len(long)+1:], true
			case short != "" && len(arg) > 2 && strings.HasPrefix(arg, short) && !strings.HasPrefix(arg, "--"):
				return strings.TrimPrefix(arg[2:], "="), true
			}
			return "", false
		}
		switch arg {
		case "--dangerously-bypass-approvals-and-sandbox", "--yolo":
			s.bypass = true
			continue
		case "--approve-for-me", "--full-auto":
			// --full-auto is gone from 0.163, and meant workspace-write before it.
			approveForMe = true
			continue
		}
		if v, ok := value("--sandbox", "-s"); ok {
			flagMode = v
		} else if v, ok := value("--config", "-c"); ok {
			if l, ok := typedCodexSetting(v); ok {
				if l.DefaultPermissions != nil {
					s.typedProfile = true
				}
				if l.SandboxMode != nil {
					typedMode = *l.SandboxMode
				}
				typed.over(l)
			}
		} else if v, ok := value("--profile", "-p"); ok {
			profile = v
		}
	}

	merged, err := readCodexConfig(CodexHome(r.Env), profile)
	if err != nil {
		s.unreadable = true
	}
	merged.over(typed)
	s.workspace = merged.Workspace

	switch {
	case s.bypass:
		s.mode = codexFull
	case flagMode != "":
		s.mode, s.sandboxFlag = flagMode, true
	case approveForMe:
		s.mode = codexWorkspace
	case merged.DefaultPermissions != nil && *merged.DefaultPermissions != "":
		s.extends = *merged.DefaultPermissions
		s.fromConfig = !s.typedProfile
		switch s.extends {
		case ":read-only":
			s.mode = codexReadOnly
		case ":workspace":
			s.mode = codexWorkspace
		case ":danger-full-access":
			s.mode = codexFull
		}
	case typedMode != "":
		s.mode = typedMode
	case merged.SandboxMode != nil && *merged.SandboxMode != "":
		s.mode, s.fromConfig = *merged.SandboxMode, true
	case codexTrusted(merged, r.Dir):
		s.mode, s.fromConfig = codexWorkspace, true
	}
	return s
}

// readCodexConfig reads config.toml under home, with the --profile file over it.
// Codex 0.163's --profile layers <name>.config.toml over config.toml.
func readCodexConfig(home, profile string) (codexLayer, error) {
	var merged codexLayer
	if home == "" {
		return merged, nil
	}
	files := []string{filepath.Join(home, "config.toml")}
	if profile != "" {
		files = append(files, filepath.Join(home, profile+".config.toml"))
	}
	for _, file := range files {
		var l codexLayer
		if _, err := toml.DecodeFile(file, &l); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return codexLayer{}, err
		}
		merged.over(l)
	}
	return merged, nil
}

// codexTrusted says whether the config records a trust decision for dir, its
// repository or, for a linked worktree, the repository it belongs to. Codex 0.163
// gives workspace-write for either answer.
func codexTrusted(l codexLayer, dir string) bool {
	if dir == "" || len(l.Projects) == 0 {
		return false
	}
	want := map[string]bool{}
	for _, d := range codexProjectRoots(dir) {
		want[filepath.Clean(d)] = true
		if real, err := filepath.EvalSymlinks(d); err == nil {
			want[real] = true
		}
	}
	for key, p := range l.Projects {
		if p.TrustLevel != "trusted" && p.TrustLevel != "untrusted" {
			continue
		}
		if want[filepath.Clean(key)] {
			return true
		}
		if real, err := filepath.EvalSymlinks(key); err == nil && want[real] {
			return true
		}
	}
	return false
}

// codexProjectRoots are the folders Codex looks a project's trust up by: where it
// starts, the repository holding it, and the main repository of a linked worktree.
func codexProjectRoots(dir string) []string {
	roots := []string{dir}
	for d := dir; ; {
		dotgit := filepath.Join(d, ".git")
		if info, err := os.Lstat(dotgit); err == nil {
			if d != dir {
				roots = append(roots, d)
			}
			if !info.IsDir() {
				if main := mainRepository(dotgit); main != "" {
					roots = append(roots, main)
				}
			}
			return roots
		}
		parent := filepath.Dir(d)
		if parent == d {
			return roots
		}
		d = parent
	}
}

// mainRepository is the repository a linked worktree's .git file points into, or "".
func mainRepository(dotgit string) string {
	data, err := os.ReadFile(dotgit)
	if err != nil {
		return ""
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return ""
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(filepath.Dir(dotgit), gitdir)
	}
	common, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return ""
	}
	dir := strings.TrimSpace(string(common))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(gitdir, dir)
	}
	dir = filepath.Clean(dir)
	if filepath.Base(dir) != ".git" {
		return ""
	}
	return filepath.Dir(dir)
}

// codexProfileName is the permission profile omni defines for one launch. It must not
// be the person's own, which it extends.
func codexProfileName(extends string) string {
	name := "omni_launch"
	for name == extends {
		name += "_"
	}
	return name
}

// codexDenyArgs are the -c settings that give Codex a permission profile denying
// deny, built from the sandbox s describes, and anything that profile would otherwise
// drop, as --add-dir. extra says, for the person, what omni chose, or "" when omni
// only carried their own setting; why is set instead when no profile can be given.
func codexDenyArgs(s codexSandbox, deny []string) (args []string, extra, why string) {
	switch {
	case len(deny) == 0:
		return nil, "", ""
	case s.unreadable:
		return nil, "", "omni couldn't read Codex's config, so it can't build a permission profile from it"
	case s.bypass, s.mode == codexFull && !s.fromConfig:
		return nil, "", "Codex was started with its sandbox off"
	case s.mode == codexFull:
		return nil, "", "Codex's config turns its sandbox off"
	case s.typedProfile:
		return nil, "", "your -c default_permissions replaces the permission profile omni gives Codex"
	}
	base := s.extends
	fsys := map[string]string{}
	var net string
	if base == "" {
		switch s.mode {
		case codexReadOnly:
			base = ":read-only"
		case codexWorkspace:
			base = ":workspace"
		case "":
			base = ":workspace"
			extra = "omni couldn't tell which sandbox mode Codex would use here, so it starts Codex in workspace-write. " +
				"Set sandbox_mode in Codex's config, or pass -c sandbox_mode=…, to choose"
		default:
			return nil, "", "omni doesn't know Codex's sandbox mode " + s.mode
		}
		if base == ":workspace" {
			w := s.workspace
			if w.NetworkAccess != nil && *w.NetworkAccess {
				net = ",network={enabled=true}"
			}
			if w.ExcludeSlashTmp != nil && *w.ExcludeSlashTmp {
				fsys[":slash_tmp"] = "read"
			}
			if w.ExcludeTmpdir != nil && *w.ExcludeTmpdir {
				fsys[":tmpdir"] = "read"
			}
			// The profile drops these, and --add-dir keeps them writable under it.
			for _, root := range w.WritableRoots {
				if root != "" {
					args = append(args, "--add-dir="+root)
				}
			}
		}
	}
	for _, d := range deny {
		fsys[d] = "none"
	}
	entries := make([]string, 0, len(fsys))
	for _, k := range slices.Sorted(maps.Keys(fsys)) {
		key, _ := json.Marshal(k)
		entries = append(entries, string(key)+`="`+fsys[k]+`"`)
	}
	ext, _ := json.Marshal(base)
	name := codexProfileName(s.extends)
	profile := "permissions." + name + "={extends=" + string(ext) + ",filesystem={" + strings.Join(entries, ",") + "}" + net + "}"
	args = append([]string{"-c", `default_permissions="` + name + `"`, "-c", profile}, args...)
	if s.sandboxFlag {
		why = "Codex lets a typed --sandbox replace the permission profile that keeps its commands out of " +
			"omni's run directory. Pass -c sandbox_mode=… instead to keep both"
	}
	return args, extra, why
}
