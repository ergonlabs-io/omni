package loop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// Before a call deletes the person's files, the person is asked, with the files
// named. What the turn made itself, and the scratch folder, go without asking.

func (b *bench) exists(name string) bool {
	_, err := os.Lstat(filepath.Join(b.workspace, name))
	return err == nil
}

// deleteAsks are the delete check's questions on the log.
func deleteAsks(entries []event.Entry) []event.ApprovalRequest {
	var out []event.ApprovalRequest
	for _, r := range requestsOn(entries) {
		if strings.Contains(string(r.ApprovalID), "-delete") {
			out = append(out, r)
		}
	}
	return out
}

func TestDeletingThePersonsFileAsksFirst(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("tidy up")
	req := b.waitForRequest()
	if !strings.Contains(string(req.ApprovalID), "-delete") || !strings.Contains(req.Title, `"notes.txt"`) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("notes.txt") {
		t.Fatal("deleted after a no")
	}
	if out := finalCall(t, b.entries(), "c1"); !strings.Contains(string(out.RawOutput), "said no") {
		t.Errorf("the model isn't told: %s", out.RawOutput)
	}
}

func TestAYesLetsTheDeleteRun(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("tidy up")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.exists("notes.txt") {
		t.Fatal("not deleted after a yes")
	}
}

// What the turn made, and the scratch folder, are the agent's own.
func TestTheAgentsOwnFilesGoWithoutAsking(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "echo x > made.txt")),
		reply(bashCall("c2", `rm made.txt; rm -f "$TMPDIR/omni-delete-check-none"`)),
		reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.say("go")
	b.complete(1)
	if asks := deleteAsks(b.entries()); len(asks) != 0 {
		t.Fatalf("asked: %+v", asks)
	}
	if b.exists("made.txt") {
		t.Fatal("not deleted")
	}
}

// A file the turn only renamed is still the person's: its new name is new to the
// turn, but the file isn't.
func TestARenamedFileIsStillThePersons(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "mv notes.txt renamed.txt")),
		reply(bashCall("c2", "rm renamed.txt")),
		reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if req.ToolCallID != "c2" || !strings.Contains(req.Title, `"renamed.txt"`) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("renamed.txt") {
		t.Fatal("deleted")
	}
}

// What deletes files the call doesn't name is asked about as it is.
func TestADeleteThatCantBeReadIsAskedAbout(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "ls | xargs rm")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if !strings.Contains(req.Title, `"xargs rm"`) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("notes.txt") {
		t.Fatal("deleted")
	}
}

// A session with nobody to ask deletes nothing of the person's.
func TestNobodyToAskNoDelete(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	b.say("go")
	b.complete(1)
	if !b.exists("notes.txt") {
		t.Fatal("deleted")
	}
}

// A trash command goes through the trash tool: asked about, then to the Trash.
func TestATrashCommandMovesFilesToTheTrash(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "trash notes.txt Old")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.bin = trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	b.file("notes.txt", "mine\n")
	b.file("Old/a.txt", "a\n")
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if req.Subject.Tool != "trash" || !strings.Contains(req.Title, "Move 2 of your files to the Trash?") || !strings.Contains(req.Title, `"Old/a.txt"`) {
		t.Fatalf("%+v", req)
	}
	// Taking them back is said once they are in the Trash, not before.
	if strings.Contains(req.Title, "back") {
		t.Errorf("the question promises what hasn't happened: %q", req.Title)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.exists("notes.txt") || b.exists("Old") {
		t.Fatal("not moved")
	}
	dir := b.bin.Dir()
	if runtime.GOOS == "linux" {
		dir = filepath.Join(dir, "files")
	}
	names, _ := os.ReadDir(dir)
	var got []string
	for _, n := range names {
		got = append(got, n.Name())
	}
	if !slices.Equal(got, []string{"a.txt", "notes.txt"}) {
		t.Errorf("Trash holds %v", got)
	}
	if out := finalCall(t, b.entries(), "c1"); !strings.Contains(string(out.RawOutput), "take them back from the Trash") {
		t.Errorf("not told they can be taken back: %s", out.RawOutput)
	}
}

// A tainted session's ask already put this call to the person, quoted: one press is
// one yes, and they aren't asked again.
func TestATaintedDeleteIsAskedOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.gate = true
	b.taint()
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("go")
	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if n := len(requestsOn(b.entries())); n != 1 || b.exists("notes.txt") {
		t.Fatalf("%d asks, exists %v", n, b.exists("notes.txt"))
	}
}

// A trash run with other commands is refused before any of it runs, and nobody is
// asked: the agent is told to send trash on its own, which is the plain Trash ask.
// So is a command that names the Trash folder. Nothing reaches any Trash here.
func TestATrashInAChainOrTheTrashFolderIsRefusedBeforeItRuns(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ command, want string }{
		"a chain":          {`cd . && ls -la && trash "notes.txt" && echo ok > ran`, tools.TrashNotAloneRefused},
		"through sh":       {`sh -c 'trash notes.txt' && echo ok > ran`, tools.TrashNotAloneRefused},
		"a flag":           {`trash -v notes.txt`, tools.TrashNotAloneRefused},
		"the Trash itself": {`mkdir -p "$HOME/.Trash" && mv notes.txt ~/.Trash/ && echo ok > ran`, tools.TrashFolderRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, reply(bashCall("c1", c.command)), reply(text("done")))
			b.gate = true
			b.keepCheckpoints()
			b.bin = trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
			b.file("notes.txt", "mine\n")
			b.say("delete notes.txt")
			b.complete(1)
			if reqs := requestsOn(b.entries()); len(reqs) != 0 {
				t.Fatalf("asked: %+v", reqs)
			}
			if !b.exists("notes.txt") || b.exists("ran") {
				t.Fatal("something of it ran")
			}
			out := finalCall(t, b.entries(), "c1")
			if out.Status != event.ToolFailed || !strings.Contains(string(out.RawOutput), "nothing in it ran") || !strings.Contains(string(out.RawOutput), c.want[len(c.want)-40:]) {
				t.Errorf("%s: %s", out.Status, out.RawOutput)
			}
		})
	}
}

// A no to a delete step reaches the agent as a no to that step, with the person's own
// words: "you declined the deletion" is not what they said.
func TestANoToADeleteCarriesThePersonsWords(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "rm notes.txt")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("tidy up")
	req := b.waitForRequest()
	item := event.Item{ID: event.ItemID("answer:" + randomID()), Version: event.Version, Body: event.ApprovalDecision{
		ApprovalID: req.ApprovalID, Decision: event.RejectOnce, By: "phone", Message: "Don't change my Trash folder."}}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		t.Fatal(err)
	}
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	out := string(finalCall(t, b.entries(), "c1").RawOutput)
	for _, want := range []string{"said no to this step", `deleting \"notes.txt\"`, "Don't change my Trash folder.", "don't look for another way"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q isn't in %s", want, out)
		}
	}
}

// A link is named as a link: it is what goes, not the file it leads to.
func TestATrashedLinkIsAskedAboutAsALink(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "trash shortcut")), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.bin = trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	b.file("notes.txt", "mine\n")
	if err := os.Symlink("notes.txt", filepath.Join(b.workspace, "shortcut")); err != nil {
		t.Fatal(err)
	}
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if req.Title != `Move the link "shortcut" to the Trash?` {
		t.Errorf("%q", req.Title)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// A move out of the person's folders in an edit is asked about, as a mv's is.
func TestAnEditMovingAFileOutIsAskedAbout(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	patch := "*** Begin Patch\n*** Update File: notes.txt\n*** Move to: " + filepath.Join(out, "notes.txt") + "\n*** End Patch"
	in, _ := json.Marshal(map[string]string{"patch": patch})
	b := newBench(t, reply(call("c1", "edit", string(in))), reply(text("done")))
	b.gate = true
	b.keepCheckpoints()
	b.file("notes.txt", "mine\n")
	stop := b.start(b.session())
	b.say("go")
	req := b.waitForRequest()
	if !strings.HasPrefix(req.Title, `Delete your file "notes.txt"?`) {
		t.Errorf("%q", req.Title)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.exists("notes.txt") {
		t.Error("moved")
	}
}

// A no nobody gave is "not approved", never "the person said no".
func TestADeleteNoNobodyGaveIsNotThePersons(t *testing.T) {
	t.Parallel()
	err := deleteRefused(event.Expired("a1", event.ReasonSessionStopped), `moving "a.txt" to the Trash`)
	if err == nil || !strings.Contains(err.Error(), "was not approved") || strings.Contains(err.Error(), "person said no") {
		t.Errorf("%v", err)
	}
	err = deleteRefused(event.ApprovalDecision{ApprovalID: "a1", Decision: event.RejectOnce, By: "7:omni-app:x"}, `moving "a.txt" to the Trash`)
	if err == nil || !strings.Contains(err.Error(), "the person said no to this step, moving \"a.txt\" to the Trash") {
		t.Errorf("%v", err)
	}
}

// After omni doc says it can't do something, looking for another program for it is
// refused before it runs, in that turn; the same command is not refused before it.
func TestAfterOmniDocRefusesAHuntForAnotherProgramIsRefused(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", `echo "omni can't do this, and no other tool on this Mac will be used for it."`)),
		reply(bashCall("c2", `pip install python-docx && echo ok > ran`)),
		reply(text("done")))
	b.say("add a pivot table")
	b.complete(1)
	if b.exists("ran") {
		t.Fatal("the hunt ran")
	}
	out := finalCall(t, b.entries(), "c2")
	if out.Status != event.ToolFailed || !strings.Contains(string(out.RawOutput), "no other program is looked for or installed") {
		t.Errorf("%s: %s", out.Status, out.RawOutput)
	}
}

// Reading a help page's list of what can't be done isn't being refused: a script the
// model then runs isn't answered with a refusal that never happened.
func TestReadingOmniDocsHelpIsNotARefusal(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", `echo "CAN'T BE DONE: headers. omni can't do these, and no other tool on this Mac will be used for them: don't install anything."`)),
		reply(bashCall("c2", `python3 -c 'import sys' ; echo ok > ran`)),
		reply(text("done")))
	b.say("add up my list")
	b.complete(1)
	if !b.exists("ran") {
		t.Fatalf("the command was refused: %s", finalCall(t, b.entries(), "c2").RawOutput)
	}
}

// The trash ask is built from what the trash tool judged, not from another look at
// the disk: a file moved out of the folder before the ask, or a folder swapped for a
// link, is still named, as the move would still find it if it came back.
func TestTheTrashAskNamesWhatWasJudged(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.file("Old/a.txt", "a\n")
	b.file("Old/b.txt", "b\n")
	s := b.session()
	raw, _ := json.Marshal(map[string][]string{"paths": {"Old"}})
	tool := edit.JudgeTrash(nil, b.workspace, raw)
	away := t.TempDir()
	if err := os.Rename(filepath.Join(b.workspace, "Old"), filepath.Join(away, "Old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(away, "Old"), filepath.Join(b.workspace, "Old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(away, "Old", "a.txt"), filepath.Join(away, "a.txt")); err != nil {
		t.Fatal(err)
	}
	files, ok := tool.Judged()
	if !ok {
		t.Fatal("nothing judged")
	}
	ask := s.judgedDeletion(context.Background(), files, tools.Env{Workspace: b.workspace})
	if !slices.Equal(ask.files, []string{"Old/a.txt", "Old/b.txt"}) {
		t.Fatalf("asked about %v", ask.files)
	}
	if got := ask.title(); !strings.HasPrefix(got, "Move 2 of your files to the Trash?") {
		t.Errorf("%q", got)
	}
}

// A file named through a spelling of the person's folder that the disk folds and a
// plain comparison doesn't (ſ for s) is still theirs, and is named in the ask.
func TestTheTrashAskNamesAFileSpelledAsTheDiskFolds(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.file("notes.txt", "n\n")
	s := b.session()
	i := strings.LastIndex(b.workspace, "s")
	if i < 0 {
		t.Skip("no s in the working folder's path to spell another way")
	}
	odd := b.workspace[:i] + "ſ" + b.workspace[i+1:]
	var st unix.Stat_t
	if unix.Lstat(odd, &st) != nil {
		t.Skip("this disk doesn't fold ſ to s")
	}
	raw, _ := json.Marshal(map[string][]string{"paths": {filepath.Join(odd, "notes.txt")}})
	files, ok := edit.JudgeTrash(nil, b.workspace, raw).Judged()
	if !ok || len(files) != 1 {
		t.Fatalf("judged %v %v", files, ok)
	}
	ask := s.judgedDeletion(context.Background(), files, tools.Env{Workspace: b.workspace})
	if len(ask.files) != 1 {
		t.Fatalf("asked about %v", ask.files)
	}
}

// An ask that trashes some files and moves others out of the folders says which is
// which, and says that the moved ones come back by putting the turn back.
func TestAMixedDeleteSaysWhichFilesGoWhere(t *testing.T) {
	t.Parallel()
	a := deleteAsk{files: []string{"gone.txt", "moved.txt"}, trash: true, away: map[string]bool{"moved.txt": true}}
	want := "Move 2 of your files to the Trash or out of your folders?\n\"gone.txt\"\n\"moved.txt\" (moved out of your folders)\nPutting this turn back can bring them back."
	if got := a.title(); got != want {
		t.Errorf("%q", got)
	}
}
