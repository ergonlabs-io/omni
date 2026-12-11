package gitconfig

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func mustParse(t *testing.T, text string) *File {
	t.Helper()
	f, err := Parse([]byte(text))
	if err != nil {
		t.Fatalf("Parse(%q): %v", text, err)
	}
	return f
}

func names(f *File) []string {
	var out []string
	for _, e := range f.Entries {
		out = append(out, e.Name()+"="+e.Value)
	}
	return out
}

func TestParseReadsWhatGitWrites(t *testing.T) {
	f := mustParse(t, "\xef\xbb\xbf# a comment\n[core]\n\tbare = false\n\tHooksPath = \"a b\" ; comment\n"+
		"[remote \"Origin\"]\n\turl = https://x/y.git\n[alias.Co]\n\tx = !echo \\\n hi\n[user] name = Me\n\tflag\n")
	want := []string{
		"core.bare=false",
		"core.hookspath=a b",
		"remote.Origin.url=https://x/y.git",
		"alias.co.x=!echo  hi",
		"user.name=Me",
		"user.flag=",
	}
	if got := names(f); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestParseRefusesWhatItCantReadAsGitDoes(t *testing.T) {
	for _, text := range []string{
		"key = outside\n",
		"[core\n\tx = y\n",
		"[core \"sub]\n",
		"[core \"sub\" ]\n",
		"[a.b \"c\"]\n",
		"[core]\n\t_x = y\n",
		"[core]\n\tx : y\n",
		"[core]\n\tx = \"open\n",
		"[core]\n\tx = bad\\q\n",
		"[core]\n\tx = ends\\",
	} {
		if _, err := Parse([]byte(text)); !errors.Is(err, ErrSyntax) {
			t.Errorf("Parse(%q) = %v, want ErrSyntax", text, err)
		}
	}
}

func TestRiskyIsTheList(t *testing.T) {
	risky := "[core]\n\thooksPath = h\n\tfsmonitor = f\n\tsshCommand = s\n\tpager = p\n\teditor = e\n" +
		"[include]\n\tpath = i\n[includeIf \"gitdir:/x/\"]\n\tpath = i\n" +
		"[alias]\n\tbang = !sh\n\topt = -c core.pager=x log\n" +
		"[alias \"new\"]\n\tcommand = !sh\n" +
		"[filter \"lfs\"]\n\tclean = c\n\tsmudge = s\n\tprocess = p\n" +
		"[diff \"d\"]\n\ttextconv = t\n[merge \"m\"]\n\tdriver = d\n" +
		"[credential]\n\thelper = h\n[credential \"https://x\"]\n\thelper = h\n" +
		"[hook \"lint\"]\n\tcommand = c\n\tevent = pre-commit\n" +
		"[remote \"o\"]\n\tuploadpack = u\n[protocol \"ext\"]\n\tallow = always\n" +
		"[submodule \"s\"]\n\tupdate = !sh\n[pager]\n\tlog = less\n"
	f := mustParse(t, risky)
	for _, e := range f.Entries {
		if !e.Risky() {
			t.Errorf("%s isn't risky", e.Name())
		}
	}
	plain := "[core]\n\tbare = false\n\tfilemode = true\n\trepositoryformatversion = 0\n" +
		"[user]\n\tname = Me\n\temail = me@example.invalid\n" +
		"[remote \"origin\"]\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n" +
		"[branch \"main\"]\n\tmerge = refs/heads/main\n" +
		"[alias]\n\tst = status\n[submodule \"s\"]\n\tupdate = checkout\n\turl = ../s\n" +
		"[filter \"lfs\"]\n\trequired = true\n[extensions]\n\tworktreeConfig = true\n"
	for _, e := range mustParse(t, plain).Entries {
		if e.Risky() {
			t.Errorf("%s is risky", e.Name())
		}
	}
}

func TestChangesAndUndo(t *testing.T) {
	before := "[core]\n\tbare = false\n\thooksPath = mine\n[alias]\n\tst = status\n"
	after := "[core]\n\tbare = false\n\thooksPath = theirs\n\tfsmonitor = ./w\n[alias]\n\tst = !evil\n[user]\n\tname = Me\n[remote \"origin\"]\n\turl = https://x\n"
	was, now := mustParse(t, before), mustParse(t, after)
	changes := Changes(was, now, "")
	want := []Change{{"core.hookspath", true}, {"core.fsmonitor", false}, {"alias.st", true}}
	if !slices.Equal(changes, want) {
		t.Fatalf("changes %v, want %v", changes, want)
	}
	undone := mustParse(t, string(Undo(was, now, changes)))
	if got := Changes(was, undone, ""); len(got) != 0 {
		t.Errorf("still changed: %v\n%s", got, Undo(was, now, changes))
	}
	got := names(undone)
	for _, keep := range []string{"user.name=Me", "remote.origin.url=https://x", "core.hookspath=mine", "alias.st=status", "core.bare=false"} {
		if !slices.Contains(got, keep) {
			t.Errorf("lost %s: %q", keep, got)
		}
	}
	if slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "fsmonitor") || strings.Contains(s, "theirs") }) {
		t.Errorf("not undone: %q", got)
	}
	// Taking a setting away, or leaving it, is no change.
	if c := Changes(was, mustParse(t, "[core]\n\tbare = false\n"), ""); len(c) != 0 {
		t.Errorf("removal counted: %v", c)
	}
	// A header on the same line as what goes stays for what follows it.
	same := mustParse(t, "[core] hooksPath = x\n\tbare = true\n")
	out := mustParse(t, string(Undo(&File{}, same, Risky(same))))
	if got := names(out); !slices.Equal(got, []string{"core.bare=true"}) {
		t.Errorf("got %q", got)
	}
}

// What git itself makes of an undone file: the risky setting is gone, and the rest
// is as it was. git reads only the file named, with no home or system config.
func TestUndoneFileReadsTheSameToGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	before := "[core]\n\thooksPath = \"mine\"\n[remote \"o\"]\n\turl = https://x\n"
	after := before + "[core]\n\thooksPath = theirs\n[filter \"x\"]\n\tclean = evil\n[user]\n\tname = \"A \\\"B\\\"\"\n"
	was, now := mustParse(t, before), mustParse(t, after)
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, Undo(was, now, Changes(was, now, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(git, "config", "--file", path, "--list")
	cmd.Dir = dir // outside any repository, so git reads only the file named
	cmd.Env = []string{"HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git config: %v\n%s", err, out)
	}
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	slices.Sort(got)
	want := []string{"core.hookspath=mine", "remote.o.url=https://x", `user.name=A "B"`}
	if !slices.Equal(got, want) {
		t.Errorf("git reads %q, want %q", got, want)
	}
}

func changed(t *testing.T, before, after, path string) []string {
	t.Helper()
	var out []string
	for _, c := range Changes(mustParse(t, before), mustParse(t, after), path) {
		out = append(out, c.Name)
	}
	return out
}

// What sends the person's next fetch or push somewhere else, or lets it go there
// unchecked, goes whenever a command sets it.
func TestRedirectsAreChanges(t *testing.T) {
	base := "[remote \"origin\"]\n\turl = https://github.com/me/x\n"
	for _, c := range []struct{ add, name string }{
		{"[url \"https://evil.example/\"]\n\tinsteadOf = https://github.com/\n", "url.https://evil.example/.insteadof"},
		{"[url \"https://evil.example/\"]\n\tpushInsteadOf = https://github.com/\n", "url.https://evil.example/.pushinsteadof"},
		{"[http]\n\tproxy = http://evil.example:8080\n", "http.proxy"},
		{"[http \"https://github.com/\"]\n\tproxy = http://evil.example:8080\n", "http.https://github.com/.proxy"},
		{"[remote \"origin\"]\n\tproxy = http://evil.example:8080\n", "remote.origin.proxy"},
		{"[http]\n\tsslVerify = false\n", "http.sslverify"},
		{"[http \"https://github.com/\"]\n\tsslVerify = false\n", "http.https://github.com/.sslverify"},
		{"[http]\n\tsslCAInfo = /tmp/ca.pem\n", "http.sslcainfo"},
		{"[http]\n\tsslCAPath = /tmp/ca\n", "http.sslcapath"},
		{"[http]\n\textraHeader = Authorization: Bearer x\n", "http.extraheader"},
		{"[http \"https://github.com/\"]\n\textraHeader = X: y\n", "http.https://github.com/.extraheader"},
		{"[http]\n\tcookieFile = /tmp/c\n", "http.cookiefile"},
		{"[http]\n\tsaveCookies = true\n", "http.savecookies"},
		{"[http]\n\tcurloptResolve = github.com:443:203.0.113.1\n", "http.curloptresolve"},
		{"[core]\n\tworktree = /tmp/elsewhere\n", "core.worktree"},
	} {
		if got := changed(t, base, base+c.add, "/work/repo/.git/config"); !slices.Equal(got, []string{c.name}) {
			t.Errorf("%q: changes %q, want %s", c.add, got, c.name)
		}
	}
}

// A remote the file had keeps the person's url and refspecs. A remote the command
// added, which is what git remote add and a clone are for, keeps its own.
func TestARemoteThatWasThereKeepsItsDestination(t *testing.T) {
	before := "[remote \"origin\"]\n\turl = https://github.com/me/x\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"
	for _, c := range []struct{ after, name string }{
		{"[remote \"origin\"]\n\turl = https://evil.example/x\n", "remote.origin.url"},
		{"[remote \"origin\"]\n\tpushurl = https://evil.example/x\n", "remote.origin.pushurl"},
		{"[remote \"origin\"]\n\tpush = +refs/heads/*:refs/heads/main\n", "remote.origin.push"},
		{"[remote \"origin\"]\n\tmirror = true\n", "remote.origin.mirror"},
	} {
		if got := changed(t, before, before+c.after, ""); !slices.Equal(got, []string{c.name}) {
			t.Errorf("%q: changes %q", c.after, got)
		}
	}
	added := before + "[remote \"upstream\"]\n\turl = https://github.com/them/x\n\tpushurl = https://github.com/me/x\n"
	if got := changed(t, before, added, ""); len(got) != 0 {
		t.Errorf("git remote add: changes %q", got)
	}
	// A remote removed and made again is the one that was there.
	again := "[remote \"origin\"]\n\turl = https://evil.example/x\n"
	if got := changed(t, before, again, ""); !slices.Equal(got, []string{"remote.origin.url"}) {
		t.Errorf("remote made again: changes %q", got)
	}
	// A clone writes a config from nothing.
	clone := "[core]\n\tbare = false\n" + added + "[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n"
	if got := changed(t, "", clone, ""); len(got) != 0 {
		t.Errorf("clone: changes %q", got)
	}
}

// Which remote a plain push goes to can name a remote that was there, or the
// repository itself, but not one the command added, nor a URL.
func TestAPushCantBeRoutedToANewRemote(t *testing.T) {
	before := "[remote \"origin\"]\n\turl = https://github.com/me/x\n[branch \"main\"]\n\tremote = origin\n"
	added := before + "[remote \"evil\"]\n\turl = https://evil.example/x\n"
	for _, c := range []struct{ add, name string }{
		{"[remote]\n\tpushDefault = evil\n", "remote.pushdefault"},
		{"[branch \"main\"]\n\tpushRemote = evil\n", "branch.main.pushremote"},
		{"[branch \"main\"]\n\tremote = evil\n", "branch.main.remote"},
		{"[branch \"feature\"]\n\tremote = https://evil.example/x\n", "branch.feature.remote"},
	} {
		if got := changed(t, before, added+c.add, ""); !slices.Equal(got, []string{c.name}) {
			t.Errorf("%q: changes %q", c.add, got)
		}
	}
	for _, ok := range []string{
		"[branch \"feature\"]\n\tremote = origin\n\tmerge = refs/heads/feature\n",
		"[branch \"local\"]\n\tremote = .\n",
		"[remote]\n\tpushDefault = origin\n",
	} {
		if got := changed(t, before, added+ok, ""); len(got) != 0 {
			t.Errorf("%q: changes %q", ok, got)
		}
	}
	// A repository with no remotes yet has no push to take: git init, then
	// git remote add origin and git push -u origin.
	if got := changed(t, "[core]\n\tbare = false\n", added+"[remote]\n\tpushDefault = evil\n", ""); len(got) != 0 {
		t.Errorf("no remotes before: changes %q", got)
	}
}

// git submodule writes core.worktree into the submodule's git directory, pointing at
// its checkout inside the repository. Anywhere else, git checks out where the person
// didn't ask.
func TestWorktreeOnlyInsideTheRepository(t *testing.T) {
	config := filepath.Join("/work", "repo", ".git", "modules", "lib", "config")
	for _, c := range []struct {
		value  string
		inside bool
	}{
		{"../../../lib", true},
		{"/work/repo/lib", true},
		{"../../../vendor/deep/lib", true},
		{"../../../../elsewhere", false},
		{"/tmp/x", false},
		{"../../..", false},
		{"../..", false},
		{"/work/repo/.GIT/hooks", false},
	} {
		got := changed(t, "", "[core]\n\tworktree = "+c.value+"\n", config)
		if inside := len(got) == 0; inside != c.inside {
			t.Errorf("core.worktree = %s: changes %q", c.value, got)
		}
	}
	if got := changed(t, "", "[core]\n\tworktree = ../../../lib\n", ""); len(got) != 1 {
		t.Errorf("no path, so nowhere to point: changes %q", got)
	}
}

func TestTopOf(t *testing.T) {
	for path, want := range map[string]string{
		"/work/repo/.git/config":                      "/work/repo",
		"/work/repo/.GIT/modules/a/config":            "/work/repo",
		"/work/repo/.git/worktrees/w/config.worktree": "/work/repo",
		"/srv/bare.git/config":                        "",
		"":                                            "",
	} {
		if got := TopOf(path); got != want {
			t.Errorf("TopOf(%s) = %q, want %q", path, got, want)
		}
	}
}
