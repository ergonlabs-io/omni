package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func apiSkillFixture(t *testing.T, h *harness, project event.ProjectID) *skillstore.View {
	t.Helper()
	kc := keychaintest.New()
	store := skillstore.New(h.home, kc, skillrec.NewStore(h.home))
	h.srv.cfg.Skills = store
	key, err := skillrec.IdentityKey(kc, project, "portfolio", true)
	if err != nil {
		t.Fatal(err)
	}
	p := &skillrun.Plan{IRSchema: 1, Name: "portfolio", Origins: []string{"https://example.test"}, Identity: &skillrun.Identity{Account: &skillrun.Account{Source: skillrun.Source{StepID: "s1", Kind: "path", Pattern: "/accounts/{account}"}, IDHMAC: skillrun.IdentityHMAC(key, "https://example.test", string(project), "fake-account"), ShownAs: "Fake ••12", ConfirmedBy: "person"}, Bootstrap: []string{"s1"}}, Steps: []skillrun.Step{{StepID: "s1", Op: skillrun.OpNavigate, Path: "/accounts", Class: "navigate"}, {StepID: "s2", Op: skillrun.OpExtractValue, Label: "Total", Output: "total"}}}
	var m skillgen.Meta
	m.State = "pending"
	m.CreatedAt = time.Now().UTC()
	m.PlanHash = skillgen.PlanHash(p)
	m.Source.TraceSchema = skillrec.TraceSchema
	path := filepath.Join(h.home, "projects", string(project), "skills", p.Name, "pending")
	if err = os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"plan.json": p, "meta.json": m, "questions.json": []skillgen.Question{}} {
		b, _ := json.Marshal(v)
		if err = os.WriteFile(filepath.Join(path, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(path, "SKILL.md"), []byte("Fake recorded skill"), 0600); err != nil {
		t.Fatal(err)
	}
	v, err := store.Show(project, p.Name, "pending")
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func TestSkillMutationsRequirePersonAndConnectionShownHash(t *testing.T) {
	h, f := terminalHarness(t)
	c := h.client("setup")
	s := h.session(c, "workspace")
	v := apiSkillFixture(t, h, s.ProjectID)
	holder := os.Getpid()
	h.wrap("wrapped")
	f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
	f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	f.put(peer.Process{PID: 300, PPID: 200, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	inside := h.clientAs(f, 300, "inside")
	p := SkillMutation{SkillRef: SkillRef{ProjectID: s.ProjectID, Name: v.Name, Version: "pending"}, PlanHash: v.Meta.PlanHash}
	for _, method := range []string{"skill.accept", "skill.rollback", "skill.purge", "skill.archive", "skill.reject", "skill.review", "skill.try", "skill.run"} {
		refused(t, inside, method, p, CodeNotPermitted)
	}
	f.connectAs(theirClient)
	person := h.client("person")
	p.Token = tokenOf(t, person)
	// A token alone is insufficient, even with a guessed current hash.
	refused(t, person, "skill.purge", p, CodeNotPermitted)
	rpc[*skillstore.View](t, person, "skill.show", p.SkillRef)
	bad := p
	bad.PlanHash = strings.Repeat("0", 64)
	refused(t, person, "skill.accept", bad, CodeNotPermitted)
	// Shown authority is one-shot and scoped to the connection.
	refused(t, person, "skill.reject", p, CodeNotPermitted)
	second := h.client("second")
	secondToken := tokenOf(t, second)
	q := p
	q.Token = secondToken
	rpc[*skillstore.View](t, person, "skill.show", p.SkillRef)
	refused(t, second, "skill.purge", q, CodeNotPermitted)
	// Workspace B gets no rows, no show and no run from A.
	b := h.session(c, "other")
	other := p.SkillRef
	other.ProjectID = b.ProjectID
	if rows := rpc[SkillListResult](t, person, "skill.list", other); len(rows.Skills) != 0 {
		t.Fatal(rows)
	}
	if err := person.Call(context.Background(), "skill.show", other, nil); err == nil {
		t.Fatal("show crossed workspaces")
	}
	otherMutation := p
	otherMutation.ProjectID = b.ProjectID
	refused(t, person, "skill.run", SkillRunParams{SkillMutation: otherMutation}, CodeNotPermitted)
	// Remote grant sets cannot reach any skill method.
	h.srv.grantsFor = func(ClientInfo) []string { return RemoteGrants(RemoteGrantable) }
	phone := h.client("phone")
	refused(t, phone, "skill.show", p.SkillRef, CodeNotPermitted)
	refused(t, phone, "skill.purge", p, CodeNotPermitted)
}

type askingSkillRunner struct{}

func (askingSkillRunner) RunSkill(ctx context.Context, id event.SessionID, sink event.Sink, gate tools.Gate, lease *skillstore.RunLease) (*skillrun.Result, error) {
	if err := sink.Emit(event.Item{ID: "taint:skillrun", Body: event.Taint{Reason: "reads a page", Source: "skillrun", By: event.TaintPage}}); err != nil {
		return nil, err
	}
	req := event.ApprovalRequest{ApprovalID: "apr-skill-e2e", ToolCallID: "skill-test", Subject: event.Subject{Type: "tool", Tool: "skillrun"}, Title: "Confirm this fake output?", Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce}, ReasonCode: event.ReasonPolicy}
	d, err := tools.Ask(ctx, "skill-output-review", req, tools.Env{Sink: sink, Gate: gate})
	if err != nil {
		return nil, err
	}
	r := &skillrun.Result{Outcome: skillrun.Incomplete, Outputs: map[string]*skillrun.Output{"total": {Name: "total", Value: "fake $42.00", Status: skillrun.StatusOK}}}
	if d.Decision == event.AllowOnce {
		r.Outcome = skillrun.Passed
	}
	for _, st := range lease.View.Plan.Steps {
		r.Steps = append(r.Steps, skillrun.StepResult{StepID: st.StepID, Outcome: skillrun.ConfirmedExecuted})
	}
	return r, nil
}
func TestSkillRunApprovalReachesInterpreterAndAllowsAccept(t *testing.T) {
	h, f := terminalHarness(t)
	c := h.client("setup")
	s := h.session(c, "workspace")
	v := apiSkillFixture(t, h, s.ProjectID)
	h.srv.cfg.SkillRunner = askingSkillRunner{}
	h.srv.cfg.SkillCaptureDays = func() int { return 7 }
	f.connectAs(theirClient)
	person := h.client("person")
	token := tokenOf(t, person)
	ref := SkillRef{ProjectID: s.ProjectID, Name: v.Name, Version: "pending", Token: token}
	rpc[*skillstore.View](t, person, "skill.show", ref)
	p := SkillMutation{SkillRef: ref, PlanHash: v.Meta.PlanHash}
	started := rpc[SkillRunResult](t, person, "skill.try", SkillRunParams{SkillMutation: p})
	// The run's log shows what the skill reads from the account: it is shared with
	// nobody, whatever the workspace shares.
	sum, err := h.srv.sums.latest(context.Background(), started.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if sum.fold.sharing == nil || len(sum.fold.sharing.Entries) != 0 || sum.fold.sharing.Inherit {
		t.Fatalf("the skill run inherits the workspace's sharing: %+v", sum.fold.sharing)
	}
	if own, ok := h.srv.sharedSession(context.Background(), started.SessionID); !ok || len(own.list.entries) != 0 {
		t.Fatalf("the skill run is shared: %+v", own)
	}
	var approval event.ApprovalID
	waitUntil(t, "skill approval", func() bool {
		var got ListApprovalsResult
		if person.Call(context.Background(), "approval.list", ListApprovalsParams{SessionID: started.SessionID}, &got) != nil {
			return false
		}
		if len(got.Approvals) == 1 {
			approval = got.Approvals[0].Request.ApprovalID
			return true
		}
		return false
	})
	// The same approval RPC omni approve uses refuses a tokenless yes.
	decision := DecideParams{SessionID: started.SessionID, ApprovalID: approval, ClientMsgID: "yes", Decision: event.AllowOnce}
	refused(t, c, "approval.decide", decision, CodeNotPermitted)
	decision.Token = token
	rpc[Empty](t, person, "approval.decide", decision)
	waitUntil(t, "passed trial", func() bool {
		var got SkillResult
		if person.Call(context.Background(), "skill.result", SkillResultParams{SkillRef: ref, SessionID: started.SessionID}, &got) != nil {
			return false
		}
		return got.Record.State == skillrun.Passed && got.Evidence != nil
	})
	outputs := rpc[SkillResult](t, person, "skill.result", SkillResultParams{SkillRef: ref, SessionID: started.SessionID})
	rpc[Empty](t, person, "skill.trial.confirm", SkillConfirmTrialParams{SkillMutation: p, SessionID: started.SessionID, CaptureHash: outputs.Record.CaptureHash})
	shown := rpc[*skillstore.View](t, person, "skill.show", ref)
	if shown.Trial == nil || shown.Trial.PlanHash != v.Meta.PlanHash {
		t.Fatal(shown)
	}
	rpc[Empty](t, person, "skill.accept", p)
	active := ref
	active.Version = "active"
	got := rpc[*skillstore.View](t, person, "skill.show", active)
	if got.Ref != "v1" || got.Meta.AcceptedBy != "person" {
		t.Fatal(got)
	}
	// A passed output is a capture, never an item on the session log.
	if err := h.store.Walk(context.Background(), started.SessionID, 0, func(line sessionlog.Line) error {
		if strings.Contains(string(line.Item()), "fake $42.00") {
			t.Fatal("output was put on session log")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestManagementMethodsCannotBypassSkillPersonAndShownHash(t *testing.T) {
	h, f := terminalHarness(t)
	c := h.client("setup")
	s := h.session(c, "workspace")
	v := apiSkillFixture(t, h, s.ProjectID)
	// project.remove cannot become an un-tokened alternate purge path.
	refused(t, c, "project.remove", ProjectRef{ProjectID: s.ProjectID}, CodeNotPermitted)
	p := ScrubParams{SessionID: s.ID, Secret: "Fake recorded skill"}
	refused(t, c, "session.scrub", p, CodeNotPermitted)
	f.connectAs(theirClient)
	person := h.client("person")
	p.Token = tokenOf(t, person)
	refused(t, person, "session.scrub", p, CodeNotPermitted)
	prep := rpc[SkillScrubPrep](t, person, "skill.scrub.prepare", p)
	if len(prep.Versions) != 1 || prep.Versions[0].PlanHash != v.Meta.PlanHash {
		t.Fatal(prep)
	}
	p.SkillHash = "wrong"
	refused(t, person, "session.scrub", p, CodeNotPermitted)
	prep = rpc[SkillScrubPrep](t, person, "skill.scrub.prepare", p)
	p.SkillHash = prep.Hash
	rpc[ScrubResult](t, person, "session.scrub", p)
	got, err := h.srv.cfg.Skills.Show(s.ProjectID, v.Name, "pending")
	if err != nil || got.Meta.Tombstone != "session.scrub" || got.Plan != nil {
		t.Fatalf("%+v %v", got, err)
	}
	// A tombstone can still be explicitly purged, with the shown inventory.
	ref := SkillRef{ProjectID: s.ProjectID, Name: v.Name, Version: "pending", Token: p.Token}
	shown := rpc[*skillstore.View](t, person, "skill.show", ref)
	refused(t, person, "skill.purge", SkillMutation{SkillRef: ref, PlanHash: v.Meta.PlanHash}, CodeNotPermitted)
	shown = rpc[*skillstore.View](t, person, "skill.show", ref)
	rpc[Empty](t, person, "skill.purge", SkillMutation{SkillRef: ref, PlanHash: shown.Meta.PlanHash, Inventory: shown.Inventory})
}

// A rejected pending version with nothing accepted strands the skill: it is shown
// with its inventory, and purged by it, after which the workspace has no skills.
func TestStrandedSkillPurgesThroughTheAPI(t *testing.T) {
	h, f := terminalHarness(t)
	c := h.client("setup")
	s := h.session(c, "workspace")
	v := apiSkillFixture(t, h, s.ProjectID)
	f.connectAs(theirClient)
	person := h.client("person")
	ref := SkillRef{ProjectID: s.ProjectID, Name: v.Name, Version: "pending", Token: tokenOf(t, person)}
	rpc[*skillstore.View](t, person, "skill.show", ref)
	rpc[Empty](t, person, "skill.reject", SkillMutation{SkillRef: ref, PlanHash: v.Meta.PlanHash})
	if err := person.Call(context.Background(), "skill.show", ref, nil); err == nil {
		t.Fatal("the rejected version was shown as pending")
	}
	ref.Version = ""
	list := rpc[SkillListResult](t, person, "skill.list", ref)
	if len(list.Skills) != 1 || !list.Skills[0].Stranded {
		t.Fatalf("%+v", list)
	}
	shown := rpc[*skillstore.View](t, person, "skill.show", ref)
	if shown.Stranded == "" || shown.Inventory == "" {
		t.Fatalf("%+v", shown)
	}
	// Bound to the inventory, not to a plan hash a stranded skill hasn't got.
	refused(t, person, "skill.purge", SkillMutation{SkillRef: ref, Inventory: strings.Repeat("0", 64)}, CodeNotPermitted)
	shown = rpc[*skillstore.View](t, person, "skill.show", ref)
	rpc[Empty](t, person, "skill.purge", SkillMutation{SkillRef: ref, Inventory: shown.Inventory})
	if has, err := h.srv.cfg.Skills.HasSkills(s.ProjectID); err != nil || has {
		t.Fatalf("%v %v", has, err)
	}
}

// A scrub that a running skill would block refuses before it changes the session.
func TestScrubRefusedByABusySkillLeavesTheSessionAlone(t *testing.T) {
	h, f := terminalHarness(t)
	c := h.client("setup")
	s := h.session(c, "workspace")
	v := apiSkillFixture(t, h, s.ProjectID)
	secret := "Fake recorded skill"
	say(t, c, s.ID, "with-secret", "the note says "+secret)
	waitIdle(t, h, s.ID)
	f.connectAs(theirClient)
	person := h.client("person")
	p := ScrubParams{SessionID: s.ID, Secret: secret, Token: tokenOf(t, person)}
	prep := rpc[SkillScrubPrep](t, person, "skill.scrub.prepare", p)
	p.SkillHash = prep.Hash
	lease, err := h.srv.cfg.Skills.BeginRun(s.ProjectID, v.Name, "pending", v.Meta.PlanHash, true, "ses_busy", nil)
	if err != nil {
		t.Fatal(err)
	}
	refused(t, person, "session.scrub", p, CodeSkillBusy)
	held := false
	if err = h.store.Walk(context.Background(), s.ID, 0, func(line sessionlog.Line) error {
		if strings.Contains(string(line.Item()), secret) {
			held = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("the refused scrub tombstoned the session's entries")
	}
	lease.Close()
	prep = rpc[SkillScrubPrep](t, person, "skill.scrub.prepare", p)
	p.SkillHash = prep.Hash
	rpc[ScrubResult](t, person, "session.scrub", p)
}
