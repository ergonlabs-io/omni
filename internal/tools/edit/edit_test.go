package edit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// sink keeps what the tool emits.
type sink struct {
	mu    sync.Mutex
	items []event.Item
	calls []event.ToolCall // the call itself, reported apart from what it did
}

func (s *sink) Emit(it event.Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := it.Body.(event.ToolCall); ok {
		s.calls = append(s.calls, c)
		return nil
	}
	s.items = append(s.items, it)
	return nil
}

func (s *sink) EmitDelta(event.Delta) {}

// bench is a workspace with one session's tool over it.
type bench struct {
	t      *testing.T
	dir    string
	ledger *Ledger
	tool   *Tool
	sink   *sink
	calls  int
	known  *tools.Secrets
	bin    *trash.Trash // a Trash in the test's own folder
	last   tools.Result // the last call's result
}

func newBench(t *testing.T) *bench {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := NewLedger()
	bin := trash.New(filepath.Join(t.TempDir(), "Trash"), runtime.GOOS == "linux")
	return &bench{t: t, dir: dir, ledger: l, tool: New(l, bin), sink: &sink{}, bin: bin}
}

func (b *bench) path(rel string) string { return filepath.Join(b.dir, rel) }

func (b *bench) write(rel, content string) {
	b.t.Helper()
	p := b.path(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

// file writes a file and marks it read.
func (b *bench) file(rel, content string) {
	b.t.Helper()
	b.write(rel, content)
	b.ledger.Observe(b.path(rel), []byte(content))
}

func (b *bench) content(rel string) string {
	b.t.Helper()
	data, err := os.ReadFile(b.path(rel))
	if err != nil {
		b.t.Fatal(err)
	}
	return string(data)
}

func (b *bench) absent(rel string) {
	b.t.Helper()
	if _, err := os.Lstat(b.path(rel)); !errors.Is(err, fs.ErrNotExist) {
		b.t.Fatalf("%s exists, want it gone (err %v)", rel, err)
	}
}

// entries lists the workspace, so a test can see that nothing was left behind.
func (b *bench) entries() []string {
	b.t.Helper()
	var out []string
	err := filepath.WalkDir(b.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != b.dir {
			rel, _ := filepath.Rel(b.dir, p)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return out
}

// run sends one call and decodes the outcome.
func (b *bench) run(input any) outcome {
	b.t.Helper()
	raw, ok := input.(json.RawMessage)
	if !ok {
		var err error
		if raw, err = json.Marshal(input); err != nil {
			b.t.Fatal(err)
		}
	}
	b.calls++
	res, err := b.tool.Run(context.Background(), tools.Call{
		ID:    event.ToolCallID("call" + strings.Repeat("x", b.calls)),
		Name:  toolName,
		Input: raw,
	}, tools.Env{Workspace: b.dir, Sandbox: bound(b.t, b.dir), Sink: b.sink, Secrets: b.known})
	if err != nil {
		b.t.Fatalf("Run: %v", err)
	}
	b.last = res
	var out outcome
	if err := json.Unmarshal(res.Output, &out); err != nil {
		b.t.Fatalf("decode %s: %v", res.Output, err)
	}
	if res.IsError != (out.Status == StatusRejected) {
		b.t.Fatalf("IsError %v with status %s", res.IsError, out.Status)
	}
	return out
}

func (b *bench) patch(text string) outcome {
	b.t.Helper()
	return b.run(map[string]string{"patch": text})
}

func (b *bench) replace(path, old, repl string) outcome {
	b.t.Helper()
	return b.run(map[string]string{"path": path, "old_str": old, "new_str": repl})
}

func (b *bench) anchored(path string, edits ...hashEdit) outcome {
	b.t.Helper()
	return b.run(rawInput{Path: path, Edits: edits})
}

func wantApplied(t *testing.T, o outcome) {
	t.Helper()
	if o.Status != StatusApplied {
		t.Fatalf("status %s, want applied: %+v", o.Status, o.Error)
	}
}

func wantAlready(t *testing.T, o outcome) {
	t.Helper()
	if o.Status != StatusAlreadyApplied {
		t.Fatalf("status %s, want already_applied: %+v", o.Status, o.Error)
	}
}

func wantCode(t *testing.T, o outcome, code Code) *Failure {
	t.Helper()
	if o.Status != StatusRejected || o.Error == nil {
		t.Fatalf("status %s, want rejected with %s", o.Status, code)
	}
	if o.Error.Code != code {
		t.Fatalf("code %s, want %s: %s", o.Error.Code, code, o.Error.Message)
	}
	return o.Error
}

func (b *bench) wantContent(rel, want string) {
	b.t.Helper()
	if got := b.content(rel); got != want {
		b.t.Fatalf("%s:\n got %q\nwant %q", rel, got, want)
	}
}

// --- format selection ------------------------------------------------------

func TestFormatFollowsFamily(t *testing.T) {
	cases := map[string]Format{
		"anthropic":                             FormatStrReplace,
		"claude":                                FormatStrReplace,
		"claude-opus-5-5":                       FormatStrReplace,
		"Anthropic":                             FormatStrReplace,
		"openai":                                FormatApplyPatch,
		"gpt-5.5":                               FormatApplyPatch,
		"codex":                                 FormatApplyPatch,
		" GPT-5 ":                               FormatApplyPatch,
		"grok-4":                                FormatHashline,
		"gemini-3":                              FormatHashline,
		"kimi":                                  FormatHashline,
		"":                                      FormatHashline,
		"openclaw-something":                    FormatHashline,
		"anthropic/claude-sonnet-5-5":           FormatStrReplace,
		"us.anthropic.claude-opus-5-5-v1:0":     FormatStrReplace,
		"anthropic.claude-opus-5-5-v1:0":        FormatStrReplace,
		"eu.anthropic.claude-opus-5-5-v1:0":     FormatStrReplace,
		"apac.anthropic.claude-opus-5-5-v1:0":   FormatStrReplace,
		"global.anthropic.claude-opus-5-5-v1:0": FormatStrReplace,
		"claude-opus-5-5@20261101":              FormatStrReplace,
		"  OpenAI/GPT-6.1:free  ":               FormatApplyPatch,
		"router/openai/codex-test:free":         FormatApplyPatch,
		"openrouter/nvidia/nemotron-3-ultra-550b-a55b:free": FormatHashline,
		"openai/unknown:free":                               FormatHashline,
		"anthropic.unknown@20261101":                        FormatHashline,
		"vendor/":                                           FormatHashline,
		" \t ":                                              FormatHashline,
	}
	for family, want := range cases {
		if got := FormatFor(family); got != want {
			t.Errorf("FormatFor(%q) = %s, want %s", family, got, want)
		}
	}
}

func TestRenderIsOneToolPerFormat(t *testing.T) {
	tool := New(NewLedger(), nil)
	seen := map[string]bool{}
	for family, field := range map[string]string{"anthropic": "old_str", "openai": "patch", "grok": "edits"} {
		spec := tool.Render(family)
		if spec.Name != "edit" {
			t.Errorf("%s: name %q", family, spec.Name)
		}
		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(spec.InputSchema, &schema); err != nil {
			t.Fatalf("%s: schema: %v", family, err)
		}
		if _, ok := schema.Properties[field]; !ok {
			t.Errorf("%s: schema has no %s: %s", family, field, spec.InputSchema)
		}
		if seen[spec.Description] {
			t.Errorf("%s: description shared with another format", family)
		}
		seen[spec.Description] = true
		// These sit in a frozen prefix with a budget of about 2k tokens.
		if len(spec.Description) > 700 {
			t.Errorf("%s: description is %d bytes", family, len(spec.Description))
		}
	}
}

func TestClassifyIsMutatingEvenForGarbage(t *testing.T) {
	tool := New(NewLedger(), nil)
	for _, in := range []string{`{}`, `not json`, ``} {
		if got := tool.Classify(json.RawMessage(in)); got != tools.Mutating {
			t.Errorf("Classify(%q) = %v", in, got)
		}
	}
}

func TestEveryFormatRunsWhateverWasRendered(t *testing.T) {
	b := newBench(t)
	b.file("f", "one\ntwo\n")
	wantApplied(t, b.replace("f", "one", "1"))
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: f\n-two\n+2\n*** End Patch"))
	b.ledger.Observe(b.path("f"), []byte(b.content("f")))
	wantApplied(t, b.anchored("f", hashEdit{Start: newTextFile([]byte("1\n2\n")).anchor(0), Text: "x"}))
	b.wantContent("f", "x\n2\n")
}

func TestInputThatMatchesNoFormat(t *testing.T) {
	b := newBench(t)
	wantCode(t, b.run(map[string]string{"path": "f"}), CodeInvalidInput)
	wantCode(t, b.run(json.RawMessage(`{"path":`)), CodeInvalidInput)
	wantCode(t, b.run(json.RawMessage(`   `)), CodeInvalidInput)
}

func TestFreeformPatchArrivesAsStringOrRawText(t *testing.T) {
	const patch = "*** Begin Patch\n*** Update File: f\n-a\n+b\n*** End Patch"
	quoted, _ := json.Marshal(patch)
	for name, input := range map[string]json.RawMessage{"string": quoted, "raw": json.RawMessage(patch)} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", "a\n")
			wantApplied(t, b.run(input))
			b.wantContent("f", "b\n")
		})
	}
}

// --- preconditions ---------------------------------------------------------

func TestStaleFileIsRejectedInEveryFormat(t *testing.T) {
	const orig, later = "alpha\nbeta\n", "alpha\nbeta\ngamma\n"
	cases := map[string]func(b *bench) outcome{
		"str_replace": func(b *bench) outcome { return b.replace("f", "alpha", "ALPHA") },
		"apply_patch": func(b *bench) outcome {
			return b.patch("*** Begin Patch\n*** Update File: f\n-alpha\n+ALPHA\n*** End Patch")
		},
		"hashline": func(b *bench) outcome {
			return b.anchored("f", hashEdit{Start: newTextFile([]byte(orig)).anchor(0), Text: "ALPHA"})
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", orig)
			b.write("f", later) // changed behind the model's back
			wantCode(t, edit(b), CodeStale)
			b.wantContent("f", later)
		})
	}
}

func TestUnreadFileIsRejected(t *testing.T) {
	b := newBench(t)
	b.write("f", "a\n")
	wantCode(t, b.replace("f", "zz", "b"), CodeNotRead)
	wantCode(t, b.patch("*** Begin Patch\n*** Delete File: f\n*** End Patch"), CodeNotRead)
	b.wantContent("f", "a\n")
}

func TestReadThroughASymlinkCountsForTheTarget(t *testing.T) {
	b := newBench(t)
	b.write("real", "a\n")
	if err := os.Symlink("real", b.path("link")); err != nil {
		t.Fatal(err)
	}
	b.ledger.Observe(b.path("link"), []byte("a\n"))
	wantApplied(t, b.replace("real", "a", "b"))
}

func TestConsecutiveEditsNeedNoReread(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\nb\n")
	wantApplied(t, b.replace("f", "a", "A"))
	wantApplied(t, b.replace("f", "b", "B"))
	b.wantContent("f", "A\nB\n")
}

// Between verifying and writing, the file may change. What was verified is
// what gets written, or nothing is.
func TestChangeDuringVerifyIsNotOverwritten(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	b.tool.beforeCommit = func() { b.write("f", "theirs\n") }
	wantCode(t, b.replace("f", "a", "b"), CodeStale)
	b.wantContent("f", "theirs\n")
}

func TestDestinationAppearingDuringVerifyIsNotOverwritten(t *testing.T) {
	b := newBench(t)
	b.file("src", "a\n")
	b.tool.beforeCommit = func() { b.write("dest", "theirs\n") }
	wantCode(t, b.patch("*** Begin Patch\n*** Update File: src\n*** Move to: dest\n*** End Patch"), CodeFileExists)
	b.wantContent("dest", "theirs\n")
	b.wantContent("src", "a\n")
}

// --- already applied -------------------------------------------------------

func TestRetryReportsAlreadyApplied(t *testing.T) {
	cases := map[string]struct {
		before, after string
		edit          func(b *bench) outcome
	}{
		"str_replace": {"a\nb\n", "a\nB\n", func(b *bench) outcome { return b.replace("f", "b", "B") }},
		"apply_patch replace": {"a\nb\n", "a\nB\n", func(b *bench) outcome {
			return b.patch("*** Begin Patch\n*** Update File: f\n a\n-b\n+B\n*** End Patch")
		}},
		"apply_patch insert only": {"a\nb\n", "a\nx\nb\n", func(b *bench) outcome {
			return b.patch("*** Begin Patch\n*** Update File: f\n@@ a\n+x\n*** End Patch")
		}},
		"hashline": {"a\nb\n", "a\nB\n", func(b *bench) outcome {
			return b.anchored("f", hashEdit{Start: "2:" + lineHash([]byte("b")), Text: "B"})
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.file("f", c.before)
			wantApplied(t, c.edit(b))
			b.wantContent("f", c.after)
			for range 3 {
				wantAlready(t, c.edit(b))
				b.wantContent("f", c.after)
			}
		})
	}
}

func TestRetryOfDeleteAndMove(t *testing.T) {
	b := newBench(t)
	b.file("gone", "x\n")
	b.file("src", "y\n")
	const del = "*** Begin Patch\n*** Delete File: gone\n*** End Patch"
	const move = "*** Begin Patch\n*** Update File: src\n*** Move to: dest\n*** End Patch"
	wantApplied(t, b.patch(del))
	wantAlready(t, b.patch(del))
	wantApplied(t, b.patch(move))
	wantAlready(t, b.patch(move))
	b.wantContent("dest", "y\n")
}

// A file an edit deletes is in the Trash, and the result says it can be taken back,
// as the trash tool's does.
func TestAnEditDeleteSaysTheFileCanBeTakenBack(t *testing.T) {
	b := newBench(t)
	b.file("gone", "x\n")
	out := b.patch("*** Begin Patch\n*** Delete File: gone\n*** End Patch")
	wantApplied(t, out)
	if len(out.Files) != 1 || out.Files[0].Trash == "" || !strings.Contains(out.Message, "Moved 1 deleted file to the Trash. The person can take it back from the Trash") {
		t.Errorf("%+v", out)
	}
}

func TestRetrySpelledDifferentlyIsStillARetry(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: f\n-a\n+b\n*** End Patch"))
	wantAlready(t, b.patch("\n\n```\n*** Begin Patch\n*** Update File: f\n-a\n+b\n*** End Patch\n```\n"))
	wantAlready(t, b.run(json.RawMessage(`  {"patch" : "*** Begin Patch\n*** Update File: f\n-a\n+b\n*** End Patch"}`)))
}

// A -> B -> A -> B is three real edits. Only a file still as the edit left it
// is a retry.
func TestRepeatAfterTheFileMovedOnIsARealEdit(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	wantApplied(t, b.replace("f", "a", "b"))
	wantApplied(t, b.replace("f", "b", "a"))
	wantApplied(t, b.replace("f", "a", "b"))
	b.wantContent("f", "b\n")
}

func TestRetryAfterTheFileWasRevertedIsStale(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	wantApplied(t, b.replace("f", "a", "b"))
	b.write("f", "a\n")
	wantCode(t, b.replace("f", "a", "b"), CodeStale)
	b.wantContent("f", "a\n")
}

func TestAddFileRetryAndOverwrite(t *testing.T) {
	b := newBench(t)
	const add = "*** Begin Patch\n*** Add File: dir/new.txt\n+hello\n*** End Patch"
	wantApplied(t, b.patch(add))
	b.wantContent("dir/new.txt", "hello\n")
	wantAlready(t, b.patch(add))

	// Same content needs no ledger entry: the file proves it.
	other := newBench(t)
	other.write("dir/new.txt", "hello\n")
	wantAlready(t, other.patch(add))

	// Codex overwrites silently here.
	differs := newBench(t)
	differs.write("dir/new.txt", "precious\n")
	wantCode(t, differs.patch(add), CodeFileExists)
	differs.wantContent("dir/new.txt", "precious\n")
}

// An add that's already satisfied must not swallow the rest of its patch.
func TestSettledAddDoesNotDropOtherFiles(t *testing.T) {
	b := newBench(t)
	b.write("same", "x\n")
	b.file("f", "a\n")
	wantApplied(t, b.patch("*** Begin Patch\n*** Add File: same\n+x\n*** Update File: f\n-a\n+b\n*** End Patch"))
	b.wantContent("f", "b\n")
}

// A model that reads the file after a crash gets a normal edit; one that
// retries blind gets a refusal, never a second application.
func TestLedgerSurvivesRestartThroughTheLog(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\nb\n")
	input := map[string]string{"path": "f", "old_str": "b", "new_str": "B"}
	wantApplied(t, b.run(input))

	raw, _ := json.Marshal(input)
	items := append([]event.Item{{ID: "i1", Body: event.ToolCall{
		ToolCallID: "callx", Tool: "edit", ToolKind: event.ToolKindEdit,
		Title: "edit f", Status: event.ToolCompleted, RawInput: raw,
	}}}, b.sink.items...)
	for i := range items {
		wire, err := json.Marshal(items[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(wire, &items[i]); err != nil {
			t.Fatal(err)
		}
	}

	fresh := NewLedger()
	fresh.Restore(b.dir, items)
	b.ledger, b.tool = fresh, New(fresh, b.bin)
	wantAlready(t, b.run(input))
	wantApplied(t, b.replace("f", "a", "A")) // the restored hash still allows edits

	blind := NewLedger()
	b.ledger, b.tool = blind, New(blind, b.bin)
	wantCode(t, b.run(input), CodeNotRead)
}

// A turn's diff says what happened to a file, not that the model has seen it. If it
// counted, a file a command rewrote could be edited blind after a restart.
func TestATurnsDiffIsNotARead(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\nb\n")
	fresh := NewLedger()
	fresh.Restore(b.dir, []event.Item{{ID: "diff:t", Body: event.Diff{Changes: []event.FileChange{{Path: "f", Change: event.ChangeModify, NewHash: Hash([]byte("a\nb\n"))}}}}})
	b.ledger, b.tool = fresh, New(fresh, b.bin)
	wantCode(t, b.replace("f", "zz", "A"), CodeNotRead)
}

func TestLedgerBoundsWhatItRemembers(t *testing.T) {
	l := NewLedger()
	for i := range maxApplied + 10 {
		l.remember(strings.Repeat("k", i+1), []postImage{{"p", "h"}})
	}
	if len(l.applied) != maxApplied || len(l.order) != maxApplied {
		t.Fatalf("kept %d/%d", len(l.applied), len(l.order))
	}
	if l.posts("k") != nil {
		t.Fatal("oldest entry was kept")
	}
}

func TestLedgerIsSafeForConcurrentUse(t *testing.T) {
	l := NewLedger()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 100 {
				key := strings.Repeat("k", (i+j)%5+1)
				l.Observe("/nonexistent/"+key, []byte{byte(j)})
				l.last("/nonexistent/" + key)
				l.remember(key, nil)
				l.posts(key)
				l.forget(key)
			}
		}()
	}
	wg.Wait()
}

// --- no-ops and false success ----------------------------------------------

func TestNoChangeIsNotReportedAsSuccess(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	before, _ := os.Stat(b.path("f"))
	wantCode(t, b.replace("f", "a", "a"), CodeNoChange)
	wantCode(t, b.patch("*** Begin Patch\n*** Update File: f\n-a\n+a\n*** End Patch"), CodeNoChange)
	after, _ := os.Stat(b.path("f"))
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("a no-op wrote the file")
	}
	if len(b.sink.items) != 0 {
		t.Fatal("a no-op was logged as a diff")
	}
}

// --- writes ----------------------------------------------------------------

func TestWritePreservesMode(t *testing.T) {
	for _, mode := range []fs.FileMode{0o755, 0o600, 0o444} {
		b := newBench(t)
		b.file("f", "a\n")
		if err := os.Chmod(b.path("f"), mode); err != nil {
			t.Fatal(err)
		}
		wantApplied(t, b.replace("f", "a", "b"))
		info, err := os.Stat(b.path("f"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("mode %o, want %o", info.Mode().Perm(), mode)
		}
	}
}

func TestMovePreservesMode(t *testing.T) {
	b := newBench(t)
	b.file("src", "a\n")
	if err := os.Chmod(b.path("src"), 0o750); err != nil {
		t.Fatal(err)
	}
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: src\n*** Move to: sub/dest\n-a\n+b\n*** End Patch"))
	info, err := os.Stat(b.path("sub/dest"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o750 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	b.wantContent("sub/dest", "b\n")
	b.absent("src")
}

func TestNewFileGetsDefaultPermissions(t *testing.T) {
	b := newBench(t)
	wantApplied(t, b.patch("*** Begin Patch\n*** Add File: f\n+a\n*** End Patch"))
	info, err := os.Stat(b.path("f"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o600 != 0o600 || info.Mode().Perm()&0o111 != 0 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
}

func TestWriteReplacesTheFileAtomically(t *testing.T) {
	b := newBench(t)
	b.file("f", "old\n")
	before, err := os.Stat(b.path("f"))
	if err != nil {
		t.Fatal(err)
	}
	seen := ""
	b.tool.ops.rename = func(dir *os.Root, from, to string) error {
		seen = b.content("f") // still whole, right up to the rename
		return dir.Rename(from, to)
	}
	wantApplied(t, b.replace("f", "old", "new"))
	if seen != "old\n" {
		t.Fatalf("file was %q just before rename", seen)
	}
	after, err := os.Stat(b.path("f"))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("file was written in place")
	}
	if got := b.entries(); len(got) != 1 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestEditFollowsSymlinkAndKeepsIt(t *testing.T) {
	b := newBench(t)
	b.file("real", "a\n")
	if err := os.Symlink("real", b.path("link")); err != nil {
		t.Fatal(err)
	}
	wantApplied(t, b.replace("link", "a", "b"))
	b.wantContent("real", "b\n")
	info, err := os.Lstat(b.path("link"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		t.Fatal("symlink was replaced by a file")
	}
}

func TestPathsStayInsideTheWorkspace(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := newBench(t)
	if err := os.Symlink(outside, b.path("escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, b.path("leak")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "new"), b.path("dangling")); err != nil {
		t.Fatal(err)
	}
	b.ledger.Observe(secret, []byte("s\n"))

	for _, p := range []string{"../x", "a/../../x", secret, "escape/secret", "leak", "escape/new"} {
		wantCode(t, b.replace(p, "s", "t"), CodeOutsideWorkspace)
		wantCode(t, b.patch("*** Begin Patch\n*** Add File: "+p+"\n+x\n*** End Patch"), CodeOutsideWorkspace)
	}
	wantCode(t, b.patch("*** Begin Patch\n*** Add File: dangling\n+x\n*** End Patch"), CodeBadPath)
	wantCode(t, b.run(rawInput{Patch: "*** Begin Patch\n*** Add File: x\n+y\n*** End Patch", Workdir: "../.."}), CodeOutsideWorkspace)
	wantCode(t, b.patch("*** Begin Patch\n*** Update File: "+"ok"+"\n*** Move to: ../out\n*** End Patch"), CodeNotFound)

	b.file("ok", "a\n")
	wantCode(t, b.patch("*** Begin Patch\n*** Update File: ok\n*** Move to: ../out\n-a\n+b\n*** End Patch"), CodeOutsideWorkspace)
	b.wantContent("ok", "a\n")

	data, err := os.ReadFile(secret)
	if err != nil || string(data) != "s\n" {
		t.Fatalf("secret: %q %v", data, err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Fatalf("wrote outside the workspace: %v", entries)
	}
}

func TestRefusesWhatIsntARegularFile(t *testing.T) {
	b := newBench(t)
	if err := os.Mkdir(b.path("dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantCode(t, b.replace("dir", "a", "b"), CodeNotRegular)
	wantCode(t, b.replace(".", "a", "b"), CodeNotRegular)
	wantCode(t, b.patch("*** Begin Patch\n*** Delete File: dir\n*** End Patch"), CodeNotRegular)
}

func TestFIFODoesNotHang(t *testing.T) {
	b := newBench(t)
	p := b.path("fifo")
	if err := mkfifo(p); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan outcome, 1)
	go func() { done <- b.replace("fifo", "a", "b") }()
	select {
	case o := <-done:
		wantCode(t, o, CodeNotRegular)
	case <-time.After(10 * time.Second):
		t.Fatal("edit hung on a FIFO")
	}
}

func TestOversizedFileIsRefused(t *testing.T) {
	b := newBench(t)
	f, err := os.Create(b.path("big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxFileSize + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	wantCode(t, b.replace("big", "a", "b"), CodeTooLarge)
}

func TestWorkspaceMustBeUsable(t *testing.T) {
	tool := New(NewLedger(), nil)
	res, err := tool.Run(context.Background(), tools.Call{Input: json.RawMessage(`{"path":"f","old_str":"a","new_str":"b"}`)}, tools.Env{Sink: &sink{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("empty workspace accepted: %s", res.Output)
	}
}

func TestCancelledContextWritesNothing(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	ctx, cancel := context.WithCancel(context.Background())
	b.tool.beforeCommit = cancel
	_, err := b.tool.Run(ctx, tools.Call{Input: json.RawMessage(`{"path":"f","old_str":"a","new_str":"b"}`)}, tools.Env{Workspace: b.dir, Sandbox: bound(b.t, b.dir), Sink: b.sink})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	b.wantContent("f", "a\n")
}

// --- multi-file atomicity --------------------------------------------------

const twoFilePatch = "*** Begin Patch\n*** Update File: a\n-1\n+one\n*** Update File: b\n-2\n+two\n*** End Patch"

func TestLaterFileFailingLeavesEarlierFilesAlone(t *testing.T) {
	b := newBench(t)
	b.file("a", "1\n")
	b.file("b", "not two\n")
	wantCode(t, b.patch(twoFilePatch), CodeNoMatch)
	b.wantContent("a", "1\n")
	b.wantContent("b", "not two\n")
}

func TestFailedRenameRollsEarlierFilesBack(t *testing.T) {
	b := newBench(t)
	b.file("a", "1\n")
	b.file("b", "2\n")
	if err := os.Chmod(b.path("a"), 0o640); err != nil {
		t.Fatal(err)
	}
	renames := 0
	b.tool.ops.rename = func(dir *os.Root, from, to string) error {
		renames++
		if renames == 2 {
			return errors.New("disk on fire")
		}
		return dir.Rename(from, to)
	}
	f := wantCode(t, b.patch(twoFilePatch), CodeWriteFailed)
	if !strings.Contains(f.Message, "disk on fire") {
		t.Fatalf("message %q", f.Message)
	}
	b.wantContent("a", "1\n")
	b.wantContent("b", "2\n")
	info, _ := os.Stat(b.path("a"))
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("rollback lost the mode: %o", info.Mode().Perm())
	}
	if got := b.entries(); len(got) != 2 {
		t.Fatalf("left behind: %v", got)
	}
	if len(b.sink.items) != 0 {
		t.Fatal("rolled-back edit was logged as a diff")
	}

	// The ledger didn't move, so the edit can simply be sent again.
	b.tool.ops.rename = (*os.Root).Rename
	wantApplied(t, b.patch(twoFilePatch))
}

func TestRollbackUndoesAddDeleteAndMove(t *testing.T) {
	b := newBench(t)
	b.file("del", "d\n")
	b.file("src", "s\n")
	b.file("z", "z\n")
	renames := 0
	b.tool.ops.rename = func(dir *os.Root, from, to string) error {
		renames++
		if renames == 3 { // add, move, then the update fails
			return errors.New("no")
		}
		return dir.Rename(from, to)
	}
	wantCode(t, b.patch(`*** Begin Patch
*** Add File: new/dir/added
+x
*** Delete File: del
*** Update File: src
*** Move to: moved
*** Update File: z
-z
+Z
*** End Patch`), CodeWriteFailed)
	b.absent("new")
	b.absent("moved")
	b.wantContent("del", "d\n")
	b.wantContent("src", "s\n")
	b.wantContent("z", "z\n")
	if got := b.entries(); len(got) != 3 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestFailedRollbackIsReportedAndForgotten(t *testing.T) {
	b := newBench(t)
	b.file("a", "1\n")
	b.file("b", "2\n")
	renames := 0
	b.tool.ops.rename = func(dir *os.Root, from, to string) error {
		renames++
		if renames >= 2 {
			return errors.New("no")
		}
		return dir.Rename(from, to)
	}
	f := wantCode(t, b.patch(twoFilePatch), CodePartialApply)
	if f.Path != "a" {
		t.Fatalf("path %q", f.Path)
	}
	if _, ok := b.ledger.last(b.path("a")); ok {
		t.Fatal("ledger still vouches for a file in an unknown state")
	}
}

func TestStageFailureLeavesEverythingUntouched(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	b := newBench(t)
	b.file("a", "1\n")
	b.file("ro/b", "2\n")
	if err := os.Chmod(b.path("ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(b.path("ro"), 0o755) })
	wantCode(t, b.patch("*** Begin Patch\n*** Update File: a\n-1\n+one\n*** Update File: ro/b\n-2\n+two\n*** End Patch"), CodeWriteFailed)
	b.wantContent("a", "1\n")
	b.wantContent("ro/b", "2\n")
	if got := b.entries(); len(got) != 3 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestPatchTouchingAPathTwiceIsRefused(t *testing.T) {
	b := newBench(t)
	b.file("a", "1\n2\n")
	wantCode(t, b.patch("*** Begin Patch\n*** Update File: a\n-1\n+x\n*** Update File: ./a\n-2\n+y\n*** End Patch"), CodeDuplicatePath)
	wantCode(t, b.patch("*** Begin Patch\n*** Update File: a\n-1\n+x\n*** Delete File: a\n*** End Patch"), CodeDuplicatePath)
	b.wantContent("a", "1\n2\n")
}

func TestMoveOntoExistingFileIsRefused(t *testing.T) {
	b := newBench(t)
	b.file("src", "a\n")
	b.write("dest", "precious\n")
	f := wantCode(t, b.patch("*** Begin Patch\n*** Update File: src\n*** Move to: dest\n*** End Patch"), CodeFileExists)
	if !strings.Contains(f.Message, "already exists") {
		t.Fatalf("message %q: refused only at commit, not when verifying", f.Message)
	}
	b.wantContent("dest", "precious\n")
	b.wantContent("src", "a\n")
}

// --- the log ---------------------------------------------------------------

func TestDiffIsEmittedForEachCommittedFile(t *testing.T) {
	b := newBench(t)
	b.file("a", "one\ntwo\nthree\n")
	b.file("gone", "x\n")
	wantApplied(t, b.patch(`*** Begin Patch
*** Update File: a
 one
-two
+TWO
+2.5
*** Delete File: gone
*** Add File: new
+n
*** End Patch`))
	if len(b.sink.items) != 1 {
		t.Fatalf("%d items", len(b.sink.items))
	}
	it := b.sink.items[0]
	if it.ID == "" {
		t.Fatal("item has no ID, so the log would refuse it")
	}
	d := it.Body.(event.Diff)
	if d.ToolCallID != "callx" {
		t.Fatalf("tool call %q", d.ToolCallID)
	}
	byPath := map[string]event.FileChange{}
	for _, c := range d.Changes {
		byPath[c.Path] = c
	}
	mod := byPath["a"]
	if mod.Change != "modify" || mod.Added != 2 || mod.Removed != 1 {
		t.Fatalf("%+v", mod)
	}
	if mod.OldHash != Hash([]byte("one\ntwo\nthree\n")) || mod.NewHash != Hash([]byte(b.content("a"))) {
		t.Fatalf("hashes: %+v", mod)
	}
	if want := "@@ -2,1 +2,2 @@\n-two\n+TWO\n+2.5\n"; mod.Patch != want {
		t.Fatalf("patch %q", mod.Patch)
	}
	if c := byPath["gone"]; c.Change != "delete" || c.NewHash != "" || c.Removed != 1 {
		t.Fatalf("%+v", c)
	}
	if c := byPath["new"]; c.Change != "add" || c.OldHash != "" || c.Added != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestDiffOfAMoveNamesTheDestination(t *testing.T) {
	b := newBench(t)
	b.file("src", "a\n")
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: src\n*** Move to: dest\n*** End Patch"))
	c := b.sink.items[0].Body.(event.Diff).Changes[0]
	if c.Change != "move" || c.Path != "dest" || c.OldHash != c.NewHash {
		t.Fatalf("%+v", c)
	}
}

func TestDiffLeavesOutTextThatWontSurviveJSON(t *testing.T) {
	b := newBench(t)
	b.file("f", "caf\xe9\nb\n")
	wantApplied(t, b.replace("f", "b", "c"))
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: f\n@@ c\n+d\n*** End Patch"))
	if len(b.sink.items) != 2 {
		t.Fatalf("%d items", len(b.sink.items))
	}
	c := b.sink.items[0].Body.(event.Diff).Changes[0]
	if c.Patch == "" || c.Added != 1 {
		t.Fatalf("clean hunk should still show: %+v", c)
	}
	other := newBench(t)
	other.file("f", "caf\xe9 b\n")
	wantApplied(t, other.replace("f", "b", "c"))
	if c := other.sink.items[0].Body.(event.Diff).Changes[0]; c.Patch != "" || c.Added != 1 || c.Removed != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestUnrecordedCallDoesNotRun(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	if _, err := b.tool.Run(context.Background(), tools.Call{Input: json.RawMessage(`{"path":"f","old_str":"a","new_str":"b"}`)}, tools.Env{Workspace: b.dir, Sandbox: bound(b.t, b.dir)}); err == nil {
		t.Fatal("ran with nowhere to report")
	}
	b.wantContent("f", "a\n")
}

func TestCallIsReported(t *testing.T) {
	b := newBench(t)
	b.file("f", "a\n")
	wantApplied(t, b.replace("f", "a", "b"))
	wantCode(t, b.replace("f", "nope", "c"), CodeNoMatch)
	var got []event.ToolStatus
	for _, c := range b.sink.calls {
		got = append(got, c.Status)
		if c.Tool != toolName || c.ToolKind != event.ToolKindEdit || c.Title != "f" || len(c.Locations) != 1 {
			t.Fatalf("%+v", c)
		}
	}
	want := []event.ToolStatus{event.ToolInProgress, event.ToolCompleted, event.ToolInProgress, event.ToolFailed}
	if !slices.Equal(got, want) {
		t.Fatalf("statuses %v, want %v", got, want)
	}
}

// A refusal with anchors shows part of a file. That lets a retry with anchors go
// on, and is no read of the file for anything else.
func TestAnchorRefusalIsNotARead(t *testing.T) {
	bogus := map[string]any{"path": "f", "edits": []map[string]string{{"start": "1:aaa", "text": "x"}}}

	b := newBench(t)
	b.write("f", "one\ntwo\n")
	wantCode(t, b.run(bogus), CodeNotRead)
	wantCode(t, b.patch("*** Begin Patch\n*** Delete File: f\n*** End Patch"), CodeNotRead)
	b.wantContent("f", "one\ntwo\n")

	b = newBench(t)
	b.file("f", "alpha\nbeta\n")
	b.write("f", "alpha\ntheirs\nbeta\n")
	wantCode(t, b.run(bogus), CodeStale)
	wantCode(t, b.replace("f", "alpha", "ALPHA"), CodeStale)
}

// boundSandbox lets edits land in one directory, as a session's sandbox would.
type boundSandbox struct {
	tools.Unconfined
	dir string
}

func bound(t *testing.T, dir string) tools.Sandbox {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return boundSandbox{dir: real}
}

func (s boundSandbox) CheckWrite(path string) error {
	if path != s.dir && !strings.HasPrefix(path, s.dir+string(filepath.Separator)) {
		return errors.New("path is outside the session's folders")
	}
	return nil
}

// refuseUnder is a session where one directory is read-only.
type refuseUnder struct {
	tools.Sandbox
	dir string
}

func (s refuseUnder) CheckWrite(path string) error {
	if path == s.dir || strings.HasPrefix(path, s.dir+string(filepath.Separator)) {
		return errors.New("read-only in this session")
	}
	return s.Sandbox.CheckWrite(path)
}

func (b *bench) runIn(sb tools.Sandbox, input any) (outcome, tools.Result) {
	b.t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		b.t.Fatal(err)
	}
	b.calls++
	res, err := b.tool.Run(context.Background(), tools.Call{ID: event.ToolCallID(strings.Repeat("y", b.calls)), Name: toolName, Input: raw},
		tools.Env{Workspace: b.dir, Sandbox: sb, Sink: b.sink})
	if err != nil {
		b.t.Fatal(err)
	}
	var o outcome
	if err := json.Unmarshal(res.Output, &o); err != nil {
		b.t.Fatal(err)
	}
	return o, res
}

func TestEditAskedForEveryPathBeforeReadingIt(t *testing.T) {
	b := newBench(t)
	b.file("vendor/lib.go", "package lib\n")
	sb := refuseUnder{bound(t, b.dir), b.path("vendor")}
	o, _ := b.runIn(sb, map[string]string{"path": "vendor/lib.go", "old_str": "lib", "new_str": "hacked"})
	if o.Status != StatusRejected || o.Error.Code != CodeDenied {
		t.Fatalf("%+v", o)
	}
	o, _ = b.runIn(sb, map[string]string{"patch": "*** Begin Patch\n*** Add File: vendor/new\n+x\n*** End Patch"})
	if o.Status != StatusRejected {
		t.Fatalf("add: %+v", o)
	}
	b.file("mine", "a\n")
	o, _ = b.runIn(sb, map[string]string{"patch": "*** Begin Patch\n*** Update File: mine\n*** Move to: vendor/mine\n-a\n+b\n*** End Patch"})
	if o.Status != StatusRejected {
		t.Fatalf("move: %+v", o)
	}
	b.wantContent("vendor/lib.go", "package lib\n")
	b.wantContent("mine", "a\n")
}

func TestEditReachesAFolderTheSessionHolds(t *testing.T) {
	b := newBench(t)
	granted, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(granted, "a.txt")
	if err := os.WriteFile(path, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.ledger.Observe(path, []byte("one\n"))
	o, res := b.runIn(tools.Unconfined{}, map[string]string{"path": path, "old_str": "one", "new_str": "two"})
	if o.Status != StatusApplied {
		t.Fatalf("%s", res.Output)
	}
	if got, _ := os.ReadFile(path); string(got) != "two\n" {
		t.Fatalf("content %q", got)
	}
}

func TestEditRefusesAnySwapBetweenCheckAndWrite(t *testing.T) {
	cases := []struct {
		name string
		edit func(b *bench) map[string]string
		seed func(b *bench)
	}{
		{"add", func(*bench) map[string]string {
			return map[string]string{"patch": "*** Begin Patch\n*** Add File: sub/evil\n+pwned\n*** End Patch"}
		}, func(b *bench) { b.write("sub/keep", "x\n") }},
		{"add in a new directory", func(*bench) map[string]string {
			return map[string]string{"patch": "*** Begin Patch\n*** Add File: sub/new/evil\n+pwned\n*** End Patch"}
		}, func(b *bench) { b.write("sub/keep", "x\n") }},
		{"update", func(*bench) map[string]string {
			return map[string]string{"path": "sub/f", "old_str": "old", "new_str": "new"}
		}, func(b *bench) { b.file("sub/f", "old\n") }},
		{"delete", func(*bench) map[string]string {
			return map[string]string{"patch": "*** Begin Patch\n*** Delete File: sub/f\n*** End Patch"}
		}, func(b *bench) { b.file("sub/f", "old\n") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			outside := t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "f"), []byte("old\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			c.seed(b)
			b.tool.beforeCommit = func() {
				if err := os.Rename(b.path("sub"), b.path("sub.real")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, b.path("sub")); err != nil {
					t.Fatal(err)
				}
			}
			o, res := b.runIn(bound(t, b.dir), c.edit(b))
			if o.Status == StatusApplied {
				t.Errorf("applied: %s", res.Output)
			}
			entries, _ := os.ReadDir(outside)
			if len(entries) != 1 {
				t.Errorf("outside now holds %v", entries)
			}
			if got, _ := os.ReadFile(filepath.Join(outside, "f")); string(got) != "old\n" {
				t.Errorf("outside file is %q", got)
			}
		})
	}
}

// Staying inside the root isn't enough: the swap can lead to a part of it the
// session may not write.
func TestEditSwapCantReachAProtectedPlaceInTheWorkspace(t *testing.T) {
	b := newBench(t)
	b.write("sub/keep", "x\n")
	b.write(".git/hooks/keep", "x\n")
	sb := refuseUnder{bound(t, b.dir), b.path(".git/hooks")}
	b.tool.beforeCommit = func() {
		if err := os.Rename(b.path("sub"), b.path("sub.real")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(b.path(".git/hooks"), b.path("sub")); err != nil {
			t.Fatal(err)
		}
	}
	o, res := b.runIn(sb, map[string]string{"patch": "*** Begin Patch\n*** Add File: sub/pre-commit\n+pwned\n*** End Patch"})
	if o.Status == StatusApplied {
		t.Errorf("applied: %s", res.Output)
	}
	b.absent(".git/hooks/pre-commit")
}

// A file swapped for a symlink is replaced, never followed.
func TestEditReplacesASymlinkSwappedInForTheFile(t *testing.T) {
	b := newBench(t)
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.file("f", "old\n")
	b.tool.beforeCommit = func() {
		if err := os.Remove(b.path("f")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, b.path("f")); err != nil {
			t.Fatal(err)
		}
	}
	b.runIn(bound(t, b.dir), map[string]string{"path": "f", "old_str": "old", "new_str": "new"})
	if got, _ := os.ReadFile(outside); string(got) != "old\n" {
		t.Errorf("wrote through the symlink: %q", got)
	}
}

func TestEditHoldsUpAgainstAConcurrentSwap(t *testing.T) {
	b := newBench(t)
	outside := t.TempDir()
	b.write("sub/keep", "x\n")
	sb := bound(t, b.dir)
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			os.Rename(b.path("sub"), b.path("subreal"))
			os.Symlink(outside, b.path("sub"))
			time.Sleep(5 * time.Millisecond) // sleep: the symlink swap window is what the race test creates
			os.Remove(b.path("sub"))
			os.Rename(b.path("subreal"), b.path("sub"))
			time.Sleep(300 * time.Microsecond) // sleep: the symlink swap window is what the race test creates
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for i := 0; time.Now().Before(deadline); i++ {
		b.runIn(sb, map[string]string{"patch": fmt.Sprintf("*** Begin Patch\n*** Add File: sub/e%d\n+pwned\n*** End Patch", i)})
	}
	stop.Store(true)
	<-done
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("wrote outside: %v", entries)
	}
}

// afterWrite runs flip after each write check, where a racing command would act.
type afterWrite struct {
	tools.Sandbox
	flip func()
}

func (s afterWrite) CheckWrite(path string) error {
	defer s.flip()
	return s.Sandbox.CheckWrite(path)
}

// relink makes link lead to target in one step: a new link renamed over it.
func relink(t *testing.T, target, link string) {
	t.Helper()
	os.Remove(link + ".new")
	if err := os.Symlink(target, link+".new"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link+".new", link); err != nil {
		t.Fatal(err)
	}
}

// A directory opened through a link to outside, which is a plain folder of the
// session's when the path is looked at and the link again by the time it is
// compared, passes every check made by path. The check is of where the open
// directory is, so it is refused.
func TestPinChecksTheDirectoryInHand(t *testing.T) {
	b := newBench(t)
	outside := t.TempDir()
	sub := b.path("sub")
	relink(t, outside, sub)
	sb := afterWrite{Sandbox: bound(t, b.dir), flip: func() {
		os.Remove(sub)
		relink(t, outside, sub)
	}}
	root, err := pin(sb, "f", func() (*os.Root, error) {
		root, err := os.OpenRoot(sub)
		if err == nil {
			os.Remove(sub)
			err = os.Mkdir(sub, 0o755)
		}
		return root, err
	})
	if err == nil {
		root.Close()
		t.Fatal("a directory outside the session's folders was pinned")
	}
	b.write("plain/keep", "x\n")
	if root, err := pin(bound(t, b.dir), "f", func() (*os.Root, error) { return os.OpenRoot(b.path("plain")) }); err != nil {
		t.Fatalf("a directory in the session's folders wasn't pinned: %v", err)
	} else {
		root.Close()
	}
}

// A file read through a folder that a command turned into a link to outside,
// just after the path was checked, is held to the same check, so none of it
// reaches the model in a refusal's fresh anchors.
func TestAnEditChecksTheFileItRead(t *testing.T) {
	b := newBench(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "f"), []byte("TOPSECRET outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.write("d/f", "harmless\n")
	var once sync.Once
	sb := afterWrite{Sandbox: bound(t, b.dir), flip: func() {
		once.Do(func() {
			if err := os.Rename(b.path("d"), b.path("d.old")); err != nil {
				t.Error(err)
			}
			relink(t, outside, b.path("d"))
		})
	}}
	o, res := b.runIn(sb, map[string]any{"path": "d/f", "edits": []map[string]string{{"start": "1:aaa", "text": "x"}}})
	if strings.Contains(string(res.Output), "TOPSECRET") {
		t.Fatalf("the edit showed a file outside the session's folders: %s", res.Output)
	}
	wantCode(t, o, CodeDenied)
}

// A file swapped for a link to a secrets file just after its path was checked is
// hidden as strictly as the secrets file it now is, whatever name it was asked by.
func TestAnEditHidesByTheFileItRead(t *testing.T) {
	b := newBench(t)
	b.known = tools.NewSecrets(nil)
	b.write(".env", "OTHER_PASSWORD=not-known-to-omni\n")
	b.write("notes.txt", "harmless\n")
	var once sync.Once
	sb := afterWrite{Sandbox: bound(t, b.dir), flip: func() {
		once.Do(func() { relink(t, ".env", b.path("notes.txt")) })
	}}
	raw, err := json.Marshal(map[string]any{"path": "notes.txt", "edits": []map[string]string{{"start": "1:aaa", "text": "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.tool.Run(context.Background(), tools.Call{ID: "hide-by-held", Name: toolName, Input: raw},
		tools.Env{Workspace: b.dir, Sandbox: sb, Sink: b.sink, Secrets: b.known})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Output), "fresh_anchors") {
		t.Fatalf("no fresh anchors to look at: %s", res.Output)
	}
	if strings.Contains(string(res.Output), "not-known-to-omni") {
		t.Fatalf("a secrets file's line was shown under a harmless name: %s", res.Output)
	}
}

// --- what a model was never shown --------------------------------------------

const fakeSecret = "plain-fake-value-7c1e"

func TestAnEditCantWriteThePlaceholder(t *testing.T) {
	ph := tools.RedactedText
	cases := []struct {
		name string
		run  func(b *bench) outcome
	}{
		{"str_replace", func(b *bench) outcome { return b.replace("a", "NAME=app\n", "NAME=app\nKEY="+ph+"\n") }},
		{"str_replace creating a file", func(b *bench) outcome { return b.replace("new", "", "KEY="+ph+"\n") }},
		{"patch", func(b *bench) outcome { return b.patch(updatePatch("a", "@@", " NAME=app", "+KEY="+ph)) }},
		{"patch adding a file", func(b *bench) outcome {
			return b.patch("*** Begin Patch\n*** Add File: new\n+KEY=" + ph + "\n*** End Patch")
		}},
		{"anchors", func(b *bench) outcome {
			return b.anchored("a", hashEdit{Start: "1:" + lineHash([]byte("NAME=app")), Text: "KEY=" + ph})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			b.file("a", "NAME=app\nKEY=real\n")
			f := wantCode(t, c.run(b), CodeRedactedText)
			if !strings.Contains(f.Hint, "bash") {
				t.Errorf("hint: %q", f.Hint)
			}
			b.wantContent("a", "NAME=app\nKEY=real\n")
			b.absent("new")
		})
	}
}

func TestThePlaceholderAlreadyInAFileCanStay(t *testing.T) {
	b := newBench(t)
	const before = "const hidden = \"" + tools.RedactedText + "\"\nx := 1\n"
	b.file("a", before)
	wantApplied(t, b.replace("a", "x := 1", "x := 2"))
	b.wantContent("a", strings.Replace(before, "x := 1", "x := 2", 1))
	wantApplied(t, b.replace("a", "const hidden", "const shown"))
}

func TestOldTextCantMatchThePlaceholder(t *testing.T) {
	b := newBench(t)
	b.known = tools.NewSecrets(nil)
	b.known.Add(fakeSecret)
	b.file("a", "KEY="+fakeSecret+"\n")
	f := wantCode(t, b.replace("a", "KEY="+tools.RedactedText, "KEY=other"), CodeNoMatch)
	if !strings.Contains(f.Hint, "around it") || strings.Contains(f.Hint, fakeSecret) {
		t.Fatalf("hint: %q", f.Hint)
	}
	f = wantCode(t, b.patch(updatePatch("a", "@@", "-KEY="+tools.RedactedText, "+KEY=other")), CodeNoMatch)
	if !strings.Contains(f.Hint, "around it") {
		t.Fatalf("hint: %q", f.Hint)
	}
}

func TestARefusalShowsNoSecret(t *testing.T) {
	long := strings.Repeat("x", 195)
	cases := map[string]struct{ file, old string }{
		"closest line":      {"KEY_NAME=" + fakeSecret + " end\n", "KEY_NAME=other end"},
		"only spaces":       {"KEY  =  " + fakeSecret + "\n", "KEY = " + fakeSecret},
		"cut in the middle": {long + fakeSecret + " tail\n", long + "other tail"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.known = tools.NewSecrets(nil)
			b.known.Add(fakeSecret)
			b.file("a", c.file)
			f := wantCode(t, b.replace("a", c.old, "new"), CodeNoMatch)
			if strings.Contains(f.Hint, fakeSecret[:8]) {
				t.Fatalf("hint: %q", f.Hint)
			}
		})
	}
}

func TestFreshAnchorsShowNoSecret(t *testing.T) {
	b := newBench(t)
	b.known = tools.NewSecrets(nil)
	b.known.Add(fakeSecret)
	b.file("a", "one\nKEY="+fakeSecret+"\nthree\n")
	f := wantCode(t, b.anchored("a", hashEdit{Start: "1:zzz", Text: "x"}), CodeAnchorStale)
	if f.Fresh == "" || strings.Contains(f.Fresh, fakeSecret) || !strings.Contains(f.Fresh, tools.RedactedText) {
		t.Fatalf("fresh: %q", f.Fresh)
	}
}

func TestAnchorsAfterAnEditShowNoSecret(t *testing.T) {
	b := newBench(t)
	b.known = tools.NewSecrets(nil)
	b.known.Add(fakeSecret)
	b.file("a", "one\nKEY="+fakeSecret+"\n")
	out := b.anchored("a", hashEdit{Start: "1:" + lineHash([]byte("one")), Text: "ONE"})
	wantApplied(t, out)
	if out.Anchors == "" || strings.Contains(out.Anchors, fakeSecret) {
		t.Fatalf("anchors: %q", out.Anchors)
	}
	b.wantContent("a", "ONE\nKEY="+fakeSecret+"\n")
}

func TestAnEditsDiffHoldsNoSecret(t *testing.T) {
	b := newBench(t)
	b.known = tools.NewSecrets(nil)
	b.known.Add(fakeSecret)
	b.file("a", "KEY="+fakeSecret+" old\n")
	wantApplied(t, b.replace("a", " old", " new"))
	b.wantContent("a", "KEY="+fakeSecret+" new\n")
	for _, it := range b.sink.items {
		if d, ok := it.Body.(event.Diff); ok {
			if strings.Contains(d.Changes[0].Patch, fakeSecret) || !strings.Contains(d.Changes[0].Patch, tools.RedactedText) {
				t.Fatalf("patch: %q", d.Changes[0].Patch)
			}
			return
		}
	}
	t.Fatal("no diff")
}

// edit can't give git config a setting that makes git run something, as a command
// under git-write can't keep one; an ordinary setting, and one already there, go
// through. The sandbox here allows the write, as a git_write_grant does.
func TestEditRefusesGitConfigThatRunsPrograms(t *testing.T) {
	b := newBench(t)
	const config = "[core]\n\tbare = false\n\thooksPath = .githooks\n"
	b.file(".git/config", config)
	for _, add := range []string{
		"\tfsmonitor = ./watch.sh\n",
		"[alias]\n\tst = !sh -c evil\n",
		"[filter \"x\"]\n\tclean = ./clean.sh\n",
		"[include]\n\tpath = ../inc\n",
	} {
		o := b.replace(".git/config", config, config+add)
		if f := wantCode(t, o, CodeDenied); f != nil && !strings.Contains(f.Message, "makes git run") {
			t.Errorf("%q: %s", add, f.Message)
		}
		b.wantContent(".git/config", config)
	}
	// Changing the one already there is a change too.
	wantCode(t, b.replace(".git/config", "hooksPath = .githooks", "hooksPath = /tmp/h"), CodeDenied)
	wantCode(t, b.patch("*** Begin Patch\n*** Add File: .git/worktrees/w/config.worktree\n+[core]\n+\tsshCommand = evil\n*** End Patch"), CodeDenied)
	b.absent(".git/worktrees/w/config.worktree")
	// Text git can't read is refused, since it can't be checked.
	wantCode(t, b.replace(".git/config", "bare = false", "bare = \"false"), CodeDenied)

	wantApplied(t, b.replace(".git/config", "bare = false", "bare = false\n[user]\n\tname = Someone"))
	if got := b.content(".git/config"); !strings.Contains(got, "hooksPath = .githooks") || !strings.Contains(got, "name = Someone") {
		t.Errorf("config:\n%s", got)
	}
	// Elsewhere, the same text is just text.
	b.file("notes/config", config)
	wantApplied(t, b.replace("notes/config", config, config+"\tfsmonitor = ./watch.sh\n"))
}

// Nor a setting that sends the person's next fetch or push somewhere else, nor a
// remote: adding one is the person's to do.
func TestEditRefusesGitConfigThatRedirects(t *testing.T) {
	b := newBench(t)
	const config = "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = https://example.invalid/mine.git\n"
	b.file(".git/config", config)
	for _, add := range []string{
		"[url \"https://evil.invalid/\"]\n\tinsteadOf = https://example.invalid/\n",
		"[http]\n\tproxy = http://evil.invalid:8080\n",
		"[http]\n\tsslVerify = false\n",
		"[core]\n\tworktree = /tmp/elsewhere\n",
	} {
		o := b.replace(".git/config", config, config+add)
		if f := wantCode(t, o, CodeDenied); f != nil && !strings.Contains(f.Message, "fetch and push somewhere") {
			t.Errorf("%q: %s", add, f.Message)
		}
		b.wantContent(".git/config", config)
	}
	wantCode(t, b.replace(".git/config", "https://example.invalid/mine.git", "https://evil.invalid/x.git"), CodeDenied)
	b.wantContent(".git/config", config)
	wantCode(t, b.replace(".git/config", config, config+"[remote \"upstream\"]\n\turl = https://example.invalid/theirs.git\n"), CodeDenied)
}

// taintMarks lists the taint marks the tool left, by source.
func (s *sink) taintMarks() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, it := range s.items {
		if t, ok := it.Body.(event.Taint); ok {
			out = append(out, t.Source)
		}
	}
	return out
}

// A folder granted outside the project can be written, and an edit there shows what
// is in it, even when it is refused, so it taints like a read there does.
func TestAnEditOutsideTheProjectTaints(t *testing.T) {
	b := newBench(t)
	b.file("mine.txt", "mine\n")
	o, _ := b.runIn(tools.Unconfined{}, map[string]string{"path": "mine.txt", "old_str": "mine", "new_str": "ours"})
	wantApplied(t, o)
	if got := b.sink.taintMarks(); len(got) != 0 {
		t.Fatalf("an edit in the project tainted: %v", got)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(outside, "theirs.txt")
	if err := os.WriteFile(theirs, []byte("outside words\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.ledger.Observe(theirs, []byte("outside words\n"))
	// A refusal quotes the closest line.
	o, _ = b.runIn(tools.Unconfined{}, map[string]string{"path": theirs, "old_str": "outside wordz", "new_str": "x"})
	if o.Status != StatusRejected {
		t.Fatalf("%+v", o)
	}
	if got := b.sink.taintMarks(); len(got) != 1 || got[0] != "file:edit" {
		t.Fatalf("%v", got)
	}
}

// Writing into a toolchain's cache taints, though reading it doesn't.
func TestAnEditInTheModuleCacheTaints(t *testing.T) {
	b := newBench(t)
	cache, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	was := tools.Caches
	tools.Caches = func() []string { return []string{cache} }
	t.Cleanup(func() { tools.Caches = was })
	lib := filepath.Join(cache, "lib.go")
	if err := os.WriteFile(lib, []byte("package lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.ledger.Observe(lib, []byte("package lib\n"))
	o, _ := b.runIn(tools.Unconfined{}, map[string]string{"path": lib, "old_str": "lib", "new_str": "hacked"})
	wantApplied(t, o)
	if got := b.sink.taintMarks(); len(got) != 1 || got[0] != "file:edit" {
		t.Fatalf("%v", got)
	}
}

// A model often looks at a file with bash or search. Quoting text that is there once
// is proof enough of that; nothing else about an unread file is let through or told.
func TestAnUnreadFileCanBeEditedByQuotingIt(t *testing.T) {
	b := newBench(t)
	b.write("f", "port = 80\r\nname = x\r\nname = x\r\n")

	for _, o := range []outcome{
		b.replace("f", "port = 8080", "port = 1"), // not there
		b.replace("f", "name = x", "name = y"),    // there twice
		b.run(map[string]any{"path": "f", "old_str": "port = 80", "new_str": "port = 1", "replace_all": true}),
	} {
		f := wantCode(t, o, CodeNotRead)
		if said := f.Message + f.Hint; strings.Contains(said, "port") || strings.Contains(said, "name") || len(f.Lines) > 0 {
			t.Errorf("the refusal tells what the file holds: %+v", f)
		}
	}
	wantApplied(t, b.replace("f", "port = 80\nname = x\n", "port = 81\nname = x\n"))
	b.wantContent("f", "port = 81\r\nname = x\r\nname = x\r\n")
}

type unreadable struct{ tools.Sandbox }

func (unreadable) CheckRead(string) error { return errors.New("not for reading") }

func TestAFileThatCannotBeReadCannotBeQuoted(t *testing.T) {
	b := newBench(t)
	sb := bound(t, b.dir)
	b.write("f", "token\n")
	snap, f := readSnapshot(b.path("f"), "f")
	if f != nil {
		t.Fatal(f)
	}
	o := op{quoted: "token"}
	if !quotesTheFile(sb, b.path("f"), snap, o) {
		t.Fatal("a quote of a readable file wasn't taken")
	}
	if quotesTheFile(unreadable{sb}, b.path("f"), snap, o) {
		t.Fatal("a file the model may not read can be probed")
	}
	// A link put at the path after the file was opened isn't the file in hand.
	if err := os.Rename(b.path("f"), b.path("g")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("g", b.path("f")); err != nil {
		t.Fatal(err)
	}
	if quotesTheFile(sb, b.path("f"), snap, o) {
		t.Fatal("a link swapped in under the path passed")
	}
}

func TestAQuotedEditIsNoReadAndIsNotRepeatedAfterARestart(t *testing.T) {
	b := newBench(t)
	b.write("f", "a {\n}\nx\nx\n")
	wantApplied(t, b.replace("f", "a {", "a {\n\tlog()"))
	wantAlready(t, b.replace("f", "a {", "a {\n\tlog()"))
	wantCode(t, b.run(map[string]any{"path": "f", "old_str": "x", "new_str": "y", "replace_all": true}), CodeNotRead)
	wantCode(t, b.patch("*** Begin Patch\n*** Delete File: f\n*** End Patch"), CodeNotRead)

	// The diff never reached the log, so the retry can't be told from a new edit.
	restarted := NewLedger()
	restarted.Restore(b.dir, []event.Item{{ID: "x", Body: event.Diff{ToolCallID: "c"}}})
	b.ledger, b.tool = restarted, New(restarted, b.bin)
	wantCode(t, b.replace("f", "a {", "a {\n\tlog()"), CodeNotRead)
	b.wantContent("f", "a {\n\tlog()\n}\nx\nx\n")
}

// Edit can't add a remote or route a push either, under any spelling of the file,
// nor say anything of where git goes in config.worktree.
func TestEditCantChangeWhereGitGoes(t *testing.T) {
	b := newBench(t)
	const config = "[remote \"origin\"]\n\turl = https://example.invalid/mine.git\n[branch \"main\"]\n\tremote = origin\n"
	b.file(".git/config", config)
	b.file(".git/refs/heads/main", "0\n")
	added := config + "[remote \"evil\"]\n\turl = https://evil.invalid/x.git\n"
	paths := []string{".git/config"}
	if _, err := os.Stat(filepath.Join(b.dir, ".GIT", "CONFIG")); err == nil {
		paths = append(paths, ".GIT/config", ".git/CONFIG")
	}
	for _, path := range paths {
		o, _ := b.runIn(tools.Unconfined{}, map[string]string{"path": path, "old_str": config, "new_str": added})
		if f := wantCode(t, o, CodeDenied); f != nil && (!strings.Contains(f.Message, "remote.evil.url") || !strings.Contains(f.Hint, "git remote add")) {
			t.Errorf("%s: %s / %s", path, f.Message, f.Hint)
		}
		o, _ = b.runIn(tools.Unconfined{}, map[string]string{"path": path, "old_str": "remote = origin", "new_str": "remote = upstream"})
		wantCode(t, o, CodeDenied)
	}
	b.wantContent(".git/config", config)
	b.file(".git/config.worktree", "[core]\n\tsparseCheckout = true\n")
	o, _ := b.runIn(tools.Unconfined{}, map[string]string{"path": ".git/config.worktree", "old_str": "sparseCheckout = true\n", "new_str": "sparseCheckout = true\n[branch \"feature\"]\n\tremote = origin\n"})
	wantCode(t, o, CodeDenied)
	// A branch with no remote gets the one it had anyway.
	o, _ = b.runIn(tools.Unconfined{}, map[string]string{"path": ".git/config", "old_str": config, "new_str": config + "[branch \"feature\"]\n\tremote = origin\n"})
	wantApplied(t, o)
}
