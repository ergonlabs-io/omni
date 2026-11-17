package api

import (
	"context"
	"errors"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// SkillRunner executes a store lease with the session's log and approval gate.
// Clients supply parameters, never outcomes or trial evidence.
type SkillRunner interface {
	RunSkill(context.Context, event.SessionID, event.Sink, tools.Gate, *skillstore.RunLease) (*skillrun.Result, error)
}
type SkillRef struct {
	ProjectID event.ProjectID `json:"projectId,omitempty"`
	Path      string          `json:"path,omitempty"`
	Name      string          `json:"name,omitempty"`
	Version   string          `json:"version,omitempty"`
	Token     string          `json:"token"`
}
type SkillMutation struct {
	SkillRef
	PlanHash string `json:"planHash"`
	Active   string `json:"active,omitempty"`
	// Inventory is what skill.show returned for the skill as a whole: purge is bound
	// to it, not to one version.
	Inventory string `json:"inventory,omitempty"`
}
type SkillReviewParams struct {
	SkillMutation
	Chips   map[string]skillrun.Param `json:"chips,omitempty"`
	Answers []string                  `json:"answers,omitempty"`
}
type SkillRunParams struct {
	SkillMutation
	Params map[string]string `json:"params,omitempty"`
}
type SkillListResult struct {
	Skills []skillstore.Summary `json:"skills"`
}
type SkillRunResult struct {
	SessionID event.SessionID `json:"sessionId"`
	PlanHash  string          `json:"planHash"`
}
type SkillResultParams struct {
	SkillRef
	SessionID event.SessionID `json:"sessionId"`
}
type SkillResult struct {
	Record   skillstore.Trial     `json:"record"`
	Evidence *skillstore.Evidence `json:"evidence,omitempty"`
}

type skillShown struct {
	hash, active, inventory string
	capture                 string
	session                 event.SessionID
}

// skillErr gives a busy skill a code a client can wait on and ask again.
func skillErr(err error) error {
	if errors.Is(err, skillstore.ErrBusy) || errors.Is(err, skillgen.ErrBusy) {
		return fail(rpcServerError, CodeSkillBusy, "%s", err.Error())
	}
	return err
}

func skillShownKey(project event.ProjectID, name, ref string) string {
	return string(project) + "\x00" + name + "\x00" + ref
}
func (c *call) skillAccess(p SkillRef) (*skillstore.Store, event.ProjectID, error) {
	if err := c.recordPerson(p.Token); err != nil {
		return nil, "", err
	}
	if c.s.cfg.Skills == nil {
		return nil, "", fail(rpcServerError, CodeRecordingOff, "recorded skills aren't available in this daemon")
	}
	if err := c.s.cfg.Skills.Available(); err != nil {
		return nil, "", err
	}
	project, err := c.recordProject(p.ProjectID, p.Path)
	return c.s.cfg.Skills, project, err
}
func (c *call) showSkill(project event.ProjectID, v *skillstore.View) {
	c.c.mu.Lock()
	defer c.c.mu.Unlock()
	if c.c.skillShown == nil {
		c.c.skillShown = map[string]skillShown{}
	}
	// Bound memory per connection, just as subscriptions are bounded.
	if len(c.c.skillShown) >= maxSubscriptions {
		c.c.skillShown = map[string]skillShown{}
	}
	c.c.skillShown[skillShownKey(project, v.Name, v.Ref)] = skillShown{hash: v.Meta.PlanHash, active: v.Active, inventory: v.Inventory}
}
func (c *call) requireSkillShown(project event.ProjectID, p SkillMutation) error {
	return c.requireShown(project, p, false)
}

// requireShown consumes what skill.show showed on this connection. A purge is bound
// to the whole inventory, which a stranded skill has without any plan hash.
func (c *call) requireShown(project event.ProjectID, p SkillMutation, purge bool) error {
	c.c.mu.Lock()
	defer c.c.mu.Unlock()
	k := skillShownKey(project, p.Name, p.Version)
	shown, ok := c.c.skillShown[k]
	// Consume before dispatch; a failed mutation requires a fresh review too.
	delete(c.c.skillShown, k)
	if purge {
		ok = ok && p.Inventory != "" && p.Inventory == shown.inventory && p.PlanHash == shown.hash
	} else {
		ok = ok && p.PlanHash != "" && p.PlanHash == shown.hash
	}
	if !ok || p.Active != shown.active {
		return fail(rpcServerError, CodeNotPermitted, "review this exact skill version and hash from this terminal before changing it")
	}
	return nil
}
func skillStoreMethods() []method {
	return []method{
		def("skill.list", grantRecord, (*call).skillList),
		def("skill.scrub.prepare", grantRecord, (*call).skillScrubPrepare),
		def("skill.show", grantRecord, (*call).skillShow),
		def("skill.review", grantRecord, (*call).skillReview),
		def("skill.try", grantRecord, (*call).skillTry),
		def("skill.run", grantRecord, (*call).skillRun),
		def("skill.result", grantRecord, (*call).skillResult),
		def("skill.trial.confirm", grantRecord, (*call).skillConfirmTrial),
		def("skill.accept", grantRecord, func(c *call, p SkillMutation) (Empty, error) { return c.skillMutate(p, "accept") }),
		def("skill.reject", grantRecord, func(c *call, p SkillMutation) (Empty, error) { return c.skillMutate(p, "reject") }),
		def("skill.rollback", grantRecord, func(c *call, p SkillMutation) (Empty, error) { return c.skillMutate(p, "rollback") }),
		def("skill.archive", grantRecord, func(c *call, p SkillMutation) (Empty, error) { return c.skillMutate(p, "archive") }),
		def("skill.purge", grantRecord, (*call).skillPurge),
	}
}
func (c *call) skillList(p SkillRef) (SkillListResult, error) {
	s, prj, err := c.skillAccess(p)
	if err != nil {
		return SkillListResult{}, err
	}
	rows, err := s.List(prj)
	return SkillListResult{rows}, skillErr(err)
}
func (c *call) skillShow(p SkillRef) (*skillstore.View, error) {
	s, prj, err := c.skillAccess(p)
	if err != nil {
		return nil, err
	}
	v, err := s.Show(prj, p.Name, p.Version)
	if err == nil {
		c.showSkill(prj, v)
	}
	return v, skillErr(err)
}
func (c *call) skillReview(p SkillReviewParams) (*skillstore.View, error) {
	s, prj, err := c.skillAccess(p.SkillRef)
	if err != nil {
		return nil, err
	}
	if err = c.requireSkillShown(prj, p.SkillMutation); err != nil {
		return nil, err
	}
	v, err := s.Review(prj, p.Name, p.PlanHash, p.Chips, p.Answers)
	if err == nil {
		c.showSkill(prj, v)
	}
	return v, skillErr(err)
}
func (c *call) skillMutate(p SkillMutation, op string) (Empty, error) {
	s, prj, err := c.skillAccess(p.SkillRef)
	if err != nil {
		return Empty{}, err
	}
	if err = c.requireSkillShown(prj, p); err != nil {
		return Empty{}, err
	}
	return Empty{}, skillErr(s.Mutate(prj, p.Name, p.Version, p.PlanHash, op, p.Active))
}
func (c *call) skillPurge(p SkillMutation) (Empty, error) {
	s, prj, err := c.skillAccess(p.SkillRef)
	if err != nil {
		return Empty{}, err
	}
	if err = c.requireShown(prj, p, true); err != nil {
		return Empty{}, err
	}
	return Empty{}, skillErr(s.Purge(prj, p.Name, p.Inventory))
}
func (c *call) skillTry(p SkillRunParams) (SkillRunResult, error) { return c.startSkill(p, true) }
func (c *call) skillRun(p SkillRunParams) (SkillRunResult, error) { return c.startSkill(p, false) }
func (c *call) startSkill(p SkillRunParams, trial bool) (SkillRunResult, error) {
	s, prj, err := c.skillAccess(p.SkillRef)
	if err != nil {
		return SkillRunResult{}, err
	}
	if err = c.requireSkillShown(prj, p.SkillMutation); err != nil {
		return SkillRunResult{}, err
	}
	if c.s.cfg.SkillRunner == nil {
		return SkillRunResult{}, errors.New("recorded skill runner is unavailable")
	}
	callID, err := browserCallID()
	if err != nil {
		return SkillRunResult{}, err
	}
	id := sessionIDFor(string(callID))
	lease, err := s.BeginRun(prj, p.Name, p.Version, p.PlanHash, trial, id, p.Params)
	if err != nil {
		return SkillRunResult{}, skillErr(err)
	}
	meta := event.SessionMeta{ID: id, Kind: "skillrun", Role: event.RoleSkillrun, ProjectID: prj, Name: p.Name, CreatedAtMs: c.s.now().UnixMilli()}
	log, hold, err := c.s.cfg.Sessions.Create(c.ctx, meta)
	if err != nil {
		lease.Close()
		return SkillRunResult{}, err
	}
	c.s.startedExternal(meta)
	l, err := c.s.hub.adopt(c.ctx, id, log, hold)
	if err != nil {
		lease.Close()
		return SkillRunResult{}, err
	}
	w, err := localWriter(c.ctx, l.w)
	if err != nil {
		lease.Close()
		c.s.hub.done(l)
		return SkillRunResult{}, err
	}
	// A run shows what a skill reads from the person's account: it is shared with
	// nobody, whatever the workspace shares, until its owner says otherwise.
	if _, err = w.once(c.ctx, event.Item{ID: itemIDFor(string(id) + "\x00sharing"), Body: event.Sharing{Action: "override", By: c.c.identity}}, guardNone); err != nil {
		lease.Close()
		c.s.hub.done(l)
		return SkillRunResult{}, err
	}
	c.s.sharingChanged()
	ctx, cancel := context.WithCancel(c.s.runs)
	stop := &runStop{cancel: cancel, done: make(chan struct{})}
	c.s.mu.Lock()
	if c.s.closed {
		c.s.mu.Unlock()
		cancel()
		lease.Close()
		c.s.hub.done(l)
		return SkillRunResult{}, errors.New("daemon is stopping")
	}
	c.s.running[id] = true
	c.s.stops[id] = stop
	w.takeOver()
	c.s.wg.Add(1)
	c.s.mu.Unlock()
	go func() {
		defer c.s.wg.Done()
		defer c.s.hub.done(l)
		defer cancel()
		defer close(stop.done)
		defer lease.Close()
		sink := skillSink{w: w, ctx: ctx}
		result, runErr := c.s.cfg.SkillRunner.RunSkill(ctx, id, sink, skillGate{w: w}, lease)
		days := 0
		if c.s.cfg.SkillCaptureDays != nil {
			days = c.s.cfg.SkillCaptureDays()
		}
		if err := lease.Finish(result, days); err != nil {
			runErr = errors.Join(runErr, err)
		}
		text := "recorded skill finished"
		if result != nil {
			text += ": " + result.Outcome
		}
		if runErr != nil {
			text = "recorded skill stopped; review its trial before trying again"
			c.s.logf("skillrun %s: %v", id, runErr)
		}
		_, _ = w.once(context.Background(), noticeItem("skill-ended", "skill_finished", text), guardNone)
		c.s.mu.Lock()
		delete(c.s.running, id)
		delete(c.s.stops, id)
		w.driven.Store(false)
		c.s.mu.Unlock()
	}()
	return SkillRunResult{id, p.PlanHash}, nil
}

type skillSink struct {
	w   *writer
	ctx context.Context
}

func (s skillSink) Emit(i event.Item) error { _, err := s.w.Append(s.ctx, 0, i); return err }
func (skillSink) EmitDelta(event.Delta)     {}

type skillGate struct{ w *writer }

func (g skillGate) Wait(ctx context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	d, err := (loop.Gate{Log: g.w}).Wait(ctx, r)
	if err != nil {
		_, _ = g.w.once(context.Background(), event.Item{ID: event.ItemID("expired:" + r.ApprovalID), Body: event.Expired(r.ApprovalID, event.ReasonSessionStopped)}, guardNone)
	}
	return d, err
}
func (c *call) skillResult(p SkillResultParams) (SkillResult, error) {
	s, prj, err := c.skillAccess(p.SkillRef)
	if err != nil {
		return SkillResult{}, err
	}
	record, evidence, err := s.Result(prj, p.Name, p.Version, p.SessionID)
	if err == nil && evidence != nil {
		v, e := s.Show(prj, p.Name, p.Version)
		if e != nil {
			return SkillResult{}, skillErr(e)
		}
		c.showSkill(prj, v)
		c.c.mu.Lock()
		k := skillShownKey(prj, p.Name, v.Ref)
		shown := c.c.skillShown[k]
		shown.capture = record.CaptureHash
		shown.session = record.Session
		c.c.skillShown[k] = shown
		c.c.mu.Unlock()
	}
	return SkillResult{record, evidence}, skillErr(err)
}

type SkillConfirmTrialParams struct {
	SkillMutation
	SessionID   event.SessionID `json:"sessionId"`
	CaptureHash string          `json:"captureHash"`
}

func (c *call) skillConfirmTrial(p SkillConfirmTrialParams) (Empty, error) {
	s, prj, err := c.skillAccess(p.SkillRef)
	if err != nil {
		return Empty{}, err
	}
	c.c.mu.Lock()
	shown := c.c.skillShown[skillShownKey(prj, p.Name, p.Version)]
	c.c.mu.Unlock()
	if shown.capture == "" || shown.capture != p.CaptureHash || shown.session != p.SessionID {
		return Empty{}, fail(rpcServerError, CodeNotPermitted, "review these exact trial outputs before confirming them")
	}
	if err = c.requireSkillShown(prj, p.SkillMutation); err != nil {
		return Empty{}, err
	}
	return Empty{}, skillErr(s.ConfirmTrial(prj, p.Name, p.Version, p.PlanHash, p.CaptureHash, p.SessionID))
}
