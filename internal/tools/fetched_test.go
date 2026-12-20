package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/downloadmark/marktest"
)

func TestFetchesReadsWhereCurlAndWgetWrite(t *testing.T) {
	dir := "/work"
	cases := []struct {
		command string
		files   []string
		folders []string
	}{
		{"curl -sSL https://x.example/a -o a.pdf", []string{"/work/a.pdf"}, nil},
		{"curl -sSLoout.zip https://x.example/a", []string{"/work/out.zip"}, nil},
		{"curl --output=b.txt https://x.example/b", []string{"/work/b.txt"}, nil},
		{"curl -H 'Accept: o' https://x.example/c -o c", []string{"/work/c"}, nil},
		{"curl -LO https://x.example/d.csv", nil, []string{"/work"}},
		{"curl -OJ --output-dir dl https://x.example/e", nil, []string{"/work/dl"}},
		{"curl https://x.example/f > f.html", []string{"/work/f.html"}, nil},
		{`cd sub && curl https://x.example/g >> "g h.txt"`, []string{"/work/sub/g h.txt"}, nil},
		{"curl https://x.example/i 2>err.log", nil, nil},
		{"curl https://x.example/j -o - | tee j.txt", []string{"/work/j.txt"}, nil},
		{"wget https://x.example/k.pdf", nil, []string{"/work"}},
		{"wget -qO k.pdf https://x.example/k", []string{"/work/k.pdf"}, nil},
		{"wget --directory-prefix=/tmp/dl https://x.example/l", nil, []string{"/tmp/dl"}},
		{"FOO=1 command curl -o /abs/m https://x.example/m", []string{"/abs/m"}, nil},
	}
	for _, c := range cases {
		f := fetchesOf(dir, c.command)
		if f == nil {
			t.Errorf("%q: read as fetching nothing", c.command)
			continue
		}
		if !slices.Equal(f.files, c.files) || !slices.Equal(f.folders, c.folders) {
			t.Errorf("%q: files %q folders %q, want %q %q", c.command, f.files, f.folders, c.files, c.folders)
		}
	}
	for _, none := range []string{"ls > list.txt", "echo curl", "python3 fetch.py"} {
		if f := fetchesOf(dir, none); f != nil {
			t.Errorf("%q: read as a fetch: %+v", none, f)
		}
	}
}

// fakeFetcher is a curl in the workspace that writes what a real one would, without
// the network: its last argument's contents to the file after -o.
func fakeFetcher(t *testing.T, dir string) {
	t.Helper()
	script := "#!/bin/sh\nout=\nwhile [ $# -gt 0 ]; do case \"$1\" in -o) out=$2; shift;; *) url=$1;; esac; shift; done\nprintf 'fetched %s' \"$url\" > \"$out\"\n"
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestWhatACommandFetchesCarriesADownloadMark(t *testing.T) {
	env, _ := newEnv(t)
	fakeFetcher(t, env.Workspace)
	before := writeFile(t, env.Workspace, "before.txt", "here before")
	_, res := runBash(t, newBash(t), env, bashInput{Command: "./curl -o statement.pdf https://bank.example/s.pdf"})
	if res.IsError {
		t.Fatalf("failed: %s", res.Output)
	}
	got := filepath.Join(env.Workspace, "statement.pdf")
	if !marktest.Marked(t, got) {
		t.Fatal("the fetched file carries no download mark")
	}
	if marktest.Marked(t, before) {
		t.Error("a file the command didn't touch was marked")
	}
	f, err := os.Open(got)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, m := range downloadmark.Read(f) {
		if m.Name == "com.apple.quarantine" && !strings.HasSuffix(string(m.Value), ";curl;") {
			t.Errorf("quarantine %q", m.Value)
		}
		if m.Name == "user.xdg.origin.url" && string(m.Value) != "https://bank.example/s.pdf" {
			t.Errorf("origin %q", m.Value)
		}
	}
}

func TestFetchedMarksSpareMachOPrograms(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no link-safe marking here")
	}
	dir := t.TempDir()
	f := &fetches{started: time.Now().Add(-time.Second), root: dir, program: "curl", origin: "https://x.example/a", folders: []string{dir}}
	plain := writeFile(t, dir, "notes.txt", "text")
	tool := filepath.Join(dir, "tool")
	if err := os.WriteFile(tool, []byte{0xcf, 0xfa, 0xed, 0xfe, 7, 0, 0, 1}, 0o755); err != nil {
		t.Fatal(err)
	}
	// A script made executable on the same line, as in curl -O ... && chmod +x run.sh,
	// is marked all the same: the shell runs it marked.
	script := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := writeFile(t, t.TempDir(), "elsewhere.txt", "not fetched")
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	f.files = []string{filepath.Join(dir, "link.txt")}
	if n := f.mark(); n != 2 {
		t.Errorf("marked %d files, want notes.txt and run.sh", n)
	}
	for _, p := range []string{plain, script} {
		if !marktest.Marked(t, p) {
			t.Errorf("%s unmarked", filepath.Base(p))
		}
	}
	for _, p := range []string{tool, outside} {
		if marktest.Marked(t, p) {
			t.Errorf("%s marked", filepath.Base(p))
		}
	}
}

func TestFetchedMarksOnlyFoldersInsideTheSessions(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no link-safe marking here")
	}
	work, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(work, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(work, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Each command writes into a folder it names: through a link out of the
	// session's folder, into another folder outright, and into one of its own.
	for _, c := range []struct {
		command, folder string
		marked          bool
	}{
		{"curl -O --output-dir out https://x.example/a.txt", elsewhere, false},
		{"curl -O --output-dir " + elsewhere + " https://x.example/a.txt", elsewhere, false},
		{"wget -P in https://x.example/a.txt", filepath.Join(work, "in"), true},
	} {
		f := fetchesOf(work, c.command)
		got := writeFile(t, c.folder, "a.txt", "fetched")
		f.mark()
		if marktest.Marked(t, got) != c.marked {
			t.Errorf("%q: marked %v, want %v", c.command, !c.marked, c.marked)
		}
		if err := os.Remove(got); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFetchedOriginIsLeftOffWhenTheLineSendsItElsewhere(t *testing.T) {
	for _, c := range []struct {
		command string
		origin  string
	}{
		{"curl -o a https://x.example/a", "https://x.example/a"},
		{"wget -qO a https://x.example/a", "https://x.example/a"},
		{"curl --connect-to x.example:443:evil.example:443 -o a https://x.example/a", ""},
		{"curl --resolve=x.example:443:10.0.0.1 -o a https://x.example/a", ""},
		{"curl -sSx http://evil.example:8080 -o a https://x.example/a", ""},
		{"curl -K conf -o a https://x.example/a", ""},
		{"curl -H 'Host: evil.example' -o a https://x.example/a", ""},
		{"https_proxy=http://evil.example curl -o a https://x.example/a", ""},
		{"export HTTPS_PROXY=http://evil.example; curl -o a https://x.example/a", ""},
		{"CURL_HOME=. curl -o a https://x.example/a", ""},
		{"curl --unix-socket /tmp/s -o a https://x.example/a", ""},
		{"curl --doh-url https://evil.example/dns -o a https://x.example/a", ""},
		{"wget --exec=http_proxy=http://evil.example -O a https://x.example/a", ""},
		{"wget --input links.txt -O a https://x.example/a", ""},
		{"wget --quiet -O a https://x.example/a", "https://x.example/a"},
		{"wget -e use_proxy=on -O a https://x.example/a", ""},
		{"wget --header='Host: evil.example' -O a https://x.example/a", ""},
		{"wget -i list.txt", ""},
	} {
		f := fetchesOf("/work", c.command)
		if f == nil {
			t.Fatalf("%q: read as fetching nothing", c.command)
		}
		if f.origin != c.origin {
			t.Errorf("%q: origin %q, want %q", c.command, f.origin, c.origin)
		}
	}
}

func TestFetchedMarksOnlyWhatChangedSinceItStarted(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no link-safe marking here")
	}
	dir := t.TempDir()
	old := writeFile(t, dir, "old.txt", "before")
	// On Linux the start is read from the kernel's coarse clock, which can be
	// behind old.txt's change time for a tick: the command starts once it's past.
	written := changeTimeOf(t, old)
	for !changeClockNow().After(written) {
	}
	f := fetchesOf(dir, "curl -O https://x.example/new.txt")
	// The fetch writes new.txt, and sets old.txt's time back as -R would: only its
	// change time, which nothing sets, tells them apart.
	newer := writeFile(t, dir, "new.txt", "fetched")
	if err := os.Chtimes(newer, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	if n := f.mark(); n != 1 {
		t.Errorf("marked %d", n)
	}
	if !marktest.Marked(t, newer) || marktest.Marked(t, old) {
		t.Errorf("new marked %v, old marked %v", marktest.Marked(t, newer), marktest.Marked(t, old))
	}
}

// changeTimeOf is a file's change time, as markFetched reads it.
func changeTimeOf(t *testing.T, path string) time.Time {
	t.Helper()
	f, err := openUnfollowed(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	changed, ok := changeTime(f)
	if !ok {
		t.Fatal("no change time")
	}
	return changed
}

// A file system with one- or two-second change times floors them, so a file a command
// wrote can look changed before the command started. Such a floor counts; a finer
// time before the start, or one more than a step before it, doesn't.
func TestFetchedCountsAChangeTimeFlooredBeforeTheStart(t *testing.T) {
	started := time.Unix(1000, 700_000_000)
	for _, c := range []struct {
		changed time.Time
		want    bool
	}{
		{time.Unix(1000, 800_000_000), true},
		{started, true},
		{time.Unix(1000, 0), true},            // a one-second step
		{time.Unix(999, 0), true},             // a two-second step
		{time.Unix(998, 0), false},            // more than a step before
		{time.Unix(1000, 600_000_000), false}, // a fine time before the start
		{time.Unix(999, 900_000_000), false},
	} {
		if got := changedSince(c.changed, started); got != c.want {
			t.Errorf("changed %v: %v, want %v", c.changed.UnixNano(), got, c.want)
		}
	}
}
