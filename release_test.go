//go:build unix

// Tests of the installer and the release's checks, which no package's tests reach.
package omni_test

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const fakeVersion = "9.9.9"

// fakeOmni stands in for the released binary: it notes each command it is run with,
// and answers the ones install.sh asks.
const fakeOmni = `#!/bin/sh
echo "$*" >>"$FAKE_LOG"
case "$*" in
	--version) echo "omni 9.9.9" ;;
	"daemon status")
		# FAKE_DAEMON_SLOW is how many times it is asked before the daemon is up.
		echo . >>"$HOME/asked"
		asked=$(wc -l <"$HOME/asked")
		if [ "$asked" -le "${FAKE_DAEMON_SLOW:-0}" ]; then
			# As omni does: first no daemon holds the lock, then one does and isn't listening.
			if [ "$asked" -eq 1 ]; then echo "the daemon isn't running"; exit 0; fi
			echo "omni: a daemon, pid 1 by its lock file, is there and doesn't answer" >&2
			exit "${FAKE_DAEMON_EXIT:-69}"
		fi
		echo "the daemon is running: omni 9.9.9, pid 1, for $HOME/.omni"
		;;
esac
`

type entry struct{ name, body string }

func writeArchive(t *testing.T, path string, entries ...entry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeChecksums(t *testing.T, dir string) {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	var sums strings.Builder
	for _, name := range names {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(b), filepath.Base(name))
	}
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(sums.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeRelease is a directory holding a release's omni archives, with the fake binary.
func fakeRelease(t *testing.T) string {
	t.Helper()
	licence, err := os.ReadFile("LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, p := range []string{"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64"} {
		writeArchive(t, filepath.Join(dir, "omni_"+fakeVersion+"_"+p+".tar.gz"),
			entry{"omni", fakeOmni},
			entry{"LICENSE", string(licence)},
			entry{"THIRD_PARTY_NOTICES.md", "# Notices\n\n## Go modules\n"})
	}
	writeChecksums(t, dir)
	return dir
}

type installRun struct {
	home, log string
}

// install runs install.sh against a fake release, with a home of its own. path, if
// set, goes in front of PATH; env is added to the little the script is given.
func install(t *testing.T, release, path string, env []string, args ...string) (installRun, string, error) {
	t.Helper()
	r := installRun{home: t.TempDir()}
	r.log = filepath.Join(r.home, "fake.log")
	if path != "" {
		path += string(os.PathListSeparator)
	}
	cmd := exec.Command("sh", append([]string{"install.sh", "--version", fakeVersion}, args...)...)
	cmd.Env = append([]string{
		"PATH=" + path + os.Getenv("PATH"),
		"HOME=" + r.home,
		"TMPDIR=" + t.TempDir(),
		"FAKE_LOG=" + r.log,
		"OMNI_DOWNLOAD_BASE=file://" + release,
	}, env...)
	out, err := cmd.CombinedOutput()
	return r, string(out), err
}

func (r installRun) commands(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(r.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func needCurl(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl, and wget can't read file:// URLs")
	}
}

func TestInstallSaysWhatItDid(t *testing.T) {
	needCurl(t)
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	// A curl that notes what it is asked, to see that a token stays with GitHub.
	wrapper := t.TempDir()
	asked := filepath.Join(wrapper, "asked")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >>'%s'\nexec '%s' \"$@\"\n", asked, curl)
	if err := os.WriteFile(filepath.Join(wrapper, "curl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r, out, err := install(t, fakeRelease(t), wrapper, []string{"GITHUB_TOKEN=not-for-this-server"})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got, err := os.ReadFile(asked); err != nil || !strings.Contains(string(got), "checksums.txt") || strings.Contains(string(got), "not-for-this-server") {
		t.Errorf("curl was asked: %s (%v)", got, err)
	}
	bin := filepath.Join(r.home, ".local", "bin", "omni")
	for _, want := range []string{
		"checksum ok", "installed " + bin, "set up omni's home",
		"the omni daemon is running in the background", "omni daemon stop",
		"omni status", "omni key add", "omni setup",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if got, want := r.commands(t), []string{"--version", "init", "daemon status"}; !slices.Equal(got, want) {
		t.Errorf("omni was run with %q, want %q", got, want)
	}
}

func TestInstallWaitsForASlowDaemon(t *testing.T) {
	needCurl(t)
	release := fakeRelease(t)
	// A sleep that returns at once: the waiting is counted in questions, not seconds.
	quick := t.TempDir()
	if err := os.WriteFile(filepath.Join(quick, "sleep"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const running = "the omni daemon is running in the background"
	for name, c := range map[string]struct {
		env    []string
		asked  int
		want   []string
		absent string
	}{
		"up on the third question": {[]string{"FAKE_DAEMON_SLOW=2"}, 3, []string{running}, "warning: the omni daemon"},
		"never up": {[]string{"FAKE_DAEMON_SLOW=99"}, 5, []string{
			"the omni daemon isn't answering", "`omni daemon status`", "`omni serve`", "is there and doesn't answer", "done. Next steps:",
		}, running},
		// Asked once more after "isn't running", it gives the usage error an omni
		// with no daemon command does.
		"an omni with no daemon command": {[]string{"FAKE_DAEMON_SLOW=99", "FAKE_DAEMON_EXIT=64"}, 2, []string{"done. Next steps:"}, "omni daemon"},
	} {
		t.Run(name, func(t *testing.T) {
			r, out, err := install(t, release, quick, c.env)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, want := range c.want {
				if !strings.Contains(out, want) {
					t.Errorf("the output lacks %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, c.absent) {
				t.Errorf("the output has %q:\n%s", c.absent, out)
			}
			asked := 0
			for _, command := range r.commands(t) {
				if command == "daemon status" {
					asked++
				}
			}
			if asked != c.asked {
				t.Errorf("the daemon was asked %d times, want %d", asked, c.asked)
			}
		})
	}
}

// The tag the release API names goes into a URL and a file name.
func TestInstallRefusesATagThatIsNotAVersion(t *testing.T) {
	for tag, ok := range map[string]bool{
		"v1.2.3": true, "v1.2.3-rc.1": true,
		"1.2.3": false, "v1.2": false, "v1.2.3/../../x": false, "../v1.2.3": false,
		"v1.2.3 x": false, "v1.2.3?x=1": false, "v1.2.3-$(id)": false, "nightly": false,
	} {
		// A curl that answers the release API with the tag, and has nothing else.
		fake := t.TempDir()
		asked := filepath.Join(fake, "asked")
		script := fmt.Sprintf(`#!/bin/sh
echo "$2" >>'%s'
case "$2" in
	https://api.github.com/*) printf '{"tag_name": "%%s"}\n' "$FAKE_TAG" >"$4"; exit 0 ;;
esac
exit 22
`, asked)
		if err := os.WriteFile(filepath.Join(fake, "curl"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "install.sh")
		cmd.Env = []string{"PATH=" + fake + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "FAKE_TAG=" + tag}
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("%q: installed from a curl that has no archive:\n%s", tag, out)
		}
		urls, readErr := os.ReadFile(asked)
		if readErr != nil {
			t.Fatal(readErr)
		}
		lines := strings.Count(string(urls), "\n")
		if refused := strings.Contains(string(out), "isn't a version"); refused == ok || (ok && lines != 2) || (!ok && lines != 1) {
			t.Errorf("%q: asked for %q and said:\n%s", tag, urls, out)
		}
	}
}

func TestInstallRefusesADamagedDownload(t *testing.T) {
	needCurl(t)
	release := fakeRelease(t)
	writeArchive(t, filepath.Join(release, "omni_"+fakeVersion+"_"+runtime.GOOS+"_"+runtime.GOARCH+".tar.gz"), entry{"omni", fakeOmni + "# changed\n"})
	r, out, err := install(t, release, "", nil)
	if err == nil || !strings.Contains(out, "checksum mismatch") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(r.home, ".local")); !os.IsNotExist(err) {
		t.Error("something was installed")
	}
}

// asRoot is a directory with an `id` that answers 0, as under sudo.
func asRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "id"), []byte("#!/bin/sh\necho 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInstallUnderSudo(t *testing.T) {
	needCurl(t)
	release, root, sudo := fakeRelease(t), asRoot(t), []string{"SUDO_USER=someone"}

	r, out, err := install(t, release, root, sudo)
	if err == nil || !strings.Contains(out, "without sudo") {
		t.Fatalf("with no --dir: %v\n%s", err, out)
	}
	if left, err := os.ReadDir(r.home); err != nil || len(left) != 0 {
		t.Errorf("the home was written to: %v %v", left, err)
	}

	bin := t.TempDir()
	r, out, err = install(t, release, root, sudo, "--dir", bin)
	if err != nil {
		t.Fatalf("with --dir: %v\n%s", err, out)
	}
	if got := r.commands(t); !slices.Equal(got, []string{"--version"}) {
		t.Errorf("omni was run with %q, and only --version is safe as root", got)
	}
	if !strings.Contains(out, "run `omni init` as someone") {
		t.Errorf("the output doesn't say to run omni init:\n%s", out)
	}
}

// A `curl | sh` that is cut off gives sh a part of the script. No part may do
// anything: every command the script could run is replaced by one that leaves a mark.
func TestACutOffInstallerRunsNothing(t *testing.T) {
	script, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	stubs := t.TempDir()
	mark := filepath.Join(stubs, "ran")
	for _, name := range []string{"id", "uname", "mktemp", "curl", "wget", "tr", "awk", "sed", "head", "tar", "mkdir", "cp", "chmod", "mv", "rm", "basename"} {
		stub := fmt.Sprintf("#!/bin/sh\necho %s >>'%s'\n", name, mark)
		if err := os.WriteFile(filepath.Join(stubs, name), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(part []byte) (ran bool) {
		cmd := exec.Command("/bin/sh")
		cmd.Stdin = strings.NewReader(string(part))
		cmd.Env = []string{"PATH=" + stubs, "HOME=" + stubs}
		_ = cmd.Run() // a cut-off script is usually a syntax error
		_, err := os.Stat(mark)
		os.Remove(mark)
		return err == nil
	}

	if !run(script) {
		t.Fatal("the whole script ran no stub, so this test can't see anything run")
	}
	whole := len(strings.TrimRight(string(script), "\n"))
	last := strings.LastIndex(string(script[:whole]), "\n") + 1
	var cuts []int
	for i := 0; i < last; i++ { // every line's end, and the middle of every line
		if script[i] == '\n' {
			prev := strings.LastIndex(string(script[:i]), "\n") + 1
			cuts = append(cuts, prev+(i-prev)/2, i+1)
		}
	}
	for i := last; i < whole; i++ { // every byte of the line that runs it
		cuts = append(cuts, i)
	}
	for _, n := range cuts {
		if run(script[:n]) {
			t.Fatalf("the first %d bytes ran something; they end:\n%s", n, script[max(0, n-200):n])
		}
	}
}

func verify(release string) (string, error) {
	out, err := exec.Command("sh", "scripts/release/verify.sh", release, fakeVersion).CombinedOutput()
	return string(out), err
}

func TestReleaseVerify(t *testing.T) {
	if out, err := verify(fakeRelease(t)); err != nil {
		t.Fatalf("a good release: %v\n%s", err, out)
	}
	archive := "omni_" + fakeVersion + "_linux_arm64.tar.gz"
	licence, err := os.ReadFile("LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	binary := entry{"omni", fakeOmni}
	notices := entry{"THIRD_PARTY_NOTICES.md", "## Go modules\n"}
	for name, c := range map[string]struct {
		change func(t *testing.T, dir string)
		want   string
	}{
		"no LICENSE": {func(t *testing.T, dir string) {
			writeArchive(t, filepath.Join(dir, archive), binary, notices)
			writeChecksums(t, dir)
		}, "holds"},
		"no notices": {func(t *testing.T, dir string) {
			writeArchive(t, filepath.Join(dir, archive), binary, entry{"LICENSE", string(licence)})
			writeChecksums(t, dir)
		}, "holds"},
		"another licence": {func(t *testing.T, dir string) {
			writeArchive(t, filepath.Join(dir, archive), binary, entry{"LICENSE", "someone else's"}, notices)
			writeChecksums(t, dir)
		}, "isn't this repository's"},
		"a changed archive": {func(t *testing.T, dir string) {
			writeArchive(t, filepath.Join(dir, archive), entry{"omni", "other"}, entry{"LICENSE", string(licence)}, notices)
		}, "checksum doesn't match"},
		"an unlisted archive": {func(t *testing.T, dir string) {
			writeArchive(t, filepath.Join(dir, "extra.tar.gz"), binary)
		}, "doesn't list exactly"},
		"another version's archive": {func(t *testing.T, dir string) {
			writeArchive(t, filepath.Join(dir, "omni_1.0.0_linux_arm64.tar.gz"), binary)
			writeChecksums(t, dir)
		}, "isn't part of"},
		"a missing platform": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, archive)); err != nil {
				t.Fatal(err)
			}
			writeChecksums(t, dir)
		}, "install.sh asks for"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := fakeRelease(t)
			c.change(t, dir)
			if out, err := verify(dir); err == nil || !strings.Contains(out, c.want) {
				t.Errorf("want a refusal with %q, got %v:\n%s", c.want, err, out)
			}
		})
	}
}

// The prompt that answers from a file is for the desktop app's contract tests only: a
// release is built without the tag that brings it in, so its daemon asks the person.
func TestAReleaseHasNoTestPrompt(t *testing.T) {
	for _, file := range []string{"Makefile", "install.sh"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "omni_contract") {
			t.Errorf("%s builds with the omni_contract tag", file)
		}
	}
	workflows, _ := filepath.Glob(".github/workflows/*")
	for _, file := range workflows {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "omni_contract") {
			t.Errorf("%s builds with the omni_contract tag", file)
		}
	}
	out, err := exec.Command("go", "list", "-f", "{{join .GoFiles \" \"}}", "./internal/personprompt").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, out)
	}
	if strings.Contains(string(out), "prompt_contract.go") || !strings.Contains(string(out), "prompt.go") {
		t.Fatalf("a plain build of personprompt has %s", out)
	}
	// Nor the stand-in for the signed app's check, which trusts an app by its folder.
	out, err = exec.Command("go", "list", "-f", "{{join .GoFiles \" \"}}", "./internal/daemon/api").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, out)
	}
	if strings.Contains(string(out), "onepress_contract.go") || !strings.Contains(string(out), "onepress_app.go") {
		t.Fatalf("a plain build of the daemon's api has %s", out)
	}
	// The app's packaging builds the daemon it ships, so it must not use the tag either.
	for _, file := range []string{"desktop/scripts/package.mjs", "desktop/electron-builder.config.cjs"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "omni_contract") {
			t.Errorf("%s builds with the omni_contract tag", file)
		}
	}
}

// A release is cut only from a commit that is on main.
func TestOnlyACommitOnMainIsReleased(t *testing.T) {
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin, clone := filepath.Join(root, "origin"), filepath.Join(root, "clone")
	git(root, "init", "-q", "-b", "main", origin)
	git(origin, "commit", "-q", "--allow-empty", "-m", "first")
	first := git(origin, "rev-parse", "HEAD")
	git(origin, "commit", "-q", "--allow-empty", "-m", "second")
	git(origin, "switch", "-q", "-c", "side")
	git(origin, "commit", "-q", "--allow-empty", "-m", "never merged")
	side := git(origin, "rev-parse", "HEAD")
	git(origin, "tag", "-a", "-m", "v", "v1.0.0", "main")
	git(origin, "tag", "-a", "-m", "v", "v2.0.0", "side")
	git(root, "clone", "-q", origin, clone)
	// Names that could be taken for main's, pointing off it.
	git(clone, "tag", "origin/main", side)
	git(clone, "branch", "origin/main", side)

	check := func(dir, commit string) (string, error) {
		out, err := exec.Command("sh", "scripts/release/on-main.sh", commit, dir).CombinedOutput()
		return string(out), err
	}
	for _, commit := range []string{first, "v1.0.0"} {
		if out, err := check(clone, commit); err != nil {
			t.Errorf("%s was refused: %v\n%s", commit, err, out)
		}
	}
	for _, commit := range []string{side, "v2.0.0", strings.Repeat("0", 40)} {
		if out, err := check(clone, commit); err == nil {
			t.Errorf("%s was let through:\n%s", commit, out)
		}
	}
	// No origin at all.
	if out, err := check(origin, first); err == nil {
		t.Errorf("a checkout with no origin/main was let through:\n%s", out)
	}
}

// The release builds nothing from an earlier run's cache, and checks its tag.
func TestTheReleaseWorkflowIsStrict(t *testing.T) {
	b, err := os.ReadFile(".github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(b)
	if strings.Contains(workflow, "cache: true") || strings.Count(workflow, "cache: false") != strings.Count(workflow, "actions/setup-go@") {
		t.Error("a release job restores the Go cache")
	}
	if !strings.Contains(workflow, "run: scripts/release/on-main.sh HEAD") {
		t.Error("the release doesn't check that its tag is on main")
	}
}
