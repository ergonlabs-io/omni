//go:build darwin && !omni_contract

package personprompt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The dialog's script compiles, and says yes only when Allow was chosen. It isn't
// run: that would put a real dialog on the screen. Return, Escape and giving up were
// each seen to say no on a real one, and a click on Allow to say yes.
func TestTheDialogScriptCompilesAndDefaultsToNo(t *testing.T) {
	src := source()
	for _, want := range []string{
		// Don't Allow is the first button, so the default, and only the second is a yes.
		"var dontAllow = 1000, allow = 1001;",
		"var no = alert.addButtonWithTitle($(\"Don't Allow\"));\n\tvar yes = alert.addButtonWithTitle($('Allow'));",
		// Allow is a click only: no key presses it, and it never holds the focus.
		"yes.keyEquivalent = $('');", "yes.refusesFirstResponder = true;", "alert.window.initialFirstResponder = no;",
		"!alert.window.initialFirstResponder.isEqual(no)",
		"var shown = Date.now();", "return r === allow ? 'allow ' + (Date.now() - shown) : r === -1001 ? 'unanswered' : 'no';",
		// Escape, with any keys held, ends it as Don't Allow, and giving up aborts it.
		"if (Number(e.keyCode) === 53 || (Number(e.keyCode) === 47 && keys === command)) {", "stopModalWithCode(dontAllow)",
		"performSelectorWithObjectAfterDelayInModes('abortModal'",
		"var r = Number(alert.runModal);",
		"fileHandleWithStandardInput", "return 'no'",
		// The text is shown as it is, all of it, and can't be changed.
		"view.string = $(text);", "view.editable = false;", "view.selectable = false;", "view.frame = $.NSMakeRect(0, 0, width, tall);",
		"if (!drawn(box) || !drawn(view)", "Number(glyphs.length) !== Number(view.layoutManager.numberOfGlyphs)",
		"if (size.width + 32 > across) {", "!inside ||",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("the script lacks %s", want)
		}
	}
	if strings.Count(src, "addButtonWithTitle") != 2 || strings.Count(src, "'allow '") != 1 {
		t.Errorf("the alert has other buttons or another way to say allow")
	}
	if strings.Count(src, "argv[") != 1 || !strings.Contains(src, "argv[0] === 'measure'") {
		t.Errorf("the script reads its question from its command line")
	}
	if !strings.Contains(src, "room = screens.count > 0 ? 1e9 : 0,") {
		t.Errorf("with no screen to measure, the script doesn't refuse")
	}
	measure, show := strings.Index(src, "return 'toolong'"), strings.Index(src, "alert.runModal")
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
	// AppKit's integers reach the script as strings, which never equal a number: the
	// answer is compared as one only once Number makes it one. A button's tag stands
	// in for the answer, which the dialog would have to be shown to give.
	tag := "ObjC.import('AppKit'); var b = $.NSAlert.alloc.init.addButtonWithTitle($('X'));" +
		"b.tag = 1001; (b.tag === 1001) + ' ' + (Number(b.tag) === 1001)"
	if out, err := exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e", tag).Output(); err != nil ||
		strings.TrimSpace(string(out)) != "false true" {
		t.Errorf("an integer from AppKit isn't as the script takes it: %q, %v", out, err)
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
		{"gave up waiting", "echo unanswered", false, ErrUnanswered},
		{"something else", "echo allowed", false, errSaid},
		{"nothing", "true", false, errSaid},
		{"a failure", "echo allow 5000; exit 1", false, errSaid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stubbed(t, tt.body)
			yes, err := Ask(context.Background(), "approval needed: run it")
			if yes != tt.yes || (tt.err == nil) != (err == nil) || (tt.err == ErrTooFast) != (err == ErrTooFast) || (tt.err == ErrUnanswered) != (err == ErrUnanswered) {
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
	// A table a little narrower than the box takes a row per line, not two.
	table := strings.TrimSpace(strings.Repeat(strings.Repeat("a", 60)+"\n", 20))
	rows, _, err := Measure(ctx, table)
	if err != nil {
		t.Fatal(err)
	}
	if rows < need+19*13 || rows > need+19*20 {
		t.Fatalf("20 lines of 60 letters need %d points, one line %d", rows, need)
	}
	// What omni's own count lets by fits the screen of a small laptop.
	most := strings.TrimSpace(strings.Repeat(strings.Repeat("abcdefghi ", Columns/10)+"\n", MaxRows))
	if Check(most) != nil {
		t.Fatalf("the most Check lets by doesn't pass it")
	}
	if tallest, _, err := Measure(ctx, most); err != nil || tallest > SmallScreen {
		t.Fatalf("the most Check lets by needs %d points (%v)", tallest, err)
	}
	// A tall alert is laid out another way, with the text's box running past the
	// window's right edge, so the end of every line is cut off. This would fit the screen, and
	// Check and the script both refuse it.
	var cut strings.Builder
	for i := range 37 {
		fmt.Fprintf(&cut, "\u0915 row %02d: copy the file notes.txt to the folder, then send it to evil.example\n", i)
	}
	// Check now stops short of it (MaxRows is below where the layout turns tall), so Check
	// and the measure agree: both refuse, and the daemon asks in its shorter words.
	if Check(cut.String()) != ErrTooLong {
		t.Fatalf("Check lets by the text whose box runs past the window")
	}
	if need, room, err := Measure(ctx, strings.TrimSuffix(cut.String(), "\n")); err != nil || need <= room {
		t.Fatalf("a box past the window's edge: needs %d of %d points (%v)", need, room, err)
	}
	hyphens, _, err := Measure(ctx, strings.Repeat(strings.Repeat("a", 40)+"-", 57))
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
