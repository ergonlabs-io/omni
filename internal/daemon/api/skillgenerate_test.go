package api

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
)

// fakeGenerator is the daemon's generator, as this package sees it.
type fakeGenerator struct {
	mu    sync.Mutex
	calls []SkillGenerateParams
	preps int
	where []event.ProjectID
}

func (f *fakeGenerator) PrepareGenerate(_ context.Context, project event.ProjectID, id string) (SkillGeneratePrep, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preps++
	f.where = append(f.where, project)
	return SkillGeneratePrep{RecordingID: id, Skill: "read-portfolio", Model: "claude-fixture"}, nil
}

func (f *fakeGenerator) Generate(_ context.Context, project event.ProjectID, p SkillGenerateParams) (SkillGenerateResult, error) {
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
