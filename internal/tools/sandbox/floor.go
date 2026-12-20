package sandbox

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/tools/gitconfig"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// mustRel is path relative to base, or path itself when it isn't under base.
func mustRel(base, path string) string {
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return path
	}
	return rel
}

// The floor is what a session never gets, whatever its folders or grants say.
// It comes in two strengths. Hidden paths are never opened: they hold secrets,
// or omni's own state and the socket a command could approve itself through.
// Locked paths can be read but not changed: they are what another program runs
// or obeys later, outside any sandbox.

// hiddenInHome is relative to the user's home.
var hiddenInHome = []string{
	// omni's default home, whatever home this session's daemon uses: a second daemon's
	// socket would answer a command as well as this one's.
	".omni",

	".ssh",
	".gnupg",
	".aws",
	".azure",
	".kube",
	".docker",
	".netrc",
	".npmrc",
	".pypirc",
	".git-credentials",
	".password-store",
	".claude",
	".claude.json",
	".codex",
	".config/gcloud",
	".config/gh",
	".cargo/credentials.toml",
	"Library/Keychains",
	"Library/Cookies",

	// Package registries.
	".yarnrc",
	".yarnrc.yml",
	".config/configstore",
	".m2/settings.xml",
	".gradle/gradle.properties",
	".cargo/credentials",
	".bundle/config",
	".gem/credentials",
	".composer/auth.json",
	".config/composer/auth.json",
	".nuget",

	// Cloud and infrastructure tools.
	".terraform.d/credentials.tfrc.json",
	".terraformrc",
	".vault-token",
	".config/doctl",
	".config/heroku",
	".fly",
	".config/flyctl",
	".vercel",
	".config/netlify",
	".wrangler",
	".config/.wrangler",
	".supabase",
	".config/stripe",
	".boto",
	".s3cfg",
	".config/op",
	".op",
	".config/sops",
	".age",

	// Database passwords, and histories, which hold whatever was typed.
	".pgpass",
	".my.cnf",
	".psql_history",
	".mysql_history",
	".bash_history",
	".zsh_history",
	".python_history",
	".node_repl_history",
	".lesshst",

	// Other agents' keys. aider's other files are per project.
	".cursor",
	".gemini",
	".config/github-copilot",
	".copilot",
	".aider",
	".aider.conf.yml",
	".aider.oauth-keys.env",
	".openai",
	".config/opencode",

	// An automation tool's default browser profile, which holds sign-ins.
	// chrome-devtools-mcp keeps one per channel under this directory, on both
	// platforms, since it uses ~/.cache.
	".cache/chrome-devtools-mcp",

	// A container runtime's socket is root on the machine.
	".orbstack",
	".colima",
	".lima",

	// More keys and tokens no build reads, for a home granted to read.
	".config/git/credentials",
	".okta",
	".tsh",
	".config/rclone",
	".cache/huggingface/token",
	".huggingface/token",
	".config/hub",
	".config/glab-cli",
	".oci",
	".bluemix",
	".config/containers/auth.json",
	".databrickscfg",
	".snowflake",
	".dbt/profiles.yml",
	".pulumi/credentials.json",
	".sentryclirc",
	".config/ngrok",
	".ngrok2",
	".kaggle",
	".wakatime.cfg",
	".config/hcloud",
	".config/linode-cli",
	".config/scaleway",
}

// systemSecret says path is one of this platform's hiddenSystem.
func systemSecret(path string) bool {
	return slices.Contains(hiddenSystem[runtime.GOOS], path)
}

// homeOnly are names hiddenInHome hides that mean a secret only in the home. A
// repository's own .dbt, .oci or .snowflake is its work, and checkpoints keep it as
// they keep any other file. The home's copy stays out of a checkpoint by its path,
// through Held, and a folder holding the home is never given to write anyway.
var homeOnly = []string{
	".okta", ".tsh", ".huggingface/token", ".oci", ".bluemix", ".databrickscfg", ".snowflake",
	".dbt/profiles.yml", ".sentryclirc", ".ngrok2", ".kaggle", ".wakatime.cfg",
}

// hiddenInHomeOn is what only one platform keeps in the home: browser profiles,
// keyrings, and the same tools as above where they put things elsewhere.
var hiddenInHomeOn = map[string][]string{
	"darwin": {
		// The Trash: what omni and the person deleted, which the daemon moves there
		// and only the daemon and the person may change. See internal/trash.
		".Trash",
		"Library/Application Support/Google/Chrome",
		"Library/Application Support/Chromium",
		"Library/Application Support/Firefox",
		"Library/Application Support/Arc",
		"Library/Application Support/BraveSoftware",
		"Library/Application Support/Microsoft Edge",
		"Library/Application Support/Vivaldi",
		"Library/Application Support/com.operasoftware.Opera",
		"Library/Safari",
		"Library/Application Support/doctl",
		"Library/Application Support/com.vercel.cli",
		"Library/Application Support/sops",
		"Library/Preferences/.wrangler",
		"Library/Preferences/netlify",
	},
	"linux": {
		// The Trash, as above. XDG_DATA_HOME can move it: floorFor adds that one.
		".local/share/Trash",
		".mozilla",
		".config/google-chrome",
		".config/chromium",
		".config/microsoft-edge",
		".config/vivaldi",
		".config/opera",
		".config/BraveSoftware",
		".local/share/keyrings",
		".local/share/com.vercel.cli",
	},
}

// hiddenSystem is what the system folders a command reads hold of secrets. On
// Linux it matters for a command running as root, which is the usual case in a
// container: keys, VPN and network passwords, and the credentials of services. On
// macOS it is the data of Homebrew's databases and the settings of the person's
// Homebrew services, which would otherwise be readable as part of /opt, where an
// Intel Mac keeps them too, and the device-management, network and VPN
// files in /Library, which anyone can read. The rest of Homebrew's etc stays open:
// openssl, CA certificates and git's own config are read by builds.
var hiddenSystem = map[string][]string{
	"linux": {
		"/etc/shadow", "/etc/gshadow", "/etc/sudoers", "/etc/ssh",
		"/etc/shadow-", "/etc/gshadow-", "/etc/sudoers.d", "/etc/security/opasswd",
		"/etc/ssl/private", "/etc/pki/tls/private", "/etc/letsencrypt",
		"/etc/kubernetes", "/etc/rancher",
		"/etc/NetworkManager/system-connections", "/etc/netplan",
		"/etc/wireguard", "/etc/openvpn", "/etc/ipsec.secrets", "/etc/ipsec.d/private",
		"/etc/krb5.keytab", "/etc/mysql/debian.cnf",
		"/etc/credstore", "/etc/credstore.encrypted",
		"/etc/apt/auth.conf", "/etc/apt/auth.conf.d",
	},
	"darwin": slices.Concat(
		[]string{"/opt/homebrew/var", "/usr/local/var"},
		homebrewServices("/opt/homebrew/etc"),
		homebrewServices("/usr/local/etc"),
		[]string{
			"/Library/Managed Preferences",
			"/Library/Preferences/SystemConfiguration",
			"/Library/Preferences/com.apple.networkextension.plist",
			"/Library/Preferences/com.apple.networkextension.control.plist",
			"/Library/Preferences/com.apple.networkextension.necp.plist",
		},
	),
}

// unreadableRoots are the system folders where whatever an ordinary user can't
// read is hidden as well, on top of the names in hiddenSystem. A command run as
// root, as a container runs them, could otherwise read every root-only file there,
// named or not. A user who isn't root gains nothing from the rule but loses
// nothing either: Unix permissions already kept those files from it.
var unreadableRoots = map[string][]string{"linux": {"/etc"}}

// unreadableBudget bounds the walk of each unreadable root. A real /etc has a few
// thousand entries. Past the budget, what the walk hasn't reached is hidden whole,
// so that padding /etc can't push a secret out of reach of the rule.
const unreadableBudget = 20000

// publicInEtc is what the rule leaves open in an unreadable root even when it has
// lost its read bit for others, as an image built with a strict umask leaves it:
// none of it is secret, and without it names don't resolve, TLS can't check a
// certificate and programs don't load. git's system config isn't here: it can hold
// a credential helper's settings or an http.extraHeader, so it is hidden like any
// other file others can't read. A folder here is still walked, and what in
// it others can't read is hidden: a key kept beside the certificates stays a key.
var publicInEtc = []string{
	"resolv.conf", "hosts", "hostname", "nsswitch.conf", "host.conf", "gai.conf",
	"passwd", "group", "services", "protocols", "localtime", "timezone",
	"ld.so.cache", "ld.so.conf", "ld.so.conf.d", "mime.types",
	"ssl", "ssl/certs", "ssl/openssl.cnf", "ca-certificates", "ca-certificates.conf",
	"pki", "pki/tls", "pki/tls/certs", "pki/ca-trust", "alternatives",
}

// unreadableUnder lists what under root an ordinary user can't read: each regular
// file without the read bit for others, and each folder without the search bit
// for others, which is hidden whole. A folder others can search is walked,
// whether or not they can list it, because a name in it can still be opened. Links
// aren't followed: one leads to somewhere either hidden or readable in its own
// right. What hidden says is hidden already is neither listed nor walked: a mask
// inside a mask has no place to go. The walk is breadth first and stops after
// budget entries, and then the folders it hasn't walked yet are listed too. What
// is in publicInEtc is walked before the rest, so that padding the root can't push
// the certificates TLS needs past the budget and hide them whole. A
// folder that can't be listed for any reason but permission is an error, so that
// a command doesn't run with what is in it unhidden.
func unreadableUnder(root string, budget int, hidden func(string) bool) ([]string, error) {
	var found []string
	public := func(path string) bool {
		return slices.Contains(publicInEtc, mustRel(root, path))
	}
	underPublic := func(path string) bool {
		rel := mustRel(root, path)
		for _, p := range publicInEtc {
			if rel == p || strings.HasPrefix(rel, p+"/") {
				return true
			}
		}
		return false
	}
	first, queue := []string{}, []string{root}
	for len(first) > 0 || len(queue) > 0 {
		var dir string
		if len(first) > 0 {
			dir, first = first[0], first[1:]
		} else {
			dir, queue = queue[0], queue[1:]
		}
		if budget <= 0 {
			if !public(dir) {
				found = append(found, dir)
			}
			continue
		}
		entries, err := os.ReadDir(dir)
		switch {
		case errors.Is(err, fs.ErrPermission), dir == root && errors.Is(err, fs.ErrNotExist):
			// Only root can list it, and the daemon isn't root, so neither is the
			// command: the names in it keep their own permissions.
			continue
		case err != nil:
			return nil, fmt.Errorf("sandbox: can't look through %s for what to hide, so the command didn't run: %w", dir, err)
		}
		if len(entries) > budget {
			if !public(dir) {
				found = append(found, dir)
			}
			budget = 0
			continue
		}
		for _, e := range entries {
			budget--
			path := filepath.Join(dir, e.Name())
			if (!e.IsDir() && !e.Type().IsRegular()) || hidden(path) {
				continue
			}
			info, err := e.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("sandbox: can't look at %s for what to hide, so the command didn't run: %w", path, err)
			}
			mode := info.Mode().Perm()
			switch {
			case e.IsDir() && (mode&0o001 != 0 || public(path)):
				if underPublic(path) {
					first = append(first, path)
				} else {
					queue = append(queue, path)
				}
			case public(path):
			case e.IsDir() && mode&0o001 == 0, mode&0o004 == 0:
				found = append(found, path)
			}
		}
	}
	return found, nil
}

// homebrewServices names what in a Homebrew etc holds a service's passwords, keys
// or tokens. PHP's folder isn't one: PHP reads php.ini and its extensions' settings
// from there to run at all, and keeps no secret of its own.
func homebrewServices(etc string) []string {
	var paths []string
	for _, name := range []string{
		"my.cnf", "odbc.ini", "wgetrc", "npmrc",
		"redis.conf", "redis-sentinel.conf",
		"pgbouncer.ini", "userlist.txt",
		"nginx", "httpd", "unbound", "openldap", "mosquitto", "rabbitmq",
	} {
		paths = append(paths, filepath.Join(etc, name))
	}
	return paths
}

// lockedInHome is relative to the user's home, and matters once a session has
// a folder that covers it.
var lockedInHome = []lockedName{
	{".bashrc", false},
	{".bash_profile", false},
	{".bash_login", false},
	{".profile", false},
	{".zshrc", false},
	{".zshenv", false},
	{".zprofile", false},
	{".zlogin", false},
	{".bash_logout", false},
	{".zlogout", false},
	{".inputrc", false},
	{".tmux.conf", false},
	{".vimrc", false},
	{".vim", true},
	{".gitconfig", false},
	{".config/git", true},
	{".config/fish", true},
	{".config/nvim", true},
	// direnv's list of folders it trusts unasked, which would turn off its asking.
	{".config/direnv", true},
	{".cargo/config", false},
	{".cargo/config.toml", false},
	{".gradle/init.d", true},
	{".local/bin", true},
	{".cargo/bin", true},
	{"go/bin", true},
	{"bin", true},
	{".ssh/rc", false},
	{"Library/LaunchAgents", true},

	// What a startup file above sources as the shell starts: a change runs in every
	// shell the person opens. The folders installs write to, a version manager's
	// shims, ~/.bun/bin or ~/.volta/bin, stay open, so that an install a person
	// approves works: what is in them runs only when it is called, and only a
	// command given full access, or a session given the folder, can write there.
	{".zshrc.local", false},
	{".bashrc.local", false},
	{".zshrc.d", true},
	{".bashrc.d", true},
	{".oh-my-zsh", true},
	{".nvm/nvm.sh", false},
	{".nvm/bash_completion", false},
	{".cargo/env", false},
	{".cargo/env.fish", false},
	{".asdf/asdf.sh", false},
	{".sdkman/bin/sdkman-init.sh", false},
	{".deno/env", false},
	{".ghcup/env", false},
}

// lockedInHomeOn is the same for what one platform's desktop starts by itself.
var lockedInHomeOn = map[string][]lockedName{
	"darwin": {{"Library/Preferences/com.apple.Terminal.plist", false}},
	"linux":  {{".config/autostart", true}, {".config/systemd/user", true}, {".config/environment.d", true}},
}

// lockedInFolder is relative to each read-write folder. Each is protected even
// if it doesn't exist yet, because creating one is as good as editing it. These
// are what something obeys as soon as the folder is opened. What only runs when
// someone asks stays open, because a session has work to do there:
// .devcontainer needs a rebuild, launch configurations need a start, and .envrc
// and mise's files need the user to trust them, which any change to .envrc undoes.
// .mcp.json, .omni.conf, opencode.json and .gemini/settings.json are files, but
// only a directory can stand in for them: git add would commit an empty file, and
// creating any is too good to leave open as noStandIn does. Of .gemini only the
// settings file, which names programs Gemini CLI runs, is locked.
//
// AGENTS.md and CLAUDE.md aren't here: a session keeps them up to date, and the
// taint gate is what stands between outside content and them.
//
// internal/profile's claudeRiskyFiles and claudeRiskyDirs (claudesettings.go) are
// what a wrapped Claude Code is kept from in .claude: not all of it, as it keeps its
// plans there. A new directory of Claude Code's that runs code belongs in both.
var lockedInFolder = []lockedName{
	{".agents", true},
	{".aws", true},
	{".claude", true},
	{".codex", true},
	{".cursor", true},
	{".cursorrules", false},
	{".gemini/settings.json", true},
	{".idea", true},
	{".mcp.json", true},
	{".omni.conf", true},
	{".vscode", true},
	{".zed", true},
	{"opencode.json", true},
}

// noStandIn are locks that get no placeholder, so Linux mounts over them only once
// they exist, and takes back one a command makes: see sweep. git add would pick up
// an empty file and commit it. An empty directory doesn't have that problem, and
// repoLocks applies the same to repoLocked.
var noStandIn = []string{".cursorrules"}

// lockedName is a locked path, and whether what stands in for it is a directory.
type lockedName struct {
	name string
	dir  bool
}

// unlockedInFolder are holes in lockedInFolder: places a session's work may
// really live. Claude Code keeps worktrees here, and a session in one has to be
// able to write to it. internal/profile's claudeOwnPaths leaves it open for wrapped
// Claude Code the same way.
var unlockedInFolder = []string{".claude/worktrees"}

// gitLocked lists what makes git run a program or read its settings from
// elsewhere. The rest of .git stays writable, or git commit couldn't work.
var gitLocked = []string{"hooks", "config", "config.worktree", "commondir"}

// gitChildLocked is the same list for the linked worktrees and submodules in a
// repository's git directory.
var gitChildLocked = []string{"hooks", "config", "config.worktree", "commondir", "gitdir"}

// gitConfigNames are the names in those lists that a git_write_grant opens: what
// git config, git remote add and git init over a repository write. commondir and
// gitdir stay locked, because they choose which git directory, and so which hooks,
// git obeys.
var gitConfigNames = []string{"config", "config.worktree"}

// withoutConfig is a list of locked git names as a git_write_grant leaves it.
func withoutConfig(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(gitConfigNames, n) })
}

// repoLocked lists what a hook manager runs on a commit, from the top of a
// repository: the same threat as .git/hooks. .husky comes first and is the only
// directory, and what a hook goes on to call, a Makefile say, has to stay open.
var repoLocked = []string{
	".husky",
	".pre-commit-config.yaml",
	"lefthook.yml", "lefthook.yaml", "lefthook.toml", "lefthook.json",
	".lefthook.yml", ".lefthook.yaml", ".lefthook.toml", ".lefthook.json",
}

// gitDirPattern and gitChildPattern match what those two lists name in a git
// directory, and .git itself, and repoPattern what repoLocked names.
// gitWorktreePattern is the part of gitChildPattern a linked worktree's removal
// has to get through. Lowercase, since macOS folds case: gitLockedPath and
// foldCase both allow for that.
var (
	gitDirPattern      = gitDirPatternOf(gitLocked)
	gitChildPattern    = gitChildPatternOf(gitChildLocked)
	gitWorktreePattern = `/\.git/worktrees/[^/]+/(` + anyOf(gitChildLocked) + `)($|/)`
	repoPattern        = `/(` + anyOf(repoLocked) + `)($|/)`

	// The same two under a git_write_grant.
	gitDirConfigOpen   = gitDirPatternOf(withoutConfig(gitLocked))
	gitChildConfigOpen = gitChildPatternOf(withoutConfig(gitChildLocked))
)

func gitDirPatternOf(names []string) string { return `/\.git($|/(` + anyOf(names) + `)($|/))` }

func gitChildPatternOf(names []string) string {
	return `/\.git/(worktrees|modules)/([^/]+/)+(` + anyOf(names) + `)($|/)`
}

// gitLockedPath is what CheckWrite refuses without looking for a repository, and
// gitLockedPathConfigOpen what it refuses under a git_write_grant.
var (
	gitLockedPath           = regexp.MustCompile("(?i)" + gitDirPattern + "|" + gitChildPattern + "|" + repoPattern)
	gitLockedPathConfigOpen = regexp.MustCompile("(?i)" + gitDirConfigOpen + "|" + gitChildConfigOpen + "|" + repoPattern)
)

func anyOf(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	return strings.Join(quoted, "|")
}

// repoScanDirs bounds the walk for repositories, which runs before every command.
// See the package comment for what lies past it.
const repoScanDirs = 20000

// maxGitFile bounds what is read of a repository's own files. A command can have
// put anything at those paths, and the reader is the daemon.
const maxGitFile = 1 << 20

// homeLocks is every lock in the home on this platform.
func homeLocks() []lockedName {
	return slices.Concat(lockedInHome, lockedInHomeOn[runtime.GOOS])
}

// floorFor returns the floor for a session, as canonical paths.
func floorFor(home, omniHome string) (hidden []string, locked []lockedName) {
	for _, p := range slices.Concat(hiddenInHome, hiddenInHomeOn[runtime.GOOS]) {
		hidden = appendBoth(hidden, filepath.Join(home, p))
	}
	hidden = appendBoth(hidden, omniHome)
	// Wherever the daemon puts deleted files, if XDG_DATA_HOME moved it.
	if bin := trash.Dir(home); !slices.Contains(hiddenInHomeOn[runtime.GOOS], mustRel(home, bin)) {
		hidden = appendBoth(hidden, bin)
	}
	for _, p := range hiddenSystem[runtime.GOOS] {
		hidden = appendBoth(hidden, p)
	}
	for _, l := range homeLocks() {
		for _, path := range appendBoth(nil, filepath.Join(home, l.name)) {
			locked = append(locked, lockedName{path, l.dir})
		}
	}
	return hidden, locked
}

// folderLocks returns the names locked in every read-write folder.
func folderLocks(folder string) []lockedName {
	var locks []lockedName
	for _, n := range lockedInFolder {
		locks = append(locks, lockedName{filepath.Join(folder, n.name), n.dir})
	}
	return locks
}

// gitLocks returns the paths locked in a git directory and in the linked
// worktrees and submodules beneath it, for a backend that has to name each one.
// configOpen leaves out what a git_write_grant opens.
func gitLocks(gitDirs, children []string, configOpen bool) []lockedName {
	locked, childLocked := gitLocked, gitChildLocked
	if configOpen {
		locked, childLocked = withoutConfig(gitLocked), withoutConfig(gitChildLocked)
	}
	var locks []lockedName
	for _, git := range gitDirs {
		info, err := os.Lstat(git)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			// A pointer to the real git directory. Changing it changes which
			// hooks and config apply.
			locks = append(locks, lockedName{git, false})
			continue
		}
		for _, name := range locked {
			locks = append(locks, lockedName{filepath.Join(git, name), name == "hooks"})
		}
	}
	for _, child := range children {
		for _, name := range childLocked {
			if p := filepath.Join(child, name); name == "hooks" || exists(p) {
				locks = append(locks, lockedName{p, name == "hooks"})
			}
		}
	}
	return locks
}

// repoLocks returns what repoLocked names in each repository, and the directories
// hooks run from, for a backend that has to name each one. A file that isn't
// there is left out, for the reason noStandIn gives, and unplaced watches it.
func repoLocks(gitDirs, hooks []string) []lockedName {
	var locks []lockedName
	for _, git := range gitDirs {
		for i, name := range repoLocked {
			if p := filepath.Join(filepath.Dir(git), name); i == 0 || exists(p) {
				locks = append(locks, lockedName{p, i == 0})
			}
		}
	}
	for _, dir := range hooks {
		locks = append(locks, lockedName{dir, true})
	}
	return locks
}

// reposOf returns the top directory of each repository.
func reposOf(gitDirs []string) []string {
	roots := make([]string, len(gitDirs))
	for i, git := range gitDirs {
		roots[i] = filepath.Dir(git)
	}
	return roots
}

// hookDirs returns the directories git runs hooks from in these repositories and
// for the user as a whole, when core.hooksPath moves them. It reads each config
// and starts no git, because this happens before every command, so [include]
// and config.worktree aren't followed.
func hookDirs(gitDirs []string, home string) []string {
	global, set := hooksPathIn(readGitFile(filepath.Join(home, ".gitconfig")))
	if !set {
		global, _ = hooksPathIn(readGitFile(filepath.Join(home, ".config", "git", "config")))
	}
	var dirs []string
	if global != "" {
		if dir := hookDir(global, "", home); filepath.IsAbs(dir) {
			dirs = appendBoth(dirs, dir)
		}
	}
	for _, git := range gitDirs {
		value, set := hooksPathIn(readGitFile(configOf(git)))
		if !set {
			value = global
		}
		if value != "" {
			dirs = appendBoth(dirs, hookDir(value, filepath.Dir(git), home))
		}
	}
	return dirs
}

// includeFiles lists the files git reads through include.path and includeIf.*.path
// with these repositories' config and config.worktree, and with the person's own
// config, ~/.gitconfig, ~/.config/git/config and the system's: git obeys them as it
// does config, and a command could write one where config can't be written. Each is
// as git names it, joined but not resolved: see holdIncludes.
func includeFiles(gitDirs []string, home string) []string {
	configs := globalConfigs(home)
	for _, dir := range gitDirsOf(gitDirs) {
		configs = append(configs, filepath.Join(dir, "config.worktree"))
		if common := gitconfig.CommonDir(dir); common == dir {
			configs = append(configs, filepath.Join(dir, "config"))
		} else {
			configs = append(configs, filepath.Join(common, "config"))
		}
	}
	var files []string
	for _, config := range configs {
		files = append(files, gitconfig.Includes(config, home)...)
	}
	slices.Sort(files)
	return slices.Compact(files)
}

// globalConfigs are the config files git reads for everyone or for the person,
// where git looks by default. What GIT_CONFIG_GLOBAL, GIT_CONFIG_SYSTEM or
// XDG_CONFIG_HOME say in the person's own shell can't be known here.
func globalConfigs(home string) []string {
	configs := []string{"/etc/gitconfig", "/opt/homebrew/etc/gitconfig", "/usr/local/etc/gitconfig"}
	if home != "" {
		configs = append(configs, filepath.Join(home, ".gitconfig"), filepath.Join(home, ".config", "git", "config"))
	}
	return configs
}

// kernelWalk follows path a name at a time, the way the system does, links and ..
// after them included, and returns each name it went through as it found it, where
// it ends, and the first name that isn't there, after which nothing can be
// followed: then end is "", and rest are the names after it, still to be taken.
func kernelWalk(path string) (steps []string, end, missing string, rest []string) {
	dir, links := "/", 0
	queue := strings.Split(path, string(filepath.Separator))
	for len(queue) > 0 {
		part := queue[0]
		queue = queue[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		next := filepath.Join(dir, part)
		info, err := os.Lstat(next)
		if err != nil {
			return steps, "", next, queue
		}
		steps = append(steps, next)
		if info.Mode()&os.ModeSymlink == 0 {
			dir = next
			continue
		}
		if links++; links > maxNameLinks {
			return steps, "", next, nil
		}
		target, err := os.Readlink(next)
		if err != nil {
			return steps, "", next, nil
		}
		if filepath.IsAbs(target) {
			dir = "/"
		}
		queue = slices.Concat(strings.Split(target, string(filepath.Separator)), queue)
	}
	return steps, dir, "", nil
}

// sameFile says a and b are the same path, as this system folds case.
func sameFile(a, b string) bool {
	if a == b {
		return true
	}
	return runtime.GOOS == "darwin" && strings.EqualFold(a, b)
}

// hookDir resolves a value of core.hooksPath. git takes a relative one from the
// top of the working tree.
func hookDir(value, root, home string) string {
	switch {
	case value == "~" || strings.HasPrefix(value, "~/"):
		return filepath.Join(home, value[1:])
	case filepath.IsAbs(value):
		return filepath.Clean(value)
	}
	return filepath.Join(root, value)
}

// configOf returns the config that applies to a repository. A linked worktree or
// submodule has a file at .git that leads to its git directory, and a linked
// worktree shares the config of the repository it belongs to.
func configOf(git string) string {
	if info, err := os.Stat(git); err != nil || info.IsDir() {
		return filepath.Join(git, "config")
	}
	dir, ok := strings.CutPrefix(string(readGitFile(git)), "gitdir:")
	if !ok {
		return ""
	}
	dir = joinGit(filepath.Dir(git), dir)
	if common := readGitFile(filepath.Join(dir, "commondir")); len(common) > 0 {
		dir = joinGit(dir, string(common))
	}
	return filepath.Join(dir, "config")
}

func joinGit(base, path string) string {
	if path = strings.TrimSpace(path); filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}

// readGitFile reads a file a command may have replaced with a FIFO, which
// O_NONBLOCK keeps from hanging the session, or with anything else but a file. A
// file that can't be read counts as empty, and only the first of a huge one counts.
func readGitFile(path string) []byte {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(f, maxGitFile))
	return data
}

// hooksPathIn finds core.hooksPath in a git config. The last one set wins, and
// set means there was one, since an empty value turns off one from further out.
func hooksPathIn(config []byte) (value string, set bool) {
	text := strings.NewReplacer("\\\r\n", "", "\\\n", "").Replace(string(config))
	inCore := false
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				inCore = false
				continue
			}
			inCore = strings.EqualFold(strings.TrimSpace(line[1:end]), "core")
			line = strings.TrimSpace(line[end+1:])
		}
		key, raw, ok := strings.Cut(line, "=")
		if inCore && ok && strings.EqualFold(strings.TrimSpace(key), "hookspath") {
			value, set = configValue(raw), true
		}
	}
	return value, set
}

// configValue undoes git's quoting: quotes, backslashes, and a comment to the end
// of the line. Spaces at the end count only inside quotes.
func configValue(raw string) string {
	var out []byte
	quoted, keep := false, 0
	raw = strings.TrimSpace(raw)
scan:
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '"':
			quoted = !quoted
		case c == '\\' && i+1 < len(raw):
			i++
			out = append(out, unescape(raw[i]))
		case !quoted && (c == '#' || c == ';'):
			break scan
		default:
			out = append(out, c)
		}
		if quoted || (c != ' ' && c != '\t') {
			keep = len(out)
		}
	}
	return string(out[:keep])
}

func unescape(c byte) byte {
	switch c {
	case 'n':
		return '\n'
	case 't':
		return '\t'
	case 'b':
		return '\b'
	}
	return c
}

// gitDirsAround returns the .git of each repository holding path, for what has
// to be answered with no scan, or from outside the folder a scan starts in.
func gitDirsAround(path string) []string {
	var found []string
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if git := filepath.Join(dir, ".git"); exists(git) {
			found = append(found, git)
		}
		if dir == filepath.Dir(dir) {
			return found
		}
	}
}

// gitChildren returns the git directories of a repository's linked worktrees and
// submodules. A submodule's name can have slashes in it, and it can have
// submodules of its own.
func gitChildren(git string) []string {
	var children []string
	var modules func(dir string)
	modules = func(dir string) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			child := filepath.Join(dir, e.Name())
			switch {
			case !e.IsDir():
			case exists(filepath.Join(child, "HEAD")):
				children = append(children, child)
				modules(filepath.Join(child, "modules"))
			default:
				modules(child)
			}
		}
	}
	modules(filepath.Join(git, "modules"))
	worktrees, _ := os.ReadDir(filepath.Join(git, "worktrees"))
	for _, e := range worktrees {
		children = append(children, filepath.Join(git, "worktrees", e.Name()))
	}
	return children
}

// findGitDirs returns every .git at or below folder, wherever it is: under
// dot-directories, vendor and node_modules as much as anywhere, and in any
// spelling, since macOS folds case. The walk goes a level at a time, so a budget
// that runs out leaves the deepest directories, and it reads each level in
// parallel, because on macOS reading one directory at a time is what costs. A folder
// that is a .git, as a child in a worktree has, is the repository's all the same.
func findGitDirs(folder string, budget int) []string {
	found, _ := walkGitDirs(folder, budget)
	return found
}

// walkGitDirs is findGitDirs, and whether the walk got to the end before the budget did.
func walkGitDirs(folder string, budget int) (found []string, complete bool) {
	if strings.EqualFold(filepath.Base(folder), ".git") {
		return []string{folder}, true
	}
	level := []string{folder}
	for len(level) > 0 && budget > 0 {
		level = level[:min(len(level), budget)]
		budget -= len(level)
		reads := readLevel(level)
		level = nil
		for _, r := range reads {
			found = append(found, r.gits...)
			level = append(level, r.dirs...)
		}
	}
	return found, len(level) == 0
}

type dirRead struct{ gits, dirs []string }

func readLevel(dirs []string) []dirRead {
	reads := make([]dirRead, len(dirs))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(dirs)) {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(dirs) {
					return
				}
				entries, _ := os.ReadDir(dirs[i])
				for _, e := range entries {
					path := filepath.Join(dirs[i], e.Name())
					switch {
					case strings.EqualFold(e.Name(), ".git"):
						reads[i].gits = append(reads[i].gits, path)
					case e.IsDir():
						reads[i].dirs = append(reads[i].dirs, path)
					}
				}
			}
		})
	}
	wg.Wait()
	return reads
}

// parents returns the directories strictly between folder and path.
func parents(folder, path string) []string {
	var out []string
	for dir := filepath.Dir(path); dir != folder && within(folder, dir); dir = filepath.Dir(dir) {
		out = append(out, dir)
	}
	return out
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// within reports whether path is folder or below it.
func within(folder, path string) bool {
	if path == folder || folder == "/" {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

func withinAny(folders []string, path string) bool {
	for _, f := range folders {
		if within(f, path) {
			return true
		}
	}
	return false
}
