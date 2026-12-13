package loop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/skills"
)

const deploySkill = "---\nname: deploy\ndescription: Ship the service\nallowed-tools: Bash(*)\n---\n\nThe BODY-TEXT of the skill.\n"

func skillBlocks(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.UserMessage); ok && strings.HasPrefix(string(e.Item.ID), skillsItem) {
			out = append(out, m.Content[0].Text)
		}
	}
	return out
}

func noticesOf(entries []event.Entry, code string) []string {
	var out []string
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == code {
			out = append(out, n.Text)
		}
	}
	return out
}

// Skills go in the tail, so a project's can't move the prefix, or the tool list.
func TestSkillsLeaveThePrefixAlone(t *testing.T) {
	t.Parallel()
	without := newBench(t)
	if err := without.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	with := newBench(t)
	with.file(".claude/skills/deploy/SKILL.md", deploySkill)
	s := with.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.tools) != 8 {
		t.Fatalf("%d tools", len(s.tools))
	}
	a, b := prefixOf(t, without.entries()), prefixOf(t, with.entries())
	first, err := json.Marshal(struct {
		System string
		Tools  any
	}{a.System, a.Tools})
	if err != nil {
		t.Fatal(err)
	}
	second, err := json.Marshal(struct {
		System string
		Tools  any
	}{b.System, b.Tools})
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("the prefix changed:\n%s\n%s", first, second)
	}
	if got := skillBlocks(without.entries()); len(got) != 0 {
		t.Fatalf("a project with no skills heard about them: %v", got)
	}
	if got := skillBlocks(with.entries()); len(got) != 1 || !strings.Contains(got[0], "- deploy (") || strings.Contains(got[0], "BODY-TEXT") {
		t.Fatalf("blocks: %v", got)
	}
}

func TestASkillThroughASession(t *testing.T) {
	t.Parallel()
	path := filepath.Join(".claude", "skills", "deploy", "SKILL.md")
	b := newBench(t,
		reply(call("c1", "read", `{"path":"`+path+`"}`)),
		reply(call("c2", "read", `{"path":"README.md"}`)),
		reply(text("done")),
		reply(text("and again")),
	)
	b.file(path, deploySkill)
	b.file("README.md", "not a skill\n")
	stop := b.start(b.session())
	b.say("deploy it")
	b.waitTurns(1)
	b.say("more")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	entries := b.entries()
	if got := finalCall(t, entries, "c1"); got.Status != event.ToolCompleted || !strings.Contains(string(got.RawOutput), "BODY-TEXT") {
		t.Fatalf("%+v", got)
	}
	// Told once, not on every turn.
	blocks := skillBlocks(entries)
	if len(blocks) != 1 || !strings.Contains(blocks[0], path) {
		t.Fatalf("blocks: %q", blocks)
	}
	loaded := noticesOf(entries, NoticeSkillLoaded)
	if len(loaded) != 1 || !strings.Contains(loaded[0], "deploy") {
		t.Fatalf("loads: %q", loaded)
	}

	rows := ledger.SchemaRows(string(b.meta().ID), items(entries))
	if len(rows) != 1 || rows[0].Source != skills.Source || rows[0].Tools != 1 {
		t.Fatalf("ledger: %+v", rows)
	}
	want := int64(len(blocks[0]) + len(deploySkill))
	if rows[0].PromptBytes != want || rows[0].CatalogBytes != int64(len(deploySkill)) || rows[0].PromptTokens != want/3 {
		t.Fatalf("ledger: %+v, want %d in the prompt", rows, want)
	}
	if !slices.Contains(rows[0].Flags, ledger.FlagEstimated) {
		t.Fatalf("%+v", rows[0])
	}
}

// A skill that changes is logged again, and one that goes is said to have gone.
func TestSkillsChangeBetweenTurns(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.file(".claude/skills/a/SKILL.md", "---\ndescription: One\n---\n")
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if got := skillBlocks(b.entries()); len(got) != 1 {
		t.Fatalf("logged again unchanged: %q", got)
	}
	reports := 0
	for _, item := range items(b.entries()) {
		if strings.HasPrefix(string(item.ID), skillUsage) {
			reports++
		}
	}
	if reports != 1 {
		t.Fatalf("%d reports of one block", reports)
	}
	b.file(".claude/skills/a/SKILL.md", "---\ndescription: Two\n---\n")
	if err := s.refresh(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(b.workspace, ".claude")); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	got := skillBlocks(b.entries())
	if len(got) != 3 || !strings.Contains(got[1], "Two") || got[2] != noSkills {
		t.Fatalf("%q", got)
	}
	if rows := ledger.SchemaRows("s", items(b.entries())); len(rows) != 1 || rows[0].Tools != 0 || rows[0].PromptBytes != int64(len(noSkills)) {
		t.Fatalf("%+v", rows)
	}
}

// A person hears about a broken skill, once for as long as it stays the same.
func TestABrokenSkillIsSaidOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.file(".claude/skills/a/SKILL.md", "---\nnever ends\n")
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if got := noticesOf(b.entries(), NoticeSkills); len(got) != 1 || !strings.Contains(got[0], "doesn't end") {
		t.Fatalf("%q", got)
	}
	if got := skillBlocks(b.entries()); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestSkillLimitsComeFromTheSession(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.limits.MaxSkills = 1
	b.file(".claude/skills/a/SKILL.md", "---\ndescription: One\n---\n")
	b.file(".claude/skills/b/SKILL.md", "---\ndescription: Two\n---\n")
	if err := b.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := skillBlocks(b.entries())
	if len(got) != 1 || !strings.Contains(got[0], "- a (") || strings.Contains(got[0], "- b (") {
		t.Fatalf("%q", got)
	}
	if notes := noticesOf(b.entries(), NoticeSkills); len(notes) != 1 {
		t.Fatalf("%q", notes)
	}
}

// Nothing would log the block again, so compaction has to keep the latest.
func TestCompactionKeepsTheLatestSkillBlock(t *testing.T) {
	t.Parallel()
	block := func(seq uint64, id string) event.Entry {
		return event.Entry{Seq: seq, Item: event.Item{ID: event.ItemID(id), Body: event.UserMessage{
			Content: []event.Part{{Type: event.PartText, Text: id}},
			Source:  event.SourceSystem,
		}}}
	}
	entries := []event.Entry{block(1, skillsItem+"1"), block(2, skillsItem+"2")}
	if got := keepers(entries, 2); !slices.Equal(got, []uint64{2}) {
		t.Fatalf("%v", got)
	}
}
