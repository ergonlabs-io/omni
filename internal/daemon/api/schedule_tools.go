package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/schedule"
)

// scheduleTools is the daemon's side of the schedule tools, for one session. An agent
// proposes here, and what stands between that and a schedule is a person: nothing a
// model sends can say it has been approved, because that arrives in Approved, for the
// call that was asked about, and the session is who the connection belongs to.
type scheduleTools struct {
	e  *scheduler
	id event.SessionID

	// quoted says a session's words went out through these tools, which taints this
	// session like any other outside content. It stays said: a run taints once.
	quoted atomic.Bool

	mu      sync.Mutex
	allowed map[event.ToolCallID]allowedCall
}

// allowedCall is what a person let through, for the one call that can use it.
type allowedCall struct {
	args [sha256.Size]byte
	by   string
}

var _ bridge.Schedules = (*scheduleTools)(nil)

func newScheduleTools(e *scheduler, id event.SessionID) mcp.Server {
	t := &scheduleTools{e: e, id: id, allowed: map[event.ToolCallID]allowedCall{}}
	return mcp.OwnServer(bridge.ScheduleServer, &mcp.Own{
		Open:     func() sdk.Transport { return bridge.OpenSchedules(t) },
		Vet:      t.vet,
		Approved: t.approved,
		Quotes:   t.quoted.Load,
		Doing:    bridge.ScheduleDoing,
	})
}

// proposal is what a session asks for. There's nowhere in it to ask for a folder, a
// grant or a model, and anything else it says is refused.
type proposal struct {
	schedule.Spec
	NewSession bool `json:"newSession"`
}

func readProposal(args json.RawMessage) (proposal, error) {
	var p proposal
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return p, fmt.Errorf("bad arguments: %v", err)
	}
	return p, nil
}

// plan is the schedule a proposal comes to, from this session.
func (t *scheduleTools) plan(ctx context.Context, args json.RawMessage) (schedule.Schedule, proposal, error) {
	s := t.e.s
	p, err := readProposal(args)
	if err != nil {
		return schedule.Schedule{}, p, err
	}
	meta, err := s.cfg.Sessions.Get(ctx, t.id)
	if err != nil {
		return schedule.Schedule{}, p, err
	}
	if err := runsSchedules(meta, p.NewSession); err != nil {
		return schedule.Schedule{}, p, err
	}
	sch, err := schedule.Plan(p.Spec, s.now())
	if err != nil {
		return schedule.Schedule{}, p, err
	}
	sch.ProjectID, sch.SessionID, sch.NewSession = meta.ProjectID, t.id, p.NewSession
	if err := t.e.mayRun(ctx, sch); err != nil {
		return schedule.Schedule{}, p, err
	}
	return sch, p, t.e.room(meta.ProjectID)
}

// vet is what mcp asks before a call goes ahead. Only making a schedule needs a person:
// the rest of these tools can only see this session's or take away.
func (t *scheduleTools) vet(ctx context.Context, tool string, args json.RawMessage) (*mcp.Proposal, error) {
	if tool != bridge.ToolScheduleCreate {
		return nil, nil
	}
	sch, p, err := t.plan(ctx, args)
	if err != nil {
		return nil, err
	}
	short, err := t.short(ctx, sch, p)
	if err != nil {
		return nil, err
	}
	if short {
		return nil, nil
	}
	terms := &event.ScheduleTerms{When: sch.When(), Title: sch.Title, Prompt: sch.Prompt, Check: sch.Check, Cron: sch.Cron,
		Where: sch.Where(), Limits: sch.Limit(), Watch: sch.Watch(), Awake: sch.Awake()}
	return &mcp.Proposal{Title: sch.Terms(), Command: shown(sch), Schedule: terms}, nil
}

// shown is the words a model wrote that a person is agreeing to, in full and exactly.
// A recurring schedule's timetable is quoted too: the terms above say it in words,
// which can't say every timetable, so the exact one is here for the person to check.
func shown(sch schedule.Schedule) string {
	out := ""
	if sch.Title != "" {
		out = "title " + strconv.Quote(sch.Title) + " then "
	}
	if sch.Recurring() {
		out += "timetable " + strconv.Quote(sch.Cron) + " then "
	}
	if sch.Check == "" {
		if out == "" {
			return strconv.Quote(sch.Prompt)
		}
		return out + "prompt " + strconv.Quote(sch.Prompt)
	}
	return out + "check " + strconv.Quote(sch.Check) + " then prompt " + strconv.Quote(sch.Prompt)
}

// short is the one schedule that needs nobody: "check back in ten minutes", in this
// session, with a person here to see it. A session that holds outside content doesn't
// get it, nor does one in a tree a schedule's run started, as a chain of these would be
// a recurring schedule that no person had looked at.
func (t *scheduleTools) short(ctx context.Context, sch schedule.Schedule, p proposal) (bool, error) {
	e := t.e
	if p.In == "" || p.NewSession || sch.Recurring() || sch.NextAtMs-e.s.now().UnixMilli() >= schedule.Short.Milliseconds() {
		return false, nil
	}
	if !e.s.hub.attached(t.id) {
		return false, nil
	}
	if firing, err := e.firingTree(ctx, t.id); err != nil || firing {
		return false, err
	}
	tainted, err := e.tainted(ctx, t.id)
	return !tainted, err
}

func (t *scheduleTools) approved(call event.ToolCallID, tool string, args json.RawMessage, by string) {
	if tool != bridge.ToolScheduleCreate {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.allowed[call] = allowedCall{terms(args), by}
}

// terms is what a call asks for, however it was spelled on the way here.
func terms(args json.RawMessage) [sha256.Size]byte {
	var compact bytes.Buffer
	if err := json.Compact(&compact, args); err != nil {
		return sha256.Sum256(args)
	}
	return sha256.Sum256(compact.Bytes())
}

// take is the approval for a call, which can only be used once and for what was shown.
func (t *scheduleTools) take(call event.ToolCallID, args json.RawMessage) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, ok := t.allowed[call]
	delete(t.allowed, call)
	if !ok || a.args != terms(args) {
		return "", errors.New("this call wasn't approved, so nothing was scheduled")
	}
	return a.by, nil
}

// Create implements bridge.Schedules. The prompt keeps its author, and whether that
// session held outside content when this was approved, wherever it goes from here.
func (t *scheduleTools) Create(ctx context.Context, call event.ToolCallID, args json.RawMessage) (string, error) {
	by, err := t.take(call, args)
	if err != nil {
		return "", err
	}
	sch, p, err := t.plan(ctx, args)
	if err != nil {
		return "", err
	}
	// Taint is read again after any yes, so one taken in since is marked on it. One
	// nobody was asked about has to still be the short one nobody needs, or the call is
	// refused: the session may have taken in outside content since it was checked.
	tainted, err := t.e.tainted(ctx, t.id)
	if err != nil {
		return "", err
	}
	if by == "" {
		if short, err := t.short(ctx, sch, p); err != nil || !short {
			return "", cmp.Or(err, errors.New("this call needs a person's yes now, as this session has changed since it was checked: call it again to ask them"))
		}
	}
	sch.ID = scheduleID("session\x00" + string(t.id) + "\x00" + string(call))
	sch.Author = schedule.Author{Kind: schedule.AuthorAgent, Session: t.id, Tainted: tainted}
	sch.ApprovedBy = by
	if sch.Folders, err = t.e.reach(ctx, sch); err != nil {
		return "", err
	}
	if err := t.e.add(sch); err != nil {
		return "", err
	}
	return toolAnswer(struct {
		ID        string `json:"id"`
		State     string `json:"state"`
		NextAtMs  int64  `json:"nextAtMs"`
		ExpiresAt int64  `json:"expiresAtMs,omitempty"`
		Ends      string `json:"ends,omitempty"`
		Note      string `json:"note"`
	}{sch.ID, sch.State, sch.NextAtMs, sch.ExpiresAtMs, endsWords(sch), scheduleNote})
}

// endsWords is what the agent has to tell the person about a repeating schedule: when it
// stops, which is not when they might think. "Every Monday" made on a Tuesday for the
// default week runs once, and the person has only the agent's words to go on besides the
// approval.
func endsWords(sch schedule.Schedule) string {
	if !sch.Recurring() || sch.ExpiresAtMs == 0 {
		return ""
	}
	loc, err := schedule.Location(sch.TimeZone)
	if err != nil {
		loc = time.Local
	}
	return "This schedule ends on " + time.UnixMilli(sch.ExpiresAtMs).In(loc).Format("Monday 2 January 2006") + ", and stops running after that unless a person extends it. Tell the person this date in your reply. If it is earlier than the end they asked for, it is because schedules end after 30 days at most: say so."
}

// mine reports whether a schedule is any of this session's business: it wrote it, or
// it runs here. Another session's prompt is another session's text.
func (t *scheduleTools) mine(sch schedule.Schedule) bool {
	return sch.Author.Session == t.id || (sch.SessionID == t.id && !sch.NewSession)
}

// List implements bridge.Schedules.
func (t *scheduleTools) List(context.Context) (string, error) {
	out := []schedule.Schedule{}
	for _, sch := range t.e.list() {
		if t.mine(sch) {
			out = append(out, t.e.view(sch))
			// What a session wrote, or what a failed turn left behind, isn't omni's text.
			if sch.Author.Kind == schedule.AuthorAgent || sch.LastError != "" {
				t.quoted.Store(true)
			}
		}
	}
	return toolAnswer(struct {
		Schedules []schedule.Schedule `json:"schedules"`
		Note      string              `json:"note"`
	}{out, scheduleNote})
}

// written finds a schedule this session wrote, which is all it can change.
func (t *scheduleTools) written(id string) error {
	sch, err := t.e.get(id)
	if err != nil || sch.Author.Session != t.id {
		return fmt.Errorf("this session wrote no schedule %q", id)
	}
	return nil
}

// Pause implements bridge.Schedules.
func (t *scheduleTools) Pause(_ context.Context, id string) (string, error) {
	if err := t.written(id); err != nil {
		return "", err
	}
	if err := t.e.pauseBy(pausedByWriter, id); err != nil {
		return "", err
	}
	return toolAnswer(struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}{id, schedule.Paused})
}

// Delete implements bridge.Schedules.
func (t *scheduleTools) Delete(_ context.Context, id string) (string, error) {
	if err := t.written(id); err != nil {
		return "", err
	}
	if err := t.e.remove(id); err != nil {
		return "", err
	}
	return toolAnswer(struct {
		ID      string `json:"id"`
		Deleted bool   `json:"deleted"`
	}{id, true})
}

func toolAnswer(v any) (string, error) {
	out, err := json.Marshal(v)
	return string(out), err
}
