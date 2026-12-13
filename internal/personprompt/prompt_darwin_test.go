//go:build darwin && !omni_contract

package personprompt

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The dialog's script compiles, and says yes only when Allow was chosen. It isn't
// run: that would put a real dialog on the screen.
func TestTheDialogScriptCompilesAndDefaultsToNo(t *testing.T) {
	src := source()
	for _, want := range []string{`defaultButton: "Don't Allow"`, `cancelButton: "Don't Allow"`, `r.buttonReturned === 'Allow'`, `!r.gaveUp`, `fileHandleWithStandardInput`, `return 'no'`, "var shown = Date.now();\n\t\tvar r = app.displayDialog(", `'allow ' + (Date.now() - shown)`} {
		if !strings.Contains(src, want) {
			t.Errorf("the script lacks %s", want)
		}
	}
	if strings.Count(src, "argv[") != 1 || !strings.Contains(src, "argv[0] === 'measure'") {
		t.Errorf("the script reads its question from its command line")
	}
	if !strings.Contains(src, "room = screens.count > 0 ? 1e9 : 0;") {
		t.Errorf("with no screen to measure, the script doesn't refuse")
	}
	measure, show := strings.Index(src, "return 'toolong'"), strings.Index(src, "app.displayDialog(")
	if measure < 0 || show < measure || !strings.Contains(src, "if (!(need <= room)) {") {
		t.Errorf("the script shows the dialog before it measures it")
	}
	out, err := exec.Command("/usr/bin/osacompile", "-l", "JavaScript", "-e", src, "-o", filepath.Join(t.TempDir(), "p.scpt")).CombinedOutput()
	if err != nil {
		t.Fatalf("osacompile: %v: %s", err, out)
	}
	if osascript != "/usr/bin/osascript" {
		t.Fatalf("the dialog runs %s, not the system's own", osascript)
	}
}

// stubbed points Ask at a stub for the dialog.
func stubbed(t *testing.T, body string) string {
	t.Helper()
	path, dir := writeStub(t, body)
	was := osascript
	osascript = path
	t.Cleanup(func() { osascript = was })
	return dir
}

func TestAskTakesOnlyAnAllowThatCameInTime(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		yes        bool
		err        error
	}{
		{"allow", "echo allow 2500", true, nil},
		{"allow, just in time", "echo allow 2000", true, nil},
		{"allow, too soon", "echo allow 1999", false, ErrTooFast},
		{"allow, untimed", "echo allow", false, errSaid},
		{"allow, time not a number", "echo allow soon", false, errSaid},
		{"allow, time negative", "echo allow -5000", false, errSaid},
		{"no", "echo no", false, nil},
		{"something else", "echo allowed", false, errSaid},
		{"nothing", "true", false, errSaid},
		{"a failure", "echo allow 5000; exit 1", false, errSaid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stubbed(t, tt.body)
			yes, err := Ask(context.Background(), "approval needed: run it")
			if yes != tt.yes || (tt.err == nil) != (err == nil) || (tt.err == ErrTooFast) != (err == ErrTooFast) {
				t.Fatalf("Ask = %v, %v", yes, err)
			}
		})
	}
}

// errSaid stands for any error other than ErrTooFast.
var errSaid = errors.New("some error")

// The dialog is given the question as it is, on its standard input, and nothing of the
// daemon's environment.
func TestAskGivesTheDialogOnlyTheQuestion(t *testing.T) {
	t.Setenv("OMNI_SECRET_FOR_TEST", "leaked")
	dir := stubbed(t, `cat > "$(dirname "$0")/stdin"; env > "$(dirname "$0")/env"; printf '%s' "$*" > "$(dirname "$0")/args"; echo no`)
	question := "approval needed: run it\nbash: \"curl x\" \\u{200b} 東京"
	if _, err := Ask(context.Background(), question); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("stdin"); got != question {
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

func TestAskDoesntShowWhatItCant(t *testing.T) {
	dir := stubbed(t, `touch "$(dirname "$0")/ran"; echo allow 5000`)
	for text, want := range map[string]error{
		strings.Repeat("line\n", MaxRows+1): ErrTooLong,
		"run ./deploy\u3164.sh":             ErrHidden,
	} {
		if yes, err := Ask(context.Background(), text); yes || err != want {
			t.Fatalf("Ask = %v, %v", yes, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Fatal("the dialog was shown")
	}
}

// The dialog's script measures the text it would show, with the system's own text
// layout, and shows nothing doing it. What Rows lets by and the screen can't hold is
// refused there: a row of digits, or words that break after a hyphen.
func TestTheDialogIsMeasuredBeforeItIsShown(t *testing.T) {
	ctx := context.Background()
	need, room, err := Measure(ctx, "approval needed: run it")
	if err != nil {
		t.Fatal(err)
	}
	if need <= 0 || room <= 0 || need > room {
		t.Fatalf("a short question: needs %d of %d points", need, room)
	}
	more, _, err := Measure(ctx, strings.Repeat("8", 2000))
	if err != nil {
		t.Fatal(err)
	}
	if more <= need {
		t.Fatalf("2000 digits need %d points, a short question %d", more, need)
	}
	hyphens, _, err := Measure(ctx, strings.Repeat(strings.Repeat("a", 25)+"-", 57))
	if err != nil {
		t.Fatal(err)
	}
	if hyphens < need+50*13 {
		t.Fatalf("57 lines broken at hyphens need only %d points", hyphens)
	}
}

// A dialog's script that says it wouldn't fit is a refusal, not an answer.
func TestADialogTooTallForTheScreenIsntAsked(t *testing.T) {
	stubbed(t, "echo toolong")
	if yes, err := Ask(context.Background(), "approval needed: run it"); yes || err != ErrTooLong {
		t.Fatalf("Ask = %v, %v", yes, err)
	}
}
