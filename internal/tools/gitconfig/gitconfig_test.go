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
		"[remote \"origin\"]\n\turl = https://x/y.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n" +
		"[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n" +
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
	changes := Changes(was, now)
	want := []Change{{"core.hookspath", true}, {"core.fsmonitor", false}, {"alias.st", true}}
	if !slices.Equal(changes, want) {
		t.Fatalf("changes %v, want %v", changes, want)
	}
	undone := mustParse(t, string(Undo(was, now, changes)))
	if got := Changes(was, undone); len(got) != 0 {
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
	if c := Changes(was, mustParse(t, "[core]\n\tbare = false\n")); len(c) != 0 {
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
	if err := os.WriteFile(path, Undo(was, now, Changes(was, now)), 0o600); err != nil {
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
