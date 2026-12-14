package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
)

// fakeGenerator is the daemon's generator, as this package sees it.
type fakeGenerator struct {
	mu          sync.Mutex
	calls       []SkillGenerateParams
	preps       int
	pendingHash string
	where       []event.ProjectID
}

func (f *fakeGenerator) PrepareGenerate(_ context.Context, project event.ProjectID, id string) (SkillGeneratePrep, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preps++
	f.where = append(f.where, project)
	return SkillGeneratePrep{RecordingID: id, Skill: "read-portfolio", Model: "claude-fixture", Pending: f.pendingHash != "", PendingHash: f.pendingHash}, nil
}

func (f *fakeGenerator) Generate(_ context.Context, project event.ProjectID, p SkillGenerateParams, spend GenSpend) (SkillGenerateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, p)
	f.where = append(f.where, project)
	return SkillGenerateResult{Dir: "/x/pending", Steps: 7, Model: "claude-fixture"}, nil
}

// Generating a skill is the person's: a process a session started has no token, so it
// can neither see what a recording asks to confirm nor confirm it; a paired device
// can't reach either; and the person's client can, with the token kept from the
// generator.
func TestOnlyAPersonGeneratesASkill(t *testing.T) {
	h, f := terminalHarness(t)
	gen := &fakeGenerator{}
	h.srv.cfg.Generator = gen
	c := h.client("person")
	s := h.session(c, "s")
	holder := os.Getpid()
	h.wrap("wrapped")
	f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
	f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	f.put(peer.Process{PID: 300, PPID: 200, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	inside := h.clientAs(f, 300, "inside")
	ref := SkillRecordRef{ProjectID: s.ProjectID, RecordingID: "rec_0123456789abcdef"}
	refused(t, inside, "skill.generate.prepare", ref, CodeNotPermitted)
	refused(t, inside, "skill.generate", SkillGenerateParams{SkillRecordRef: ref, ConfirmIdentity: true, Marks: []int{5}}, CodeNotPermitted)
	if gen.preps+len(gen.calls) != 0 {
		t.Fatal("a call with no token reached the generator")
	}
	f.connectAs(theirClient)
	person := h.client("theirs")
	ref.Token = tokenOf(t, person)
	prep := rpc[SkillGeneratePrep](t, person, "skill.generate.prepare", ref)
	res := rpc[SkillGenerateResult](t, person, "skill.generate", SkillGenerateParams{SkillRecordRef: ref, Marks: []int{5}, StartAt: 2})
	if prep.Model != "claude-fixture" || res.Steps != 7 || len(gen.calls) != 1 || gen.calls[0].Token != "" || gen.calls[0].StartAt != 2 || gen.where[1] != s.ProjectID {
		t.Fatalf("%+v %+v %+v", prep, res, gen.calls)
	}
	refused(t, person, "skill.generate", SkillGenerateParams{SkillRecordRef: SkillRecordRef{ProjectID: "prj_nowhere", RecordingID: ref.RecordingID, Token: ref.Token}}, CodeNotFound)

	h.srv.grantsFor = func(ClientInfo) []string { return RemoteGrants(RemoteGrantable) }
	phone := h.client("phone")
	refused(t, phone, "skill.generate.prepare", ref, CodeNotPermitted)
	refused(t, phone, "skill.generate", SkillGenerateParams{SkillRecordRef: ref}, CodeNotPermitted)
	if len(gen.calls) != 1 {
		t.Fatal("a paired device reached the generator")
	}
}

// A generation's call is held to the project's day budget, which every session's
// spending counts towards, and what it used goes in the day ledger under the project's
// skill generator, where the next generation and every session count it.
func TestAGenerationIsHeldToTheBudget(t *testing.T) {
	h := newHarness(t)
	h.srv.cfg.Spend = breaker.OpenDay(filepath.Join(h.home, "spend"))
	limit := Budget{DayTokens: 1000}
	h.srv.cfg.Budget = func(event.ProjectID) (Budget, error) { return limit, nil }
	spend := h.srv.genSpend(context.Background(), "prj_a")
	if err := spend.Admit("claude-fixture"); err != nil {
		t.Fatalf("nothing spent yet: %v", err)
	}
	in := int64(1200)
	spend.Charge(event.ModelUsage{Provider: "anthropic", Model: "claude-fixture", InputTokens: &in})
	got, err := h.srv.cfg.Spend.Today(h.srv.now(), breaker.KindSkillGenerator)
	if err != nil || got.Tokens != 1200 {
		t.Fatalf("%+v %v", got, err)
	}
	data, _ := os.ReadFile(filepath.Join(h.home, "spend", breaker.DayOf(h.srv.now())+".jsonl"))
	if !strings.Contains(string(data), `"session":"skill-generator/prj_a"`) || !strings.Contains(string(data), `"kind":"skill_generator"`) {
		t.Fatalf("%s", data)
	}
	if err := spend.Admit("claude-fixture"); err == nil || !strings.Contains(err.Error(), "day_max_tokens") {
		t.Fatalf("an exhausted day let a generation through: %v", err)
	}
	// A model omni has no price for isn't refused for a dollar limit.
	limit = Budget{DayDollars: 5}
	if err := spend.Admit("model-with-no-price"); err != nil {
		t.Fatalf("an unpriced model was refused for a dollar budget: %v", err)
	}
	limit = Budget{Broken: "budget.day_max_tokens"}
	if err := spend.Admit("claude-fixture"); err == nil {
		t.Fatal("a broken budget let a generation through")
	}
}

func TestReplacementIsBoundToThePendingHashShownOnThisConnection(t *testing.T) {
	h, f := terminalHarness(t)
	setup := h.client("setup")
	session := h.session(setup, "workspace")
	gen := &fakeGenerator{pendingHash: strings.Repeat("a", 64)}
	h.srv.cfg.Generator = gen
	f.connectAs(theirClient)
	person := h.client("person")
	p := SkillGenerateParams{SkillRecordRef: SkillRecordRef{ProjectID: session.ProjectID, RecordingID: "rec_0123456789abcdef", Token: tokenOf(t, person)}, Replace: true, ReplaceHash: gen.pendingHash}
	refused(t, person, "skill.generate", p, CodeNotPermitted)
	rpc[SkillGeneratePrep](t, person, "skill.generate.prepare", p.SkillRecordRef)
	wrong := p
	wrong.ReplaceHash = strings.Repeat("b", 64)
	refused(t, person, "skill.generate", wrong, CodeNotPermitted)
	if len(gen.calls) != 0 {
		t.Fatal("unshown replacement reached generator")
	}
	rpc[SkillGeneratePrep](t, person, "skill.generate.prepare", p.SkillRecordRef)
	rpc[SkillGenerateResult](t, person, "skill.generate", p)
	if len(gen.calls) != 1 || gen.calls[0].ReplaceHash != gen.pendingHash {
		t.Fatal("shown replacement did not reach generator")
	}
}
