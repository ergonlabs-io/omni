package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/memory"
)

func memoryBlocks(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.UserMessage); ok && strings.HasPrefix(string(e.Item.ID), memoryItem) {
			out = append(out, m.Content[0].Text)
		}
	}
	return out
}

// storeBlock is a session's memory the way the daemon makes it: the real store, for
// one project.
func storeBlock(st *memory.Files, project string) func(context.Context, int) (memory.Block, error) {
	return func(ctx context.Context, max int) (memory.Block, error) {
		return st.Block(ctx, []memory.Scope{memory.Project(project)}, max)
	}
}

func putNote(t *testing.T, st *memory.Files, project, id, title string) {
	t.Helper()
	_, err := st.Put(context.Background(), memory.Entry{
		ID: id, Title: title, Hook: "hook of " + id, Body: "BODY-OF-" + id, Type: "project",
		Scope: memory.Project(project), State: memory.Active,
		Origin: memory.Provenance{Writer: memory.WriterModel},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Notes go in the tail, so a project's can't move the prefix, or the tool list. The
// block names them and never carries a body.
func TestMemoryLeavesThePrefixAlone(t *testing.T) {
	t.Parallel()
	without := newBench(t)
	if err := without.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := memory.NewFiles(t.TempDir())
	putNote(t, st, "prj_1", "quirks", "Build quirks")
	with := newBench(t)
	with.memory = storeBlock(st, "prj_1")
	s := with.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.tools) != 8 {
		t.Fatalf("%d tools", len(s.tools))
	}
	a, b := prefixOf(t, without.entries()), prefixOf(t, with.entries())
	first, _ := json.Marshal(struct {
		System string
		Tools  any
	}{a.System, a.Tools})
	second, _ := json.Marshal(struct {
		System string
		Tools  any
	}{b.System, b.Tools})
	if string(first) != string(second) {
		t.Fatalf("the prefix changed:\n%s\n%s", first, second)
	}
	if got := memoryBlocks(without.entries()); len(got) != 0 {
		t.Fatalf("a project with no notes heard about them: %v", got)
	}
	got := memoryBlocks(with.entries())
	if len(got) != 1 || !strings.Contains(got[0], "- quirks: Build quirks (hook of quirks)") || strings.Contains(got[0], "BODY-OF") || !strings.Contains(got[0], "not permissions") {
		t.Fatalf("blocks: %q", got)
	}
}

// A note written during a turn is on disk at once and in no request until the next
// refresh, so the turn's own requests stay as they were. The next turn is told, once.
func TestAMidTurnWriteChangesNoRequestUntilTheNextRefresh(t *testing.T) {
	t.Parallel()
	st := memory.NewFiles(t.TempDir())
	putNote(t, st, "prj_1", "old", "Old note")
	b := newBench(t,
		reply(call("c1", "bash", `{"command":"touch wrote"}`)),
		reply(call("c2", "bash", `{"command":"true"}`)),
		reply(text("turn one done")),
		reply(text("turn two done")),
	)
	b.memory = func(ctx context.Context, max int) (memory.Block, error) {
		if _, err := os.Stat(filepath.Join(b.workspace, "wrote")); err == nil {
			putNote(t, st, "prj_1", "fresh", "Fresh note")
		}
		return storeBlock(st, "prj_1")(ctx, max)
	}
	stop := b.start(b.session())
	b.say("go")
	b.waitTurns(1)
	b.say("again")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	requests := b.backend.Requests()
	if len(requests) != 4 {
		t.Fatalf("%d requests", len(requests))
	}
	for i, r := range requests[:3] {
		if requestHas(r, "Fresh note") {
			t.Errorf("request %d carries a note written in the turn", i)
		}
		if !requestHas(r, "Old note") {
			t.Errorf("request %d doesn't carry the note it had", i)
		}
	}
	if !requestHas(requests[3], "Fresh note") {
		t.Error("the next turn wasn't told of the new note")
	}
	blocks := memoryBlocks(b.entries())
	if len(blocks) != 2 || strings.Contains(blocks[0], "Fresh note") || !strings.Contains(blocks[1], "Fresh note") {
		t.Fatalf("blocks: %q", blocks)
	}
	// The prefix is one hash across all of it.
	hashes := map[string]bool{}
	for _, e := range b.entries() {
		if m, ok := e.Item.Body.(event.ModelCall); ok && m.Status == 200 {
			hashes[m.PrefixHash] = true
		}
	}
	if len(hashes) != 1 {
		t.Fatalf("the prefix changed: %v", hashes)
	}
}

// A block is logged when it differs, and one that goes is said to have gone. What it
// costs is reported like skills.
func TestMemoryChangesBetweenTurns(t *testing.T) {
	t.Parallel()
	st := memory.NewFiles(t.TempDir())
	putNote(t, st, "prj_1", "a", "Note A")
	b := newBench(t)
	b.memory = storeBlock(st, "prj_1")
	s := b.session()
	ctx := context.Background()
	if err := s.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if got := memoryBlocks(b.entries()); len(got) != 1 {
		t.Fatalf("logged again unchanged: %q", got)
	}
	reports := 0
	for _, item := range items(b.entries()) {
		if strings.HasPrefix(string(item.ID), memoryUsage) {
			reports++
		}
	}
	if reports != 1 {
		t.Fatalf("%d reports of one block", reports)
	}
	putNote(t, st, "prj_1", "b", "Note B")
	if err := s.refresh(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.Forget(ctx, memory.Project("prj_1"), "a", "", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.Forget(ctx, memory.Project("prj_1"), "b", "", "x"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.refresh(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	got := memoryBlocks(b.entries())
	if len(got) != 3 || !strings.Contains(got[1], "Note B") || got[2] != noMemory {
		t.Fatalf("%q", got)
	}
	rows := ledger.SchemaRows("s", items(b.entries()))
	if len(rows) != 1 || rows[0].Source != memory.Source || rows[0].Tools != 0 || rows[0].PromptBytes != int64(len(noMemory)) {
		t.Fatalf("%+v", rows)
	}
}

func TestMemoryUsageIsReported(t *testing.T) {
	t.Parallel()
	st := memory.NewFiles(t.TempDir())
	putNote(t, st, "prj_1", "a", "Note A")
	b := newBench(t)
	b.memory = storeBlock(st, "prj_1")
	if err := b.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	blocks := memoryBlocks(b.entries())
	rows := ledger.SchemaRows("s", items(b.entries()))
	if len(rows) != 1 || rows[0].Source != memory.Source || rows[0].Tools != 1 ||
		rows[0].PromptBytes != int64(len(blocks[0])) || rows[0].CatalogBytes != int64(len("BODY-OF-a")) {
		t.Fatalf("%+v", rows)
	}
}

// Pending notes, and files that aren't notes, never reach the model; a person hears
// about the files, once.
func TestMemoryTellsOnlyActiveNotesAndWarnsOnce(t *testing.T) {
	t.Parallel()
	st := memory.NewFiles(t.TempDir())
	putNote(t, st, "prj_1", "good", "Good note")
	_, err := st.Put(context.Background(), memory.Entry{
		ID: "held", Title: "HELD-BY-INJECTION", Body: "b", Type: "project", Scope: memory.Project("prj_1"),
		State: memory.Pending, Origin: memory.Provenance{Writer: memory.WriterModel, Tainted: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := st.Dir(memory.Project("prj_1"))
	os.WriteFile(filepath.Join(dir, "broken.md"), []byte("no frontmatter\n"), 0o600)

	b := newBench(t)
	b.memory = storeBlock(st, "prj_1")
	s := b.session()
	ctx := context.Background()
	if err := s.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(ctx, ""); err != nil {
		t.Fatal(err)
	}
	blocks := memoryBlocks(b.entries())
	if len(blocks) != 1 || strings.Contains(blocks[0], "HELD") || strings.Contains(blocks[0], "broken") || !strings.Contains(blocks[0], "Good note") {
		t.Fatalf("%q", blocks)
	}
	if got := noticesOf(b.entries(), NoticeMemory); len(got) != 1 || !strings.Contains(got[0], "broken.md") {
		t.Fatalf("%q", got)
	}
}

func TestMemoryTheLimitComesFromTheSession(t *testing.T) {
	t.Parallel()
	st := memory.NewFiles(t.TempDir())
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		putNote(t, st, "prj_1", id, "Note "+id+" with a long enough title to take space")
	}
	b := newBench(t)
	b.limits.MaxMemoryBytes = 700
	b.memory = storeBlock(st, "prj_1")
	if err := b.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := memoryBlocks(b.entries())
	if len(got) != 1 || len(got[0]) > 700 || !strings.Contains(got[0], " more: use omni.memory recall") {
		t.Fatalf("%d bytes: %q", len(got[0]), got)
	}
}

func TestAMemoryThatCantBeReadIsSaidAndStopsNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.memory = func(context.Context, int) (memory.Block, error) { return memory.Block{}, errors.New("disk on fire") }
	if err := b.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := noticesOf(b.entries(), NoticeMemory); len(got) != 1 || !strings.Contains(got[0], "disk on fire") {
		t.Fatalf("%q", got)
	}
}

// Nothing would log the block again, so compaction has to keep the latest, and only it.
func TestCompactionKeepsOnlyTheLatestMemoryBlock(t *testing.T) {
	t.Parallel()
	block := func(seq uint64, id string) event.Entry {
		return event.Entry{Seq: seq, Item: event.Item{ID: event.ItemID(id), Body: event.UserMessage{
			Content: []event.Part{{Type: event.PartText, Text: id}},
			Source:  event.SourceSystem,
		}}}
	}
	entries := []event.Entry{
		block(1, memoryItem+"1"), block(2, skillsItem+"1"), block(3, memoryItem+"2"), block(4, memoryItem+"3"),
	}
	if got := keepers(entries, 4); !slices.Equal(got, []uint64{2, 4}) {
		t.Fatalf("%v", got)
	}
	// A put back is the person's choice, and the model is told of it once: a summary
	// that blurred it would leave the model free to redo it.
	for seq := uint64(5); seq < 5+keptReverts+1; seq++ {
		entries = append(entries, block(seq, revertItem+fmt.Sprint(seq)))
	}
	last := uint64(4 + keptReverts + 1)
	want := []uint64{2, 4}
	for seq := last - keptReverts + 1; seq <= last; seq++ {
		want = append(want, seq)
	}
	if got := keepers(entries, last); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
