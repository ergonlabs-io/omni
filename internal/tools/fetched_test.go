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

func TestFetchedMarksSparePrograms(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no link-safe marking here")
	}
	dir := t.TempDir()
	f := &fetches{started: time.Now().Add(-time.Second), program: "curl", origin: "https://x.example/a", folders: []string{dir}}
	plain := writeFile(t, dir, "notes.txt", "text")
	tool := filepath.Join(dir, "tool")
	if err := os.WriteFile(tool, []byte{0xcf, 0xfa, 0xed, 0xfe, 7, 0, 0, 1}, 0o644); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := writeFile(t, t.TempDir(), "elsewhere.txt", "not fetched")
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	f.files = []string{filepath.Join(dir, "link.txt")}
	if n := f.mark(); n != 1 {
		t.Errorf("marked %d files, want only notes.txt", n)
	}
	if !marktest.Marked(t, plain) {
		t.Error("notes.txt unmarked")
	}
	for _, p := range []string{tool, script, outside} {
		if marktest.Marked(t, p) {
			t.Errorf("%s marked", filepath.Base(p))
		}
	}
}

func TestFetchedMarksOnlyWhatChangedSinceItStarted(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no link-safe marking here")
	}
	dir := t.TempDir()
	old := writeFile(t, dir, "old.txt", "before")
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
