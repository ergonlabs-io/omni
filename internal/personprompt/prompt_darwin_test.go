//go:build darwin && !omni_contract

package personprompt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The dialog's script compiles, and says yes only when Allow was chosen. It isn't
// run: that would put a real dialog on the screen.
func TestTheDialogScriptCompilesAndDefaultsToNo(t *testing.T) {
	src := fmt.Sprintf(script, 100)
	for _, want := range []string{`defaultButton: "Don't Allow"`, `cancelButton: "Don't Allow"`, `r.buttonReturned === 'Allow'`, `!r.gaveUp`, `fileHandleWithStandardInput`, `return 'no'`} {
		if !strings.Contains(src, want) {
			t.Errorf("the script lacks %s", want)
		}
	}
	if strings.Contains(src, "argv[") {
		t.Errorf("the script reads its question from its command line")
	}
	out, err := exec.Command("/usr/bin/osacompile", "-l", "JavaScript", "-e", src, "-o", filepath.Join(t.TempDir(), "p.scpt")).CombinedOutput()
	if err != nil {
		t.Fatalf("osacompile: %v: %s", err, out)
	}
	if osascript != "/usr/bin/osascript" {
		t.Fatalf("the dialog runs %s, not the system's own", osascript)
	}
}

// stubbed points Ask at a stub for the dialog, with a clock that moves by step each
// time it is read.
func stubbed(t *testing.T, body string, step time.Duration) string {
	t.Helper()
	path, dir := writeStub(t, body)
	was, wasClock := osascript, clock
	at := time.Unix(1_000_000, 0)
	osascript, clock = path, func() time.Time { at = at.Add(step); return at }
	t.Cleanup(func() { osascript, clock = was, wasClock })
	return dir
}

func TestAskTakesOnlyAnAllowThatCameInTime(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		step       time.Duration
		yes, err   bool
	}{
		{"allow", "echo allow", 2 * MinRead, true, false},
		{"allow, too soon", "echo allow", MinRead / 2, false, false},
		{"no", "echo no", 2 * MinRead, false, false},
		{"something else", "echo allowed", 2 * MinRead, false, true},
		{"nothing", "true", 2 * MinRead, false, true},
		{"a failure", "echo allow; exit 1", 2 * MinRead, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stubbed(t, tt.body, tt.step)
			yes, err := Ask(context.Background(), "approval needed: run it")
			if yes != tt.yes || (err != nil) != tt.err {
				t.Fatalf("Ask = %v, %v", yes, err)
			}
		})
	}
}

// The dialog is given the question cleaned, on its standard input, and nothing of the
// daemon's environment.
func TestAskGivesTheDialogOnlyTheCleanQuestion(t *testing.T) {
	t.Setenv("OMNI_SECRET_FOR_TEST", "leaked")
	dir := stubbed(t, `cat > "$(dirname "$0")/stdin"; env > "$(dirname "$0")/env"; printf '%s' "$*" > "$(dirname "$0")/args"; echo no`, 2*MinRead)
	if _, err := Ask(context.Background(), "approval needed: run it‮\nbash: \"curl x\""); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("stdin"); got != "approval needed: run it\nbash: \"curl x\"" {
		t.Fatalf("stdin = %q", got)
	}
	for _, line := range strings.Split(strings.TrimSpace(read("env")), "\n") {
		name, _, _ := strings.Cut(line, "=")
		switch name {
		case "PATH", "HOME", "LANG", "PWD", "SHLVL", "_", "OLDPWD":
		default:
			t.Errorf("the dialog was given %s", line)
		}
	}
	if strings.Contains(read("args"), "curl") {
		t.Fatal("the question is on the dialog's command line")
	}
}

func TestAskDoesntShowWhatDoesntFit(t *testing.T) {
	dir := stubbed(t, `touch "$(dirname "$0")/ran"; echo allow`, 2*MinRead)
	yes, err := Ask(context.Background(), strings.Repeat("line\n", maxLines+1))
	if yes || err != ErrTooLong {
		t.Fatalf("Ask = %v, %v", yes, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Fatal("the dialog was shown")
	}
}
