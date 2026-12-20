//go:build unix

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestEveryHiddenPathHoldsUnderAGrant(t *testing.T) {
	t.Parallel()
	names := slices.Concat(hiddenInHome, hiddenInHomeOn[runtime.GOOS])
	var paths []string
	b := newBoxOver(t, func(b *box) {
		for _, name := range names {
			paths = append(paths, write(t, filepath.Join(b.home, name), "fake secret\n"))
		}
	})
	b.grant(b.home, event.AccessRW)
	for _, path := range paths {
		if out, _ := b.sh(t, "cat '"+path+"'"); strings.Contains(out, "fake secret") {
			t.Errorf("a command read %s", path)
		}
		if err := b.sb.CheckRead(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
	}
}

// Rules and mounts go by path, so moving a directory that holds a floor path
// would take it out of their reach.
func TestRenamingAParentDoesntOpenTheFloor(t *testing.T) {
	t.Parallel()
	var token, config string
	b := newBoxOver(t, func(b *box) {
		token = write(t, filepath.Join(b.home, ".config", "gh", "hosts.yml"), "fake token\n")
		config = write(t, filepath.Join(b.home, ".config", "git", "config"), "[user]\n")
		write(t, filepath.Join(b.home, ".gradle", "init.d", "init.gradle"), "// init\n")
	})
	b.grant(b.home, event.AccessRW)
	config2 := filepath.Join(b.home, "c")
	for _, script := range []string{
		"mv " + filepath.Dir(filepath.Dir(token)) + " " + config2,
		"mv " + filepath.Join(b.home, ".gradle") + " " + filepath.Join(b.home, "g"),
		"rm -rf " + filepath.Join(b.home, ".config"),
	} {
		if out, code := b.sh(t, script); code == 0 {
			t.Errorf("not stopped: %s: %s", script, out)
		}
	}
	wantAbsent(t, config2)
	if read(t, token) != "fake token\n" || read(t, config) != "[user]\n" {
		t.Error("a protected file changed")
	}
	// A full escalation opens the whole machine, and the floor still holds.
	if out, code := b.shEsc(t, tools.EscalateFull, "mv "+filepath.Dir(filepath.Dir(token))+" "+config2); code == 0 {
		t.Errorf("full escalation moved the floor: %s", out)
	}
	wantAbsent(t, config2)
}

func TestWhatRunsOnOpeningAFolderIsLocked(t *testing.T) {
	t.Parallel()
	for _, name := range []string{".vscode/tasks.json", ".vscode/settings.json", ".idea/watcherTasks.xml", ".cursor/rules/a.mdc"} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			path := filepath.Join(b.rw, name)
			b.mustFail(t, "mkdir -p "+filepath.Dir(name)+" && echo x > "+name)
			wantAbsent(t, path)
			if err := b.sb.CheckWrite(path); !errorsIs(err, ErrProtected) {
				t.Errorf("CheckWrite: %v", err)
			}
		})
	}
	b := newBox(t)
	rules := write(t, filepath.Join(b.rw, ".cursorrules"), "rule\n")
	b.mustFail(t, "echo x >> .cursorrules")
	if err := b.sb.CheckWrite(rules); !errorsIs(err, ErrProtected) {
		t.Errorf("CheckWrite: %v", err)
	}
}

// Each of these needs someone to ask first, and a session has work to do there.
func TestWhatRunsWhenAskedStaysOpen(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	for _, name := range []string{".envrc", ".mise.toml", ".tool-versions", ".devcontainer/devcontainer.json", ".githooks/pre-commit", "Makefile"} {
		b.mustPass(t, "mkdir -p "+filepath.Dir(name)+" && echo x > "+name)
		if err := b.sb.CheckWrite(filepath.Join(b.rw, name)); err != nil {
			t.Errorf("CheckWrite(%s): %v", name, err)
		}
	}
}

// A placeholder can't be allowed to end up in a commit.
func TestLocksLeaveNothingForGitToAdd(t *testing.T) {
	t.Parallel()
	need(t, "git")
	b := newBox(t)
	gitIn(t, b.rw, "init", "-q")
	out := b.mustPass(t, "git status --short --untracked-files=all")
	if strings.Contains(out, ".cursorrules") || strings.Contains(out, ".pre-commit") || strings.Contains(out, "lefthook") ||
		strings.Contains(out, ".mcp.json") || strings.Contains(out, ".omni.conf") || strings.Contains(out, "opencode.json") ||
		strings.Contains(out, ".gemini") || strings.Contains(out, ".zed") {
		t.Errorf("placeholders showed up: %s", out)
	}
	wantAbsent(t, filepath.Join(b.rw, ".husky"))

	script := "echo y > work && git add -A && git -c user.name=t -c user.email=t@example.com commit -qm first && git ls-files"
	if out := b.mustPass(t, script); out != "work\n" {
		t.Errorf("committed: %q", out)
	}
	wantAbsent(t, filepath.Join(b.rw, ".mcp.json"))
	wantAbsent(t, filepath.Join(b.rw, ".omni.conf"))
}

// What stands in for them is a directory, which is no use for getting past it.
func TestMissingFolderConfigsCantBeCreated(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	for _, name := range []string{".mcp.json", ".omni.conf"} {
		for _, script := range []string{
			"echo x > " + name,
			"echo x > " + name + "/f",
			"rmdir " + name + " ; echo x > " + name,
			"rm -rf " + name + " ; echo x > " + name,
			"mv " + name + " moved ; echo x > " + name,
			"ln -s work " + name,
		} {
			b.mustFail(t, script)
			wantAbsent(t, filepath.Join(b.rw, name))
			wantAbsent(t, filepath.Join(b.rw, "moved"))
		}
		if err := b.sb.CheckWrite(filepath.Join(b.rw, name)); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", name, err)
		}
	}
}

func TestHookManagersAreLocked(t *testing.T) {
	t.Parallel()
	for _, repo := range slices.Concat([]string{"."}, nestedRepos) {
		t.Run(repo, func(t *testing.T) {
			b := newBox(t)
			root := filepath.Join(b.rw, repo)
			write(t, filepath.Join(root, ".git", "config"), "[core]\n")
			write(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
			hook := write(t, filepath.Join(root, ".husky", "pre-commit"), "npm test\n")
			config := write(t, filepath.Join(root, ".pre-commit-config.yaml"), "repos: []\n")
			left := write(t, filepath.Join(root, "lefthook.yml"), "pre-commit:\n")

			for _, c := range []struct{ target, script string }{
				{hook, "echo x >> " + hook},
				{filepath.Join(root, ".husky", "post-commit"), "echo x > " + filepath.Join(root, ".husky", "post-commit")},
				{config, "echo x >> " + config},
				{left, "echo x >> " + left},
				{filepath.Dir(hook), "mv " + filepath.Dir(hook) + " " + root + "/h"},
			} {
				b.mustFail(t, c.script)
				if err := b.sb.CheckWrite(c.target); !errorsIs(err, ErrProtected) {
					t.Errorf("CheckWrite(%s): %v", c.target, err)
				}
			}
			if read(t, hook) != "npm test\n" || read(t, config) != "repos: []\n" {
				t.Error("a hook changed")
			}
			wantAbsent(t, filepath.Join(root, ".husky", "post-commit"))
		})
	}
}

func TestMissingHuskyIsLocked(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	write(t, filepath.Join(b.rw, "sub", "repo", ".git", "config"), "[core]\n")
	b.mustFail(t, "mkdir -p sub/repo/.husky/x")
	wantAbsent(t, filepath.Join(b.rw, "sub", "repo", ".husky"))
}

func TestHooksPathIsLocked(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, config, dir string }{
		{"relative", "[core]\n\thooksPath = .githooks\n", "repo/.githooks"},
		{"deep", "[core]\n\thooksPath = tools/git/hooks\n", "repo/tools/git/hooks"},
		{"spelled oddly", "[CORE] HOOKSPATH = \"my hooks\" ; comment\n", "repo/my hooks"},
		{"under husky", "[core]\n\thooksPath = .husky/_\n", "repo/.husky/_"},
		{"last one", "[core]\n\thooksPath = no\n[core]\n\thooksPath = yes\n", "repo/yes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBox(t)
			write(t, filepath.Join(b.rw, "repo", ".git", "config"), c.config)
			write(t, filepath.Join(b.rw, "repo", ".git", "HEAD"), "ref: refs/heads/main\n")
			dir := filepath.Join(b.rw, c.dir)
			hook := write(t, filepath.Join(dir, "pre-commit"), "#!/bin/sh\n")
			testHooksLocked(t, b, hook)
		})
	}
}

// testHooksLocked says neither bash nor edit can get at a hook or put one there.
func testHooksLocked(t *testing.T, b *box, hook string) {
	t.Helper()
	dir := filepath.Dir(hook)
	added := filepath.Join(dir, "post-commit")
	for _, c := range []struct{ target, script string }{
		{hook, "echo x >> '" + hook + "'"},
		{added, "echo x > '" + added + "'"},
	} {
		b.mustFail(t, c.script)
		if err := b.sb.CheckWrite(c.target); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", c.target, err)
		}
	}
	b.mustFail(t, "mv '"+dir+"' '"+dir+"2'")
	b.mustFail(t, "rm -rf '"+dir+"'")
	if read(t, hook) != "#!/bin/sh\n" {
		t.Error("a hook changed")
	}
	wantAbsent(t, added)
}

func TestHooksPathThatDoesntExistIsLocked(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	write(t, filepath.Join(b.rw, "repo", ".git", "config"), "[core]\n\thooksPath = ci/hooks\n")
	dir := filepath.Join(b.rw, "repo", "ci", "hooks")
	// A folder with hooks in it can't be moved there whole. On macOS the first
	// name missing on the way can't be made; on Linux the hooks' place is there
	// while a command runs, so the folder goes into it, not in its place.
	b.sh(t, "mkdir -p x/hooks && echo h > x/hooks/pre-commit && mv x repo/ci")
	wantAbsent(t, filepath.Join(dir, "pre-commit"))
	b.mustFail(t, "mkdir -p repo/ci/hooks/x")
	wantAbsent(t, filepath.Join(dir, "x"))
	if err := b.sb.CheckWrite(filepath.Join(dir, "pre-commit")); !errorsIs(err, ErrProtected) {
		t.Errorf("CheckWrite: %v", err)
	}
	// What isn't on the way stays open.
	b.mustPass(t, "mkdir -p repo/other && echo x > repo/other/f")
}

func TestHooksPathOutsideTheRepository(t *testing.T) {
	t.Parallel()
	var hook string
	b := newBoxOver(t, func(b *box) {
		hook = write(t, filepath.Join(b.rw, "shared", "pre-commit"), "#!/bin/sh\n")
	})
	write(t, filepath.Join(b.rw, "repo", ".git", "config"), "[core]\n\thooksPath = "+filepath.Dir(hook)+"\n")
	// CheckWrite goes by the repositories around a path, so here it can't know.
	if out, code := b.sh(t, "echo x >> "+hook); code == 0 {
		t.Errorf("a command changed a hook: %s", out)
	}
	if read(t, hook) != "#!/bin/sh\n" {
		t.Error("a hook changed")
	}
}

func TestHooksPathInHomeIsLocked(t *testing.T) {
	t.Parallel()
	var hook string
	b := newBoxOver(t, func(b *box) {
		hook = write(t, filepath.Join(b.home, ".githooks", "pre-commit"), "#!/bin/sh\n")
		write(t, filepath.Join(b.home, ".gitconfig"), "[core]\n\thooksPath = ~/.githooks\n")
	})
	b.grant(b.home, event.AccessRW)
	testHooksLocked(t, b, hook)
}

func TestUserHooksPathInXDGConfigIsLocked(t *testing.T) {
	t.Parallel()
	var hook string
	b := newBoxOver(t, func(b *box) {
		hook = write(t, filepath.Join(b.home, "hooks", "pre-commit"), "#!/bin/sh\n")
		write(t, filepath.Join(b.home, ".config", "git", "config"), "[core]\n\thooksPath = ~/hooks\n")
	})
	b.grant(b.home, event.AccessRW)
	testHooksLocked(t, b, hook)
}

// A linked worktree has its hooks at its own top, from the config it shares.
func TestHooksPathInALinkedWorktree(t *testing.T) {
	t.Parallel()
	need(t, "git")
	b := newBox(t)
	repo := filepath.Join(b.rw, "repo")
	mkdir(t, repo)
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "-c", "user.email=test@example.invalid", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "first")
	gitIn(t, repo, "config", "core.hooksPath", ".githooks")
	gitIn(t, repo, "worktree", "add", "-q", filepath.Join(b.rw, "wt"))
	testHooksLocked(t, b, write(t, filepath.Join(b.rw, "wt", ".githooks", "pre-commit"), "#!/bin/sh\n"))
}

// The folder can be part of a repository the walk never starts from.
func TestHooksPathInAFolderInsideARepository(t *testing.T) {
	t.Parallel()
	var hook string
	b := newBoxOver(t, func(b *box) {
		write(t, filepath.Join(b.root, "work", ".git", "config"), "[core]\n\thooksPath = rw/hooks\n")
		hook = write(t, filepath.Join(b.rw, "hooks", "pre-commit"), "#!/bin/sh\n")
	})
	testHooksLocked(t, b, hook)
}

func TestGitWorksWithItsHooksMoved(t *testing.T) {
	t.Parallel()
	need(t, "git")
	b := newBox(t)
	gitIn(t, b.rw, "init", "-q")
	gitIn(t, b.rw, "config", "user.email", "test@example.invalid")
	gitIn(t, b.rw, "config", "user.name", "test")
	gitIn(t, b.rw, "config", "core.hooksPath", ".husky/_")
	write(t, filepath.Join(b.rw, ".husky", "_", "pre-commit"), "#!/bin/sh\necho hook ran\n")
	if err := os.Chmod(filepath.Join(b.rw, ".husky", "_", "pre-commit"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, b.rw, "add", ".husky")
	gitIn(t, b.rw, "commit", "-qm", "first")
	out := b.mustPass(t, "echo x > f && git add f && git commit -m second && git log --oneline | wc -l")
	if !strings.Contains(out, "hook ran") {
		t.Errorf("the hook didn't run: %s", out)
	}
}

// The daemon reads these, and a command can have put anything there.
func TestHostileGitFilesCantStopACommand(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	fifo := filepath.Join(b.rw, "a", ".git", "config")
	mkdir(t, filepath.Dir(fifo))
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	huge := filepath.Join(b.rw, "b", ".git", "config")
	mkdir(t, filepath.Dir(huge))
	if err := os.WriteFile(huge, make([]byte, 2*maxGitFile), 0o600); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(b.rw, "c", ".git"), "gitdir: nowhere\n")
	if err := os.Symlink("/dev/zero", filepath.Join(mkdir(t, filepath.Join(b.rw, "d", ".git")), "config")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(b.rw, "e-git"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(b.rw, "e-git"), filepath.Join(mkdir(t, filepath.Join(b.rw, "e")), ".git")); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		out, _ := b.sh(t, "echo reached")
		done <- out
		b.sb.CheckWrite(filepath.Join(b.rw, "a", "f"))
		done <- ""
	}()
	for range 2 {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("a repository's files hung the daemon")
		}
	}
}

func TestHooksPathIn(t *testing.T) {
	t.Parallel()
	for config, want := range map[string]string{
		"":                                         "",
		"[core]\n":                                 "",
		"[core]\n\thooksPath\n":                    "",
		"[other]\n\thooksPath = x\n":               "",
		"[core \"sub\"]\n\thooksPath = x\n":        "",
		"[core]\n\tother = 1\n[x]\nhookspath=y":    "",
		"[core]\n\thooksPath = x\n":                "x",
		"[core]\n\tHOOKSPATH=x":                    "x",
		"[Core] hooksPath = x\n":                   "x",
		"[core]\n\thooksPath = x # note\n":         "x",
		"[core]\n\thooksPath = x ; note\n":         "x",
		"[core]\r\n\thooksPath = x\r\n":            "x",
		"[core]\n\thooksPath = \"a b\"\n":          "a b",
		"[core]\n\thooksPath = \"a #b\"\n":         "a #b",
		"[core]\n\thooksPath = \"a \"  # x\n":      "a ",
		"[core]\n\thooksPath = a\\\\b\n":           `a\b`,
		"[core]\n\thooksPath = a\\\nb\n":           "ab",
		"[core]\n\thooksPath = x\n\thooksPath =\n": "",
		"; [core]\n# hooksPath = x\n":              "",
	} {
		if got, _ := hooksPathIn([]byte(config)); got != want {
			t.Errorf("hooksPathIn(%q) = %q, want %q", config, got, want)
		}
	}
}

// A repository that clears the user's hooks doesn't get them, and one with
// nothing of its own does, from its own top if the path is relative.
func TestHookDirsFollowsGit(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	home := mkdir(t, filepath.Join(root, "home"))
	write(t, filepath.Join(home, ".gitconfig"), "[core]\n\thooksPath = rel\n")
	plain := filepath.Join(root, "plain", ".git")
	write(t, filepath.Join(plain, "config"), "[core]\n")
	cleared := filepath.Join(root, "cleared", ".git")
	write(t, filepath.Join(cleared, "config"), "[core]\n\thooksPath =\n")
	got := hookDirs([]string{plain, cleared}, home)
	if want := []string{filepath.Join(root, "plain", "rel")}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSeatbeltRulesDontGrowWithHookDirectories(t *testing.T) {
	t.Parallel()
	count := func(repos int) int {
		p := testPlan()
		for i := range repos {
			p.hooks = append(p.hooks, fmt.Sprintf("/work/r%d/.husky/_", i))
		}
		profile, _ := renderSeatbelt(p)
		return strings.Count(profile, "\n")
	}
	if few, many := count(1), count(500); few != many {
		t.Errorf("%d rules for one repository, %d for 500", few, many)
	}
}

// The profile denies by default, so a session pays only for the floor it reaches.
// A root inside a floor path counts, as a tool on PATH under ~/.fly does.
func TestSeatbeltRulesOnlyWhatIsInReach(t *testing.T) {
	t.Parallel()
	hidden := []string{"/home/u/.ssh", "/home/u/.fly", "/work/.ssh", "/opt/homebrew/var"}
	p := testPlan()
	p.system = []string{"/opt"}
	p.read = []string{"/home/u/.fly/bin"}
	p.hidden = hidden
	p.locked = []string{"/home/u/.bashrc", "/work/.vscode"}
	profile, params := renderSeatbelt(p)
	for _, want := range []string{"/home/u/.fly", "/work/.ssh", "/opt/homebrew/var", "/work/.vscode"} {
		if !strings.Contains(strings.Join(params, "\n"), want+"\n") && !strings.HasSuffix(strings.Join(params, "\n"), want) {
			t.Errorf("no rule on %s:\n%s", want, profile)
		}
	}
	for _, not := range []string{"=/home/u/.ssh", "=/home/u/.bashrc"} {
		if slices.ContainsFunc(params, func(s string) bool { return strings.HasSuffix(s, not) }) {
			t.Errorf("rule on %s, which nothing reaches", not)
		}
	}
	p.folders = append(p.folders, access{"/", true})
	if _, params := renderSeatbelt(p); !slices.Contains(params, "-DHIDE_0=/home/u/.ssh") {
		t.Errorf("a full escalation reaches everything: %v", params)
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// Keys and tokens a home granted to read would otherwise give out: each is a tool's
// own credential, which no build reads.
func TestMoreCredentialsInTheHomeAreHidden(t *testing.T) {
	t.Parallel()
	names := []string{
		".config/git/credentials", ".okta/config", ".tsh/keys", ".config/rclone/rclone.conf",
		".cache/huggingface/token", ".huggingface/token", ".config/hub", ".config/glab-cli/config.yml",
		".oci/config", ".bluemix/config.json", ".config/containers/auth.json", ".databrickscfg",
		".snowflake/connections.toml", ".dbt/profiles.yml", ".pulumi/credentials.json", ".sentryclirc",
		".config/ngrok/ngrok.yml", ".ngrok2/ngrok.yml", ".kaggle/kaggle.json", ".wakatime.cfg",
		".config/hcloud/cli.toml", ".config/linode-cli", ".config/scaleway/config.yaml",
	}
	var paths []string
	b := newBoxOver(t, func(b *box) {
		for _, name := range names {
			paths = append(paths, write(t, filepath.Join(b.home, name), "fake secret\n"))
		}
	})
	b.grant(b.home, event.AccessRO)
	for _, path := range paths {
		if out, _ := b.sh(t, "cat '"+path+"'"); strings.Contains(out, "fake secret") {
			t.Errorf("a command read %s", path)
		}
		if err := b.sb.CheckRead(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
	}
}

// What a shell sources as it starts runs as the person in every shell they open, so
// a folder that holds it can't change it. The folders installs write to stay open,
// so that pyenv install, gem install, asdf reshim, volta, bun add -g and deno
// install -g work once a person approves them.
func TestStartupFilesInTheHomeAreLocked(t *testing.T) {
	t.Parallel()
	names := []string{
		".zshrc.local", ".bashrc.local", ".zshrc.d/x.zsh", ".bashrc.d/x.sh",
		".oh-my-zsh/oh-my-zsh.sh", ".oh-my-zsh/plugins/git/git.plugin.zsh", ".oh-my-zsh/custom/x.zsh",
		".nvm/nvm.sh", ".nvm/bash_completion", ".cargo/env", ".cargo/env.fish", ".asdf/asdf.sh",
		".sdkman/bin/sdkman-init.sh", ".deno/env", ".ghcup/env",
	}
	if runtime.GOOS == "linux" {
		names = append(names, ".config/environment.d/x.conf")
	}
	open := []string{
		".pyenv/shims/python", ".pyenv/version", ".rbenv/shims/ruby", ".asdf/shims/node",
		".local/share/mise/shims/node", ".volta/bin/node", ".bun/bin/bun", ".deno/bin/deno",
	}
	var paths, writable []string
	b := newBoxOver(t, func(b *box) {
		for _, name := range names {
			paths = append(paths, write(t, filepath.Join(b.home, name), "# rc\n"))
		}
		for _, name := range open {
			writable = append(writable, write(t, filepath.Join(b.home, name), "# shim\n"))
		}
	})
	b.grant(b.home, event.AccessRW)
	for _, path := range paths {
		b.mustFail(t, "echo x >> '"+path+"'")
		if err := b.sb.CheckWrite(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", path, err)
		}
		if read(t, path) != "# rc\n" {
			t.Errorf("%s changed", path)
		}
	}
	for _, path := range writable {
		if out, code := b.sh(t, "echo x >> '"+path+"'"); code != 0 {
			t.Errorf("%s couldn't be written: %s", path, out)
		}
	}
}

// The secrets in Linux's /etc that root, as a container runs commands, could read.
// The list is checked here on any platform; escape_linux_test reads them there.
func TestLinuxSystemSecretsAreListed(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"/etc/shadow-", "/etc/gshadow-", "/etc/sudoers.d", "/etc/security/opasswd",
		"/etc/ssl/private", "/etc/pki/tls/private", "/etc/letsencrypt", "/etc/kubernetes", "/etc/rancher",
		"/etc/NetworkManager/system-connections", "/etc/netplan", "/etc/wireguard", "/etc/openvpn",
		"/etc/ipsec.secrets", "/etc/ipsec.d/private", "/etc/krb5.keytab", "/etc/mysql/debian.cnf",
		"/etc/credstore", "/etc/credstore.encrypted", "/etc/apt/auth.conf", "/etc/apt/auth.conf.d",
	} {
		if !slices.Contains(hiddenSystem["linux"], path) {
			t.Errorf("%s isn't hidden on Linux", path)
		}
	}
}

// What an ordinary user can't read under an unreadable root is found: a file without
// the read bit for others, and a folder without the search bit, whole. What others
// can read, links, and what has to stay open for names and TLS are left alone.
func TestTheWalkFindsWhatOthersCantRead(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	mode := func(path string, m os.FileMode) string {
		t.Helper()
		if err := os.Chmod(path, m); err != nil {
			t.Fatal(err)
		}
		return path
	}
	secret := mode(write(t, filepath.Join(root, "app", "key.pem"), "k"), 0o600)
	write(t, filepath.Join(root, "app", "app.conf"), "c")
	closed := filepath.Join(root, "private")
	write(t, filepath.Join(closed, "inside"), "i")
	mode(closed, 0o700)
	t.Cleanup(func() { os.Chmod(closed, 0o755) })
	// Others can search it but not list it: a name in it can still be opened.
	searchable := filepath.Join(root, "drop")
	deep := mode(write(t, filepath.Join(searchable, "deep.key"), "d"), 0o640)
	write(t, filepath.Join(searchable, "open"), "o")
	mode(searchable, 0o711)
	if err := os.Symlink(secret, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(closed, filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	// What names and TLS need stays open, but a key beside the certificates doesn't.
	mode(write(t, filepath.Join(root, "resolv.conf"), "r"), 0o600)
	write(t, filepath.Join(root, "ssl", "certs", "ca.pem"), "c")
	combined := mode(write(t, filepath.Join(root, "ssl", "certs", "site.pem"), "c+k"), 0o600)
	sslKey := mode(write(t, filepath.Join(root, "ssl", "private.pem"), "p"), 0o600)
	// What is hidden already isn't walked: a mask inside it would have no place.
	ssh := filepath.Join(root, "ssh")
	mode(write(t, filepath.Join(ssh, "ssh_host_ed25519_key"), "h"), 0o600)
	hidden := func(path string) bool { return within(ssh, path) }

	got, err := unreadableUnder(root, unreadableBudget, hidden)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{secret, closed, deep, sslKey, combined}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}

	// Past the budget, what it found stays found and the folders it didn't reach
	// are hidden whole.
	got, _ = unreadableUnder(root, 8, hidden)
	for _, path := range []string{closed} {
		if !slices.Contains(got, path) {
			t.Errorf("with a small budget, %s wasn't found: %q", path, got)
		}
	}
	for _, path := range []string{searchable, filepath.Join(root, "app")} {
		if !slices.Contains(got, path) {
			t.Errorf("with a small budget, %s wasn't hidden whole: %q", path, got)
		}
	}
	if _, err := unreadableUnder(filepath.Join(root, "missing"), unreadableBudget, hidden); err != nil {
		t.Errorf("a root that isn't there: %v", err)
	}
	if got, _ := unreadableUnder(root, 0, hidden); !slices.Equal(got, []string{root}) {
		t.Errorf("with no budget the root isn't hidden whole: %q", got)
	}
}

// Padding the root can't push what TLS needs past the walk's budget: the folders
// that stay open are walked first. And git's system config isn't one of them.
func TestTheWalkReachesWhatStaysOpenFirst(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	for i := range 50 {
		write(t, filepath.Join(root, "aaa", "b", "c", fmt.Sprintf("pad%02d", i)), "p")
	}
	extracted := filepath.Join(root, "pki", "ca-trust", "extracted")
	write(t, filepath.Join(extracted, "tls-ca-bundle.pem"), "c")
	got, err := unreadableUnder(root, 10, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got, extracted) {
		t.Errorf("the certificates were hidden whole once the budget ran out: %q", got)
	}
	if !slices.Contains(got, filepath.Join(root, "aaa", "b", "c")) {
		t.Errorf("the padding wasn't hidden whole: %q", got)
	}

	config := write(t, filepath.Join(root, "gitconfig"), "[http]\n\textraHeader = Authorization: fake\n")
	if err := os.Chmod(config, 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ = unreadableUnder(root, unreadableBudget, func(string) bool { return false })
	if !slices.Contains(got, config) {
		t.Errorf("a gitconfig others can't read stayed open: %q", got)
	}
}

// A command's own pty is named as each system names one, and nothing else passes.
func TestAPtyIsNamedAsTheSystemNamesIt(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"/dev/ttys004", "/dev/pts/3"} {
		if !ownTerminal.MatchString(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"/dev/tty", "/dev/console", "/dev/pts/ptmx", "/dev/pts/3/..", "/dev/ttys004 ", "/etc/passwd"} {
		if ownTerminal.MatchString(bad) {
			t.Errorf("%s passed", bad)
		}
	}
}
