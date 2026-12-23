package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// fileDocs is a session's documents over plain text files, previewing edits as
// docs.Service does: the edit is worked out at preview time, and a commit writes
// exactly that, only over the file as it was then.
type fileDocs struct {
	// cells, when set, are what each preview says the edit sets.
	cells []event.DocumentCell
	// refuse, when set, is what each preview comes back with instead.
	refuse    error
	mu        sync.Mutex
	previewed []docwire.CLIRequest
	served    int
	committed int
	discarded int
}

func (d *fileDocs) Serve(_ context.Context, conn io.ReadWriter, _ tools.Env) {
	d.mu.Lock()
	d.served++
	d.mu.Unlock()
	var req docwire.CLIRequest
	if docwire.ReadFrame(conn, &req) == nil {
		_ = docwire.WriteFrame(conn, docwire.CLIReply{Exit: docwire.ExitFailed, Error: "the test's documents don't edit from a command"})
	}
}

func (d *fileDocs) PreviewEdit(_ context.Context, req docwire.CLIRequest, _ tools.Env) (tools.EditPreview, error) {
	d.mu.Lock()
	d.previewed = append(d.previewed, req)
	d.mu.Unlock()
	if d.refuse != nil {
		return nil, d.refuse
	}
	path := filepath.Join(req.Cwd, req.Files[0])
	before, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	after := string(before)
	for _, raw := range req.Edits {
		var e struct{ Find, With string }
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		after = strings.Replace(after, e.Find, e.With, 1)
	}
	return &filePreview{d: d, name: req.Files[0], path: path, before: before, after: []byte(after), cells: d.cells}, nil
}

func (d *fileDocs) counts() (previewed, served, committed, discarded int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.previewed), d.served, d.committed, d.discarded
}

type filePreview struct {
	d             *fileDocs
	name, path    string
	before, after []byte
	cells         []event.DocumentCell
	done          bool
}

func (p *filePreview) Preview() event.DocumentPreview {
	d := event.DocumentPreview{Path: p.name, Before: "before", After: "after", Patch: "- " + string(p.before) + "\n+ " + string(p.after) + "\n", Changes: 1}
	if len(p.cells) > 0 {
		d.Cells, d.Changes = p.cells, len(p.cells)
	}
	return d
}

func (p *filePreview) Commit() (string, error) {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	p.done = true
	if cur, err := os.ReadFile(p.path); err != nil || !bytes.Equal(cur, p.before) {
		return "", errors.New(p.name + " has changed since this edit was shown, so nothing was changed. Make the edit again.")
	}
	if err := os.WriteFile(p.path, p.after, 0o600); err != nil {
		return "", err
	}
	p.d.committed++
	return "Saved " + p.name + ".\n", nil
}

func (p *filePreview) Discard() {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	if !p.done {
		p.done = true
		p.d.discarded++
	}
}

const priceEdit = `{"op":"replace","at":"p1","find":"9.50","with":"12.00"}`

func bashInput(t *testing.T, command string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// docEditBench is a session whose policy asks before bash, over fileDocs, with
// plan.txt in its workspace, that makes one bash call and then finishes.
func docEditBench(t *testing.T, command, rules string) (*bench, *fileDocs, func() error) {
	t.Helper()
	b := newBench(t, reply(call("c1", "bash", bashInput(t, command))), reply(text("done")))
	b.gate = true
	b.file("plan.txt", "price 9.50")
	docs := &fileDocs{}
	s := b.session()
	s.cfg.Policy = policyOf(t, rules)
	s.cfg.Documents = docs
	stop := b.start(s)
	b.say("go")
	return b, docs, stop
}

func (b *bench) plan() string {
	b.t.Helper()
	data, err := os.ReadFile(filepath.Join(b.workspace, "plan.txt"))
	if err != nil {
		b.t.Fatal(err)
	}
	return string(data)
}

// A plain `omni doc edit` from bash is asked about with its change in front of the
// person, and a yes puts in place what was shown: the command itself never runs.
func TestABashDocEditIsAskedAboutWithItsChange(t *testing.T) {
	t.Parallel()
	b, docs, stop := docEditBench(t, "omni doc edit plan.txt --hash sha256:aaa --edit '"+priceEdit+"'", "tool bash * ask")
	req := b.waitForRequest()
	if req.Subject.Document == nil || !strings.Contains(req.Subject.Document.Patch, "+ price 12.00") || req.Subject.Document.Path != "plan.txt" {
		t.Fatalf("the question has no change on it: %+v", req.Subject)
	}
	if got := b.plan(); got != "price 9.50" {
		t.Fatalf("the edit was made before anyone said yes: %q", got)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := b.plan(); got != "price 12.00" {
		t.Fatalf("plan.txt is %q", got)
	}
	previewed, served, committed, _ := docs.counts()
	if previewed != 1 || committed != 1 || served != 0 {
		t.Fatalf("previewed %d, served %d, committed %d", previewed, served, committed)
	}
	got := finalCall(t, b.entries(), "c1")
	if got.Status != event.ToolCompleted || !strings.Contains(string(got.RawOutput), "Saved plan.txt") || !strings.Contains(string(got.RawOutput), `"exitCode":0`) {
		t.Fatalf("%+v %s", got, got.RawOutput)
	}
}

// A no drops the preview and changes nothing.
func TestARejectedBashDocEditChangesNothing(t *testing.T) {
	t.Parallel()
	b, docs, stop := docEditBench(t, "omni doc edit plan.txt --hash sha256:aaa --edit '"+priceEdit+"'", "tool bash * ask")
	req := b.waitForRequest()
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := b.plan(); got != "price 9.50" {
		t.Fatalf("plan.txt is %q", got)
	}
	if _, served, committed, discarded := docs.counts(); committed != 0 || discarded != 1 || served != 0 {
		t.Fatalf("served %d, committed %d, discarded %d", served, committed, discarded)
	}
}

// A document that changes between the question and the yes isn't written over: the
// yes was to a change from what it was.
func TestABashDocEditOfADocumentChangedSinceThePreviewIsRefused(t *testing.T) {
	t.Parallel()
	b, docs, stop := docEditBench(t, "omni doc edit plan.txt --hash sha256:aaa --edit '"+priceEdit+"'", "tool bash * ask")
	req := b.waitForRequest()
	b.file("plan.txt", "price 9.75")
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := b.plan(); got != "price 9.75" {
		t.Fatalf("plan.txt is %q", got)
	}
	if _, served, committed, _ := docs.counts(); committed != 0 || served != 0 {
		t.Fatalf("served %d, committed %d", served, committed)
	}
	got := finalCall(t, b.entries(), "c1")
	if !strings.Contains(string(got.RawOutput), "has changed since this edit was shown") || !strings.Contains(string(got.RawOutput), `"exitCode":2`) {
		t.Fatalf("%+v %s", got, got.RawOutput)
	}
}

// --edits is read once, for the preview: a file of edits changed after the question
// doesn't change what a yes writes.
func TestABashDocEditPinsItsEditsFile(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", bashInput(t, "omni doc edit plan.txt --hash sha256:aaa --edits edits.json"))), reply(text("done")))
	b.gate = true
	b.file("plan.txt", "price 9.50")
	b.file("edits.json", "["+priceEdit+"]")
	docs := &fileDocs{}
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * ask")
	s.cfg.Documents = docs
	stop := b.start(s)
	b.say("go")
	req := b.waitForRequest()
	if req.Subject.Document == nil || !strings.Contains(req.Subject.Document.Patch, "12.00") {
		t.Fatalf("%+v", req.Subject)
	}
	b.file("edits.json", `[{"op":"replace","at":"p1","find":"9.50","with":"0.01"}]`)
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := b.plan(); got != "price 12.00" {
		t.Fatalf("plan.txt is %q, not what was shown", got)
	}
	if previewed, served, _, _ := docs.counts(); previewed != 1 || served != 0 {
		t.Fatalf("previewed %d, served %d", previewed, served)
	}
}

// A line the daemon can't read for certain is asked about as a command, with no
// change, and a yes runs it as one.
func TestABashDocEditItCantReadIsAskedAboutAsACommand(t *testing.T) {
	t.Parallel()
	b, docs, stop := docEditBench(t, "touch ran; omni doc edit plan.txt --hash sha256:aaa --edit '"+priceEdit+"'", "tool bash * ask")
	req := b.waitForRequest()
	if req.Subject.Document != nil {
		t.Fatalf("a compound command got a preview: %+v", req.Subject.Document)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.ran() {
		t.Fatal("the command didn't run")
	}
	if previewed, _, committed, _ := docs.counts(); previewed != 0 || committed != 0 {
		t.Fatalf("previewed %d, committed %d", previewed, committed)
	}
}

// Only a question pays for a preview.
func TestABashDocEditPolicyAllowsIsNotPreviewed(t *testing.T) {
	t.Parallel()
	b, docs, stop := docEditBench(t, "omni doc edit plan.txt --hash sha256:aaa --edit '"+priceEdit+"'", "tool bash * allow")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if len(requestsOn(b.entries())) != 0 {
		t.Fatal("an allow asked someone")
	}
	if previewed, _, _, _ := docs.counts(); previewed != 0 {
		t.Fatalf("previewed %d", previewed)
	}
}

func askedInput(t *testing.T, command string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"command": command, "ask_person": true})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// docEditTaintedBench is a marked session over fileDocs, with plan.txt in its
// workspace, making one bash call that asks for the person, as agents in a marked
// session do for an edit of the person's file.
func docEditTaintedBench(t *testing.T, command func(workspace string) string) (*bench, *fileDocs, func() error) {
	t.Helper()
	return docEditTaintedBenchOf(t, "price 9.50", command)
}

func docEditTaintedBenchOf(t *testing.T, plan string, command func(workspace string) string) (*bench, *fileDocs, func() error) {
	t.Helper()
	return docEditTaintedBenchWith(t, &fileDocs{}, plan, command)
}

func docEditTaintedBenchWith(t *testing.T, docs *fileDocs, plan string, command func(workspace string) string) (*bench, *fileDocs, func() error) {
	t.Helper()
	// The call names the workspace, which only exists once the bench does.
	var (
		mu    sync.Mutex
		input string
		n     int
	)
	b := benchOn(t, replaybackend.Respond(func([]byte) replaybackend.Exchange {
		mu.Lock()
		defer mu.Unlock()
		n++
		if n == 1 {
			return reply(call("c1", "bash", input))
		}
		return reply(text("done"))
	}))
	mu.Lock()
	input = askedInput(t, command(b.workspace))
	mu.Unlock()
	b.gate = true
	b.taint()
	b.file("plan.txt", plan)
	s := b.session()
	s.cfg.Documents = docs
	stop := b.start(s)
	b.say("go")
	return b, docs, stop
}

// The line agents write in a marked session, a cd into the workspace and then the
// edit, is asked about once, with its change in front of the person, and not as a
// command nobody can put in plain words. A yes saves what was shown.
func TestAMarkedSessionsCdDocEditIsAskedWithItsChange(t *testing.T) {
	t.Parallel()
	b, docs, stop := docEditTaintedBench(t, func(ws string) string {
		return "cd " + ws + " && omni doc edit plan.txt --hash sha256:aaa --edit '" + priceEdit + "'"
	})
	req := b.waitForRequest()
	if req.Subject.Document == nil || !strings.Contains(req.Subject.Document.Patch, "+ price 12.00") {
		t.Fatalf("the question has no change on it: %+v", req.Subject)
	}
	if req.Subject.Unasked != 0 {
		t.Fatalf("a previewed edit runs nothing, so nothing unasked is on it: %d", req.Subject.Unasked)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := b.plan(); got != "price 12.00" {
		t.Fatalf("plan.txt is %q", got)
	}
	if previewed, served, committed, _ := docs.counts(); previewed != 1 || committed != 1 || served != 0 {
		t.Fatalf("previewed %d, served %d, committed %d", previewed, served, committed)
	}
	if n := len(requestsOn(b.entries())); n != 1 {
		t.Fatalf("asked %d times", n)
	}
	docs.mu.Lock()
	cwd := docs.previewed[0].Cwd
	docs.mu.Unlock()
	if cwd != b.workspace {
		t.Fatalf("previewed in %q", cwd)
	}
}

// An edit that could never be made isn't put to the person: they'd be asked to
// allow something that then fails. The agent is told what to fix.
func TestAnEditThatCantBeMadeIsntAsked(t *testing.T) {
	t.Parallel()
	b, docs, stop := docEditTaintedBench(t, func(ws string) string {
		return "cd " + ws + " && omni doc edit plan.txt --edit '" + priceEdit + "'"
	})
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if len(requestsOn(entries)) != 0 || b.ran() {
		t.Fatalf("ran = %v:\n%s", b.ran(), dump(entries))
	}
	got := finalCall(t, entries, "c1")
	if got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "--hash") || !strings.Contains(string(got.RawOutput), "Nobody was asked") {
		t.Fatalf("%+v %s", got, got.RawOutput)
	}
	if previewed, _, committed, _ := docs.counts(); previewed != 0 || committed != 0 {
		t.Fatalf("previewed %d, committed %d", previewed, committed)
	}
	if got := b.plan(); got != "price 9.50" {
		t.Fatalf("plan.txt is %q", got)
	}
}

// cannotApply is a refusal of an edit no document could take, as docs.Error is one.
type cannotApply string

func (e cannotApply) Error() string   { return string(e) }
func (cannotApply) CannotApply() bool { return true }

// What omni doc says it can't do, no other tool is looked for, also when it says so
// while working out the change to ask about: that call ends before it runs.
func TestARefusedPreviewStopsTheHuntForAnotherTool(t *testing.T) {
	t.Parallel()
	docs := &fileDocs{refuse: cannotApply("CAN'T BE DONE: a PDF's text. " + tools.DocRefusedMarker)}
	var (
		mu    sync.Mutex
		first string
		n     int
	)
	b := benchOn(t, replaybackend.Respond(func([]byte) replaybackend.Exchange {
		mu.Lock()
		defer mu.Unlock()
		switch n++; n {
		case 1:
			return reply(call("c1", "bash", first))
		case 2:
			return reply(bashCall("c2", `python3 -c 'import sys' ; echo ok > ran`))
		}
		return reply(text("done"))
	}))
	mu.Lock()
	first = askedInput(t, "cd "+b.workspace+" && omni doc edit plan.txt --hash sha256:aaa --edit '"+priceEdit+"'")
	mu.Unlock()
	b.gate = true
	b.taint()
	b.file("plan.txt", "price 9.50")
	s := b.session()
	s.cfg.Documents = docs
	stop := b.start(s)
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if previewed, _, _, _ := docs.counts(); previewed != 1 {
		t.Fatalf("previewed %d times", previewed)
	}
	if len(requestsOn(entries)) != 0 || b.exists("ran") {
		t.Fatalf("the hunt went on:\n%s", dump(entries))
	}
	if got := finalCall(t, entries, "c2"); got.Status != event.ToolFailed {
		t.Fatalf("%+v %s", got, got.RawOutput)
	}
}

// An edit too big for the dialog goes back to the agent with what to split: a
// table's rows, not its command line; and an edit that moves cells, such as an
// inserted column, is steered to one that moves nothing.
func TestAnEditTooBigToShowGoesBackWithWhatToSplit(t *testing.T) {
	t.Parallel()
	edit := func(ws string) string {
		return "cd " + ws + " && omni doc edit plan.txt --hash sha256:aaa --edit '" + priceEdit + "'"
	}
	var cells []event.DocumentCell
	for i := 1; i <= 40; i++ {
		cells = append(cells, event.DocumentCell{Sheet: "Sheet1", Cell: fmt.Sprintf("A%d", i), After: &event.CellValue{Kind: event.CellText, Value: "a value long enough to take a line of the dialog"}})
	}
	long := "price 9.50" + strings.Repeat("\na row long enough to take a line of the dialog to itself", 60)
	for name, c := range map[string]struct {
		docs       *fileDocs
		plan, want string
	}{
		"a table":       {&fileDocs{cells: cells}, "price 9.50", "edits instead, one after another: rows 1 to "},
		"a moving edit": {&fileDocs{}, long, "set its cells after the last one instead of inserting it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, _, stop := docEditTaintedBenchWith(t, c.docs, c.plan, edit)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			entries := b.entries()
			if len(requestsOn(entries)) != 0 {
				t.Fatalf("asked:\n%s", dump(entries))
			}
			got := finalCall(t, entries, "c1")
			if got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), c.want) {
				t.Fatalf("%+v %s", got, got.RawOutput)
			}
			if b.plan() != c.plan {
				t.Fatal("plan.txt changed")
			}
		})
	}
}

// An edit of the person's file is never the unasked lane's, even when it would
// otherwise be a plain command the lane runs: the lane can't write their files, so
// it would only fail, and the person should be asked.
func TestADocEditIsNeverTheUnaskedLanes(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"omni doc edit plan.txt --hash sha256:aaa --edit '" + priceEdit + "'",
		"omni doc new table.xlsx",
	} {
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			b, sb := newLaneBench(t, reply(call("c1", "bash", bashInput(t, line))), reply(text("done")))
			s := b.session()
			stop := b.start(s)
			b.say("go")
			req := b.waitForRequest()
			b.decide(req.ApprovalID, event.RejectOnce)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if unasked, _ := sb.held(); unasked != 0 {
				t.Fatalf("held %d unasked", unasked)
			}
		})
	}
}
