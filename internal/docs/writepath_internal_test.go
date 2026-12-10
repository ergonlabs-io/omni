package docs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/project"
)

// The daemon writes a session's documents and drawn pages outside any sandbox,
// so every write path must land only where the session's write check said yes,
// whatever links a command planted in the folder first.

// writeRig is a project the session may write, a folder outside it that it may
// not, and a file there that nothing may change.
type writeRig struct {
	project, outside, victim string
	victimData               []byte
}

func newWriteRig(t *testing.T) *writeRig {
	t.Helper()
	root, err := project.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &writeRig{project: filepath.Join(root, "project"), outside: filepath.Join(root, "outside"), victimData: []byte("not the session's to change")}
	for _, d := range []string{r.project, r.outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.victim = filepath.Join(r.outside, "victim")
	if err := os.WriteFile(r.victim, r.victimData, 0o644); err != nil {
		t.Fatal(err)
	}
	return r
}

// check is the session's write check as the sandbox gives it, by the path's
// letters: the sandbox's own check resolves links, and this one deliberately
// doesn't, so a write that leaves the folder it checked shows here.
func (r *writeRig) check(p string) error {
	if p == r.project || strings.HasPrefix(p, r.project+string(filepath.Separator)) {
		return nil
	}
	return errors.New("not writable")
}

func (r *writeRig) victimUnchanged(t *testing.T) {
	t.Helper()
	got, err := os.ReadFile(r.victim)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, r.victimData) {
		t.Fatalf("the file outside the project was written: %q", got)
	}
}

// drawn is a worker's output holding one drawn page.
func drawn(t *testing.T, name string) (string, []Page) {
	t.Helper()
	from := t.TempDir()
	if err := os.WriteFile(filepath.Join(from, "page-0001.png"), []byte("\x89PNG drawn"), 0o600); err != nil {
		t.Fatal(err)
	}
	return from, []Page{{Page: 1, File: name}}
}

func TestRenderDoesNotWriteThroughAPlantedLink(t *testing.T) {
	r := newWriteRig(t)
	out := filepath.Join(r.project, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.victim, filepath.Join(out, "page-0001.png")); err != nil {
		t.Fatal(err)
	}
	from, pages := drawn(t, "page-0001.png")
	if _, err := writePages(out, from, pages, r.check); err != nil {
		t.Fatal(err)
	}
	r.victimUnchanged(t)
	info, err := os.Lstat(filepath.Join(out, "page-0001.png"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the page isn't a file of its own: %v %v", info, err)
	}
	if got, _ := os.ReadFile(filepath.Join(out, "page-0001.png")); string(got) != "\x89PNG drawn" {
		t.Fatalf("the page holds %q", got)
	}
}

func TestRenderDoesNotFollowALinkedFolderOut(t *testing.T) {
	r := newWriteRig(t)
	out := filepath.Join(r.project, "out")
	if err := os.Symlink(r.outside, out); err != nil {
		t.Fatal(err)
	}
	from, pages := drawn(t, "page-0001.png")
	if _, err := writePages(out, from, pages, r.check); err == nil {
		t.Fatal("pages were drawn into a folder outside the project")
	}
	if _, err := os.Lstat(filepath.Join(r.outside, "page-0001.png")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a page was written outside the project: %v", err)
	}
}

// The folder --out names, and any missing above it, are made where the write check
// says yes: never through a link a command left on the way out of the project.
func TestRenderMakesNoFolderThroughALinkedFolderOut(t *testing.T) {
	r := newWriteRig(t)
	if err := os.Symlink(r.outside, filepath.Join(r.project, "out")); err != nil {
		t.Fatal(err)
	}
	if err := makeFolder(filepath.Join(r.project, "out", "pages", "drawn"), r.check); !errors.Is(err, errRefused) {
		t.Fatalf("a folder was made through the link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.outside, "pages")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a folder was made outside the project: %v", err)
	}
	// Where the session may write, every missing folder is made, and one that is
	// there already is taken as it is.
	inside := filepath.Join(r.project, "renders", "doc", "pages")
	for range 2 {
		if err := makeFolder(inside, r.check); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Lstat(inside); err != nil || !info.IsDir() {
		t.Fatalf("%v %v", info, err)
	}
	// A file where a folder should be isn't made into one.
	if err := os.WriteFile(filepath.Join(r.project, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := makeFolder(filepath.Join(r.project, "file", "pages"), r.check); err == nil {
		t.Fatal("made a folder below a file")
	}
}

func TestRenderRefusesAPageNameThatLeavesItsFolder(t *testing.T) {
	r := newWriteRig(t)
	out := filepath.Join(r.project, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../page-0001.png", "sub/page-0001.png", "..", ".", "", ".hidden.png"} {
		from, pages := drawn(t, name)
		if _, err := writePages(out, from, pages, r.check); err == nil {
			t.Fatalf("a page named %q was written", name)
		}
	}
	if _, err := os.Lstat(filepath.Join(r.project, "page-0001.png")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a page left its folder: %v", err)
	}
}

// saved is a worker's saved document.
func saved(t *testing.T, data string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "saved.docx")
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAnEditOfALinkedDocumentUpdatesTheRealFileAndKeepsTheLink(t *testing.T) {
	r := newWriteRig(t)
	synced := filepath.Join(r.project, "synced")
	if err := os.MkdirAll(synced, 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(synced, "report.docx")
	if err := os.WriteFile(real, []byte("before"), 0o640); err != nil {
		t.Fatal(err)
	}
	tagged := setTestXattr(t, real)
	link := filepath.Join(r.project, "report.docx")
	if err := os.Symlink(filepath.Join("synced", "report.docx"), link); err != nil {
		t.Fatal(err)
	}
	if err := install(saved(t, "after"), link, HashOf([]byte("before")), "", r.check); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", info, err)
	}
	if got, _ := os.ReadFile(real); string(got) != "after" {
		t.Fatalf("the real file holds %q", got)
	}
	if info, _ := os.Stat(real); info.Mode().Perm() != 0o640 {
		t.Fatalf("the real file's mode is %v", info.Mode().Perm())
	}
	if tagged && !hasTestXattr(t, real) {
		t.Fatal("the file's extended attributes were dropped")
	}
	left, _ := os.ReadDir(synced)
	if len(left) != 1 {
		t.Fatalf("the folder holds %v", left)
	}
}

func TestAnEditDoesNotFollowALinkOutOfTheProject(t *testing.T) {
	r := newWriteRig(t)
	link := filepath.Join(r.project, "report.docx")
	if err := os.Symlink(r.victim, link); err != nil {
		t.Fatal(err)
	}
	if err := install(saved(t, "after"), link, "", "", r.check); err == nil {
		t.Fatal("an edit was saved through a link out of the project")
	}
	r.victimUnchanged(t)
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", info, err)
	}
}

func TestAnEditIntoALinkedFolderOutOfTheProjectIsRefused(t *testing.T) {
	r := newWriteRig(t)
	if err := os.Symlink(r.outside, filepath.Join(r.project, "out")); err != nil {
		t.Fatal(err)
	}
	if err := install(saved(t, "after"), filepath.Join(r.project, "out", "new.docx"), absent, "", r.check); err == nil {
		t.Fatal("an edit was saved into a folder outside the project")
	}
	if _, err := os.Lstat(filepath.Join(r.outside, "new.docx")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a file was made outside the project: %v", err)
	}
}

func TestACommitAsksTheWriteCheckAgain(t *testing.T) {
	r := newWriteRig(t)
	target := filepath.Join(r.project, "report.docx")
	if err := os.WriteFile(target, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	res := &Result{Dir: out, Saved: filepath.Join(out, "saved.docx"), SavedHash: HashOf([]byte("after"))}
	if err := os.WriteFile(res.Saved, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	allowed := true
	check := func(p string) error {
		if !allowed {
			return errors.New("the folder's grant was taken back")
		}
		return r.check(p)
	}
	p := &editPreview{j: &editJob{file: target, target: target, res: res, check: check}, want: HashOf([]byte("before"))}
	p.doc.After = res.SavedHash
	// The person answers after the session lost its write grant.
	allowed = false
	if _, err := p.Commit(); err == nil {
		t.Fatal("the edit was put in place after the session lost its write grant")
	}
	if got, _ := os.ReadFile(target); string(got) != "before" {
		t.Fatalf("the document holds %q", got)
	}
}

func TestAnInterruptedSaveLeavesNoOldTempFiles(t *testing.T) {
	r := newWriteRig(t)
	target := filepath.Join(r.project, "report.docx")
	if err := os.WriteFile(target, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(r.project, ".report.docx.omni-111")
	fresh := filepath.Join(r.project, ".report.docx.omni-222")
	other := filepath.Join(r.project, ".other.docx.omni-333")
	for _, p := range []string{old, fresh, other} {
		if err := os.WriteFile(p, []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{old, other} {
		if err := os.Chtimes(p, long, long); err != nil {
			t.Fatal(err)
		}
	}
	if err := install(saved(t, "after"), target, HashOf([]byte("before")), "", r.check); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an old temp file of this document was left: %v", err)
	}
	for _, p := range []string{fresh, other} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("%s was removed: %v", filepath.Base(p), err)
		}
	}
}
