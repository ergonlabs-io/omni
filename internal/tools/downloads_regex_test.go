package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// photoCommand is a step a session ran on a person's own photos: its grep pattern has
// a / in brackets, which reads as a glob three folders deep.
const photoCommand = "cd Photos && python3 - <<'EOF'\n" +
	"data=open('IMG_2205.HEIC','rb').read()\n" +
	"print(len(data))\n" +
	"EOF\n" +
	"echo \"--- old scan strings ---\"\n" +
	"strings -n 4 \"old scan.jpg\" | head -40\n" +
	"echo \"--- xmp/comment search ---\"\n" +
	"grep -aoE '20[0-9]{2}[-:/][0-9]{2}[-:/][0-9]{2}[^\"<]*' \"old scan.jpg\" | head"

// A person's own photos, made on this computer, don't mark the session as reading a
// download because a regular expression in the command looks like a deep glob.
func TestARegexWithASlashIsNoDeepGlob(t *testing.T) {
	env, sink := newEnv(t)
	for _, name := range []string{"IMG_2201.jpg", "IMG_2205.HEIC", "old scan.jpg"} {
		writeFile(t, env.Workspace, "Photos/"+name, "not really a photo\n")
	}
	own := func(path string) bool { out, err := Outside(env, path); return err == nil && !out }
	if NamesDownload(env.Workspace, photoCommand, own) {
		t.Fatal("the person's own photos counted as a download")
	}
	runBash(t, newBash(t), env, bashInput{Command: photoCommand})
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatalf("marked: %v", got)
	}

	// A deep glob the shell could expand is still counted, though omni doesn't follow it.
	if err := os.MkdirAll(filepath.Join(env.Workspace, "Photos", "2026-07", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !NamesDownload(env.Workspace, "cat Photos/20[0-9]*/*/*.jpg", own) {
		t.Fatal("a deep glob that could match wasn't counted")
	}
	if !NamesDownload(env.Workspace, "cat Photos/*/*/*.jpg", own) {
		t.Fatal("a deep glob of wildcards wasn't counted")
	}
}

// A pattern Go refuses but the shell takes, such as []d] or [e-], is taken as matching
// any name that starts as it does: here, a download.
func TestAPatternGoRefusesStillFindsADownload(t *testing.T) {
	env, _ := newEnv(t)
	statements(t, env)
	own := func(path string) bool { out, err := Outside(env, path); return err == nil && !out }
	// Bash's own bracket forms, which Go reads differently or refuses, in the file's
	// name and in a folder's.
	for _, command := range []string{"cat statements/[]d]ecember.csv", "cat statements/dec[e-]mber.csv",
		"cat statements/d[!z]cember.csv", "cat statements/d[[:alpha:]]cember.csv",
		"cat statemen[!z]s/december.csv", "cat statemen[[:alpha:]]s/*.csv", "cat []s]tatements/december.csv"} {
		if !NamesDownload(env.Workspace, command, own) {
			t.Errorf("%q: not seen", command)
		}
	}
}

// The mark names the file the command named, or what omni couldn't check, so a
// person, and whoever reads the log, can see why the session was marked.
func TestTheDownloadMarkNamesWhatSetIt(t *testing.T) {
	env, sink := newEnv(t)
	downloaded, _ := statements(t, env)
	runBash(t, newBash(t), env, bashInput{Command: "cat statements/december.csv"})
	reasons := taintReasons(sink.snapshot())
	if len(reasons) != 1 || !strings.HasPrefix(reasons[0], "a file that was downloaded or came by email: ") ||
		!strings.HasSuffix(reasons[0], filepath.Base(downloaded)) {
		t.Fatalf("%q", reasons)
	}

	env, sink = newEnv(t)
	writeFile(t, env.Workspace, "Photos/x.jpg", "x\n")
	runBash(t, newBash(t), env, bashInput{Command: "cat Photos/*/*/*"})
	reasons = taintReasons(sink.snapshot())
	if len(reasons) != 1 || !strings.HasPrefix(reasons[0], "a command omni couldn't check for downloaded files: ") ||
		!strings.Contains(reasons[0], "Photos") {
		t.Fatalf("%q", reasons)
	}
}

func taintReasons(items []event.Item) []string {
	var out []string
	for _, item := range items {
		if t, ok := item.Body.(event.Taint); ok {
			out = append(out, t.Reason)
		}
	}
	return out
}
