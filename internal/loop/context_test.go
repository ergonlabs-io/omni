package loop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func realDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInstructionsRunFromTheRepositoryDownToTheWorkspace(t *testing.T) {
	t.Parallel()
	root := realDir(t)
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "AGENTS.md"), "top rule\n")
	write(t, filepath.Join(root, "CLAUDE.md"), "ignored, AGENTS.md is here\n")
	write(t, filepath.Join(root, "svc", "CLAUDE.md"), "middle rule\n")
	workspace := filepath.Join(root, "svc", "api")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := loadInstructions(workspace, tools.Unconfined{}.CheckRead)
	if err != nil {
		t.Fatal(err)
	}
	top, middle := strings.Index(got.text, "top rule"), strings.Index(got.text, "middle rule")
	if top < 0 || middle < top {
		t.Fatalf("%q", got.text)
	}
	if strings.Contains(got.text, "ignored") {
		t.Fatalf("both files of one directory used: %q", got.text)
	}
	if !strings.Contains(got.text, "svc/CLAUDE.md") {
		t.Fatalf("no source named: %q", got.text)
	}
}

func TestInstructionsOutsideARepositoryStopAtTheWorkspace(t *testing.T) {
	t.Parallel()
	parent := realDir(t)
	write(t, filepath.Join(parent, "AGENTS.md"), "from above\n")
	workspace := filepath.Join(parent, "w")
	write(t, filepath.Join(workspace, "AGENTS.md"), "here\n")
	got, err := loadInstructions(workspace, tools.Unconfined{}.CheckRead)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.text, "from above") || !strings.Contains(got.text, "here") {
		t.Fatalf("%q", got.text)
	}
}

func TestInstructionsAreCutOnALineAndSaySo(t *testing.T) {
	t.Parallel()
	workspace := realDir(t)
	write(t, filepath.Join(workspace, "AGENTS.md"), strings.Repeat("0123456789\n", maxInstructionBytes/5))
	got, err := loadInstructions(workspace, tools.Unconfined{}.CheckRead)
	if err != nil {
		t.Fatal(err)
	}
	if !got.truncated {
		t.Fatal("not marked")
	}
	if len(got.text) > maxInstructionBytes+200 {
		t.Fatalf("%d bytes", len(got.text))
	}
	// The model is told it has half a file, and where the rest is.
	marker := "[cut here at the 32 KB limit: read AGENTS.md with the read tool for the rest]"
	if !strings.HasSuffix(got.text, "0123456789\n\n"+marker) {
		t.Fatalf("cut mid-line, or not marked: %q", got.text[len(got.text)-120:])
	}
}

func TestInstructionFileCantPointOutOfTheProject(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(realDir(t), "secret")
	write(t, outside, "private key\n")
	workspace := realDir(t)
	if err := os.Symlink(outside, filepath.Join(workspace, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	got, err := loadInstructions(workspace, tools.Unconfined{}.CheckRead)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.text, "private key") {
		t.Fatalf("followed a symlink out of the project: %q", got.text)
	}

	write(t, filepath.Join(workspace, "docs", "agents.txt"), "shared rules\n")
	if err := os.Remove(filepath.Join(workspace, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("docs", "agents.txt"), filepath.Join(workspace, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if got, err = loadInstructions(workspace, tools.Unconfined{}.CheckRead); err != nil || !strings.Contains(got.text, "shared rules") {
		t.Fatalf("%q, %v", got.text, err)
	}
}

func systemMessages(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.UserMessage); ok && m.Source == event.SourceSystem {
			out = append(out, m.Content[0].Text)
		}
	}
	return out
}

func TestInstructionsReachTheModelBeforeTheFirstMessage(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("ok")))
	b.file("AGENTS.md", "always use tabs\n")
	if err := b.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.say("go")
	b.complete(1)
	sent := string(b.backend.Requests()[0])
	rule, ask := strings.Index(sent, "always use tabs"), strings.LastIndex(sent, `"go"`)
	if rule < 0 || ask < rule {
		t.Fatalf("%s", sent)
	}
	if _, frozen, _ := strings.Cut(sent, `"system"`); !strings.Contains(frozen, "always use tabs") {
		t.Fatalf("%s", sent)
	}
	if strings.Contains(sent[:strings.Index(sent, `"messages"`)], "always use tabs") {
		t.Fatalf("instructions in the frozen prefix: %s", sent)
	}
}

func TestChangedInstructionsAreSentAgainAndOnlyThen(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("one")), reply(text("two")), reply(text("three")))
	b.file("AGENTS.md", "version one\n")
	b.say("first")
	s := b.session()
	stop := b.start(s)
	b.waitTurns(1)
	b.say("second")
	b.waitTurns(2)
	b.file("AGENTS.md", "version two\n")
	b.say("third")
	b.waitTurns(3)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, m := range systemMessages(b.entries()) {
		if strings.Contains(m, "version") {
			seen = append(seen, m)
		}
	}
	if len(seen) != 2 || !strings.Contains(seen[1], "version two") {
		t.Fatalf("%q", seen)
	}
}

func TestRemovedInstructionsAreWithdrawn(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("one")), reply(text("two")))
	b.file("AGENTS.md", "rule\n")
	b.say("first")
	stop := b.start(b.session())
	b.waitTurns(1)
	if err := os.Remove(filepath.Join(b.workspace, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	b.say("second")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := systemMessages(b.entries()); got[len(got)-1] != noInstructions {
		t.Fatalf("%q", got)
	}
}

func TestInstructionsTheSandboxRefusesAreSkipped(t *testing.T) {
	t.Parallel()
	workspace := realDir(t)
	write(t, filepath.Join(workspace, "AGENTS.md"), "rule\n")
	got, err := loadInstructions(workspace, func(string) error { return errors.New("no") })
	if err != nil || got.text != "" {
		t.Fatalf("%q, %v", got.text, err)
	}
}

// The model is told the date where the person is, not the date in UTC.
func TestTheEnvironmentHasTheLocalDate(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("ok")))
	s := b.session()
	evening := time.Date(2026, 10, 30, 22, 0, 0, 0, time.FixedZone("", -7*60*60))
	s.cfg.Now = func() time.Time { return evening }
	b.say("go")
	stop := b.start(s)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := string(b.backend.Requests()[0]); !strings.Contains(got, "Date: 2026-10-30") {
		t.Fatalf("not the local date: %s", got)
	}
}

// A session whose commands can reach omni doc is steered to it for Office files,
// in the tail, where it costs the frozen prefix nothing.
func TestEnvironmentSteersOfficeFilesToOmniDoc(t *testing.T) {
	t.Parallel()
	with, without := environment("/w", "2026-11-05", "", true, false), environment("/w", "2026-11-05", "", false, false)
	for _, want := range []string{"omni doc", "omni doc new", "omni doc help word", "that is the answer", "python libraries", "worked out a second way"} {
		if !strings.Contains(with, want) {
			t.Errorf("the environment doesn't say %q: %s", want, with)
		}
	}
	if strings.Contains(without, "omni doc") {
		t.Errorf("a session with no documents is told of omni doc: %s", without)
	}
	// Naming the libraries primed models to reach for them.
	if strings.Contains(with, "python-docx") || strings.Contains(with, "openpyxl") {
		t.Errorf("the note names a python library: %s", with)
	}
}

// An eval that measures the second-check sentence drops it and keeps the rest of
// the note word for word.
func TestEnvironmentWithoutTheCheckNote(t *testing.T) {
	t.Parallel()
	with, without := environment("/w", "2026-11-05", "", true, false), environment("/w", "2026-11-05", "", true, true)
	if strings.Contains(without, "second way") || !strings.Contains(without, documentsToolsNote) {
		t.Errorf("no-check environment: %s", without)
	}
	if with != strings.Replace(without, documentsToolsNote, documentsNote, 1) {
		t.Errorf("the two notes differ by more than the check sentence:\n%s\n%s", with, without)
	}
	if environment("/w", "2026-11-05", "", false, true) != environment("/w", "2026-11-05", "", false, false) {
		t.Error("no-check changes a session with no documents")
	}
}

// A session is told where its scratch folder is, and one with none isn't told of one.
func TestEnvironmentNamesTheScratchFolder(t *testing.T) {
	t.Parallel()
	with, without := environment("/w", "2026-11-05", "/s/tmp", false, false), environment("/w", "2026-11-05", "", false, false)
	for _, want := range []string{"Scratch folder: /s/tmp (TMPDIR in bash)", "intermediate versions", "not in the working directory or /tmp", "only finished files they asked for go in it"} {
		if !strings.Contains(with, want) {
			t.Errorf("the environment doesn't say %q: %s", want, with)
		}
	}
	if strings.Contains(without, "Scratch") {
		t.Errorf("a session with no scratch folder is told of one: %s", without)
	}
}

func TestInstructionsPastTheLimitAreNamedNotDropped(t *testing.T) {
	t.Parallel()
	root := realDir(t)
	write(t, filepath.Join(root, ".git", "HEAD"), "ref\n")
	write(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("0123456789\n", maxInstructionBytes/11)+"tail\n")
	write(t, filepath.Join(root, "sub", "AGENTS.md"), "nested rules\n")
	got, err := loadInstructions(filepath.Join(root, "sub"), tools.Unconfined{}.CheckRead)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.text, "Project instructions from sub/AGENTS.md") || !strings.Contains(got.text, "read sub/AGENTS.md") {
		t.Fatalf("the nearer file isn't named as cut: %q", got.text[max(0, len(got.text)-300):])
	}
}

// Asked in words to undo, the model points at the person's own put back, and never
// runs omni's commands for it; it sorts photos by what read gives, not a new tool.
func TestEnvironmentPointsAtPutBack(t *testing.T) {
	env := environment("/w", "2026-11-05", "", false, false)
	for _, want := range []string{`"Put back what this turn changed"`, "Never run omni revert or omni session from bash", "read gives the date taken"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %q in %q", want, env)
		}
	}
}
