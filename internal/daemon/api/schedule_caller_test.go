package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/schedule"
)

// A process that opens the socket and isn't a person's is taken to be the session whose
// process it is, or refused. A session can't make or extend a schedule from there, as
// the socket can't ask a person, and may turn back on only one it wrote and paused.

// The cast, beside the person's shell and client.
const (
	aCommand   = 500 // a command a native session ran, which the daemon started
	inCommand  = 501 // `omni schedule create`, as that command ran it
	stray      = 502 // something the daemon started that is no session's command
	reusedPID  = 503 // a pid a session's command once had, now something else's
	underReuse = 504
	noTerminal = 506 // something the wrapped agent started with no terminal
)

type callerCase struct {
	*scheduling
	procs *fakeProcs
	s     Session // a native session, which ran aCommand
	agent *Client // inCommand's client
}

func newCallerCase(t *testing.T) *callerCase {
	t.Helper()
	f := newFakeProcs()
	h := schedulingHarness(t)
	h.c.Close()
	before := h.tune
	h.tune = func(s *Server) {
		before(s)
		s.procs, s.peerOf, s.self = f, f.connected, theDaemon
	}
	h.restart()
	h.c = h.clientAs(f, theirClient, "cli")
	s := h.session(h.c, "s")
	f.put(peer.Process{PID: aCommand, PPID: theDaemon, PGID: aCommand, TPGID: -1}, aCommand)
	f.put(peer.Process{PID: inCommand, PPID: aCommand, PGID: aCommand, TPGID: -1}, aCommand)
	f.put(peer.Process{PID: stray, PPID: theDaemon, PGID: stray, TPGID: -1}, stray)
	f.put(peer.Process{PID: reusedPID, PPID: theDaemon, PGID: reusedPID, TPGID: -1, Start: "now"}, reusedPID)
	f.put(peer.Process{PID: underReuse, PPID: reusedPID, PGID: reusedPID, TPGID: -1}, reusedPID)
	h.seed(s.ID,
		event.ToolCall{ToolCallID: "tc_1", Tool: "bash", ToolKind: event.ToolKindExecute, Status: event.ToolInProgress,
			Process: &event.ProcessRef{PGID: aCommand, Start: "x500"}},
		event.ToolCall{ToolCallID: "tc_0", Tool: "bash", ToolKind: event.ToolKindExecute, Status: event.ToolCompleted,
			Process: &event.ProcessRef{PGID: reusedPID, Start: "then"}})
	return &callerCase{scheduling: h, procs: f, s: s, agent: h.clientAs(f, inCommand, "sh")}
}

func (h *callerCase) workDir() string {
	h.t.Helper()
	dir := filepath.Join(h.home, "work", "d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	return dir
}

func asAgent(key string, p CreateScheduleParams) CreateScheduleParams {
	p.ClientMsgID = key
	if p.Spec.Prompt == "" {
		p.Spec = schedule.Spec{Prompt: "p", Cron: hourly, TimeZone: "UTC"}
	}
	return p
}

// made is a schedule the session asked for through its tools, and a person said yes to.
func (h *callerCase) made(key string) schedule.Schedule {
	h.t.Helper()
	return h.madeBy(h.s.ID, key)
}

func (h *callerCase) madeBy(id event.SessionID, key string) schedule.Schedule {
	h.t.Helper()
	sch, err := h.proposed(id, `{"prompt":"`+key+`","cron":"0 * * * *","timeZone":"UTC","newSession":true}`, "person")
	if err != nil {
		h.t.Fatal(err)
	}
	return sch
}

func (h *callerCase) act(c *Client, id, action string) (schedule.Schedule, error) {
	var out ScheduleResult
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	err := c.Call(ctx, "schedule.update", UpdateScheduleParams{ScheduleID: id, Action: action, By: "1h"}, &out)
	return out.Schedule, err
}

func wantRefused(t *testing.T, err error, code string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Data.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func TestASessionsCommandCantMakeASchedule(t *testing.T) {
	h := newCallerCase(t)
	for name, p := range map[string]CreateScheduleParams{
		"for itself":      {NewSession: true},
		"in a folder":     {Path: h.workDir(), NewSession: true},
		"in a project":    {ProjectID: h.s.ProjectID, NewSession: true},
		"another session": {SessionID: h.session(h.c, "other").ID},
	} {
		e := refused(t, h.agent, "schedule.create", asAgent(name, p), CodeNotPermitted)
		if !strings.Contains(e.Message, "session "+string(h.s.ID)+"'s process can't make a schedule") {
			t.Fatal(e.Message)
		}
	}
	if got := rpc[ListSchedulesResult](t, h.c, "schedule.list", ListSchedulesParams{}).Schedules; len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	// A person's own client still can.
	rpc[ScheduleResult](t, h.c, "schedule.create", CreateScheduleParams{ClientMsgID: "p", Path: h.workDir(), Spec: schedule.Spec{Prompt: "p", Cron: hourly, TimeZone: "UTC"}})
}

func TestAProcessNoSessionCanBePlacedInIsRefused(t *testing.T) {
	h := newCallerCase(t)
	sch := h.made("k")
	for name, pid := range map[string]int{"the daemon's, no session's command": stray, "under a pid a command once had": underReuse} {
		t.Run(name, func(t *testing.T) {
			c := h.clientAs(h.procs, pid, "sh")
			e := refused(t, c, "schedule.create", asAgent("k2", CreateScheduleParams{NewSession: true}), CodeNotPermitted)
			if !strings.Contains(e.Message, "isn't any session's command") {
				t.Fatal(e.Message)
			}
			_, err := h.act(c, sch.ID, scheduleExtend)
			wantRefused(t, err, CodeNotPermitted)
			// Taking a schedule away needs nobody.
			if _, err := h.act(c, sch.ID, schedulePause); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestATaintedSessionsCommandCantMakeResumeOrExtend(t *testing.T) {
	h := newCallerCase(t)
	sch := h.made("k")
	if got, err := h.act(h.agent, sch.ID, schedulePause); err != nil || got.Reason != pausedByWriter {
		t.Fatalf("%+v %v", got, err)
	}
	taint(t, h.harness, h.s.ID)
	_, err := h.act(h.agent, sch.ID, scheduleResume)
	wantRefused(t, err, CodeNotPermitted)
	// A person can, as before.
	if _, err := h.act(h.c, sch.ID, scheduleResume); err != nil {
		t.Fatal(err)
	}
}

// A schedule's session may undo its own pause, and that approves nothing new. What a
// person paused, or what isn't its own, is a person's to turn back on.
func TestASessionResumesOnlyWhatItPausedItself(t *testing.T) {
	h := newCallerCase(t)
	sch := h.made("k")
	// The person's pause is theirs, even over one the session made first.
	if _, err := h.act(h.agent, sch.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	if _, err := h.act(h.c, sch.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	_, err := h.act(h.agent, sch.ID, scheduleResume)
	wantRefused(t, err, CodeNotPermitted)
	if _, err := h.act(h.c, sch.ID, scheduleResume); err != nil {
		t.Fatal(err)
	}

	// Its session is given more, then pauses and resumes it: it keeps what it had.
	h.grant(h.s.ID, "g", h.extraFolder(), event.AccessRO)
	if _, err := h.act(h.agent, sch.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	got, err := h.act(h.agent, sch.ID, scheduleResume)
	if err != nil || got.State != schedule.Active || !slices.Equal(got.Folders, sch.Folders) {
		t.Fatalf("%+v %v, approved %+v", got.Folders, err, sch.Folders)
	}
	// Nor can it run one longer than a person approved, paused by itself or not.
	_, err = h.act(h.agent, sch.ID, scheduleExtend)
	wantRefused(t, err, CodeNotPermitted)
	if _, err := h.act(h.agent, sch.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	_, err = h.act(h.agent, sch.ID, scheduleExtend)
	wantRefused(t, err, CodeNotPermitted)
	if _, err := h.act(h.agent, sch.ID, scheduleResume); err != nil {
		t.Fatal(err)
	}
	// A person's resume approves what it reaches now.
	if _, err := h.act(h.c, sch.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	if got, err = h.act(h.c, sch.ID, scheduleResume); err != nil || len(got.Folders) != len(sch.Folders)+1 {
		t.Fatalf("%+v %v", got.Folders, err)
	}

	// Not one it didn't write.
	theirs := rpc[ScheduleResult](t, h.c, "schedule.create", CreateScheduleParams{ClientMsgID: "p", SessionID: h.s.ID, NewSession: true,
		Spec: schedule.Spec{Prompt: "person's", Cron: hourly, TimeZone: "UTC"}}).Schedule
	if _, err := h.act(h.agent, theirs.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{scheduleResume, scheduleExtend} {
		_, err := h.act(h.agent, theirs.ID, action)
		wantRefused(t, err, CodeNotPermitted)
	}

	// Nor in a turn a schedule started, with nobody there.
	if _, err := h.act(h.agent, sch.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	h.srv.sched.mu.Lock()
	h.srv.sched.firings[h.s.ID] = &firing{id: "sch_x", session: h.s.ID}
	h.srv.sched.mu.Unlock()
	_, err = h.act(h.agent, sch.ID, scheduleResume)
	wantRefused(t, err, CodeNotPermitted)
}

// A wrapped agent's process is its session's.
func TestAWrappedAgentsProcessIsItsSession(t *testing.T) {
	h := newCallerCase(t)
	h.wrap("wrapped")
	holder := os.Getpid()
	h.procs.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: theirClient, TTY: theirTTY}, theirShell)
	h.procs.put(peer.Process{PID: theAgent, PPID: holder, PGID: theAgent, TPGID: theAgent, TTY: sessionTTY}, theAgent)
	h.procs.put(peer.Process{PID: agentsTool, PPID: theAgent, PGID: theAgent, TPGID: theAgent, TTY: sessionTTY}, theAgent)
	h.procs.put(peer.Process{PID: leftTree, PPID: 1, PGID: leftTree, TPGID: theAgent, TTY: sessionTTY}, theAgent)
	h.procs.put(peer.Process{PID: noTerminal, PPID: theAgent, PGID: noTerminal, TPGID: -1}, noTerminal)
	for name, pid := range map[string]int{"a command it ran": agentsTool, "one that left its tree": leftTree, "one with no terminal": noTerminal} {
		t.Run(name, func(t *testing.T) {
			c := h.clientAs(h.procs, pid, "sh")
			e := refused(t, c, "schedule.create", asAgent("k", CreateScheduleParams{Path: h.workDir(), NewSession: true}), CodeNotPermitted)
			if !strings.Contains(e.Message, "session wrapped's process") {
				t.Fatal(e.Message)
			}
		})
	}
}

// A restart holds every schedule for a person, a session's own pause included.
func TestARestartLeavesASessionsOwnPauseToAPerson(t *testing.T) {
	h := newCallerCase(t)
	sch := h.made("k")
	if _, err := h.act(h.agent, sch.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	h.c.Close()
	h.agent.Close()
	h.restart()
	h.c = h.clientAs(h.procs, theirClient, "cli")
	h.agent = h.clientAs(h.procs, inCommand, "sh")
	_, err := h.act(h.agent, sch.ID, scheduleResume)
	wantRefused(t, err, CodeNotPermitted)
	if _, err := h.act(h.c, sch.ID, scheduleResume); err != nil {
		t.Fatal(err)
	}
}

// A session's pause over one already there, a person's, a restart's hold or omni's own,
// doesn't make that pause the session's to undo.
func TestASessionsPauseDoesntTakeOverAnotherPause(t *testing.T) {
	for name, before := range map[string]func(h *callerCase, sch schedule.Schedule){
		"a person's pause": func(h *callerCase, sch schedule.Schedule) {
			if _, err := h.act(h.c, sch.ID, schedulePause); err != nil {
				h.t.Fatal(err)
			}
		},
		"a restart's hold": func(h *callerCase, _ schedule.Schedule) {
			h.c.Close()
			h.agent.Close()
			h.restart()
			h.c = h.clientAs(h.procs, theirClient, "cli")
			h.agent = h.clientAs(h.procs, inCommand, "sh")
		},
		"omni's own pause": func(h *callerCase, sch schedule.Schedule) {
			h.srv.sched.pause(context.Background(), sch, "it failed 3 times in a row")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newCallerCase(t)
			sch := h.made("k")
			before(h, sch)
			was := h.get(sch.ID)
			// Through the socket, and through the session's own tool.
			if _, err := h.act(h.agent, sch.ID, schedulePause); err != nil {
				t.Fatal(err)
			}
			tools := &scheduleTools{e: h.srv.sched, id: h.s.ID, allowed: map[event.ToolCallID]allowedCall{}}
			if _, err := tools.Pause(context.Background(), sch.ID); err != nil {
				t.Fatal(err)
			}
			_, err := h.act(h.agent, sch.ID, scheduleResume)
			wantRefused(t, err, CodeNotPermitted)
			if got := h.get(sch.ID); got.State != schedule.Paused || (was.State == schedule.Paused && got.Reason != was.Reason) {
				t.Fatalf("%+v, was %+v", got, was)
			}
			if _, err := h.act(h.c, sch.ID, scheduleResume); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A child a schedule's run started has nobody there either: it can't turn its own
// schedule back on while that run goes on, and its tools ask for every new one.
func TestAChildOfARunCantTurnOneBackOn(t *testing.T) {
	const kid, kidsCommand, inKids = event.SessionID("ses_kid"), 600, 601
	h := newCallerCase(t)
	h.newChild(h.s.ID, kid, event.ToolCall{ToolCallID: "tc_k", Tool: "bash", ToolKind: event.ToolKindExecute, Status: event.ToolInProgress,
		Process: &event.ProcessRef{PGID: kidsCommand, Start: "x600"}})
	h.procs.put(peer.Process{PID: kidsCommand, PPID: theDaemon, PGID: kidsCommand, TPGID: -1}, kidsCommand)
	h.procs.put(peer.Process{PID: inKids, PPID: kidsCommand, PGID: kidsCommand, TPGID: -1}, kidsCommand)
	c := h.clientAs(h.procs, inKids, "sh")
	sch := h.madeBy(kid, "kid's")
	if _, err := h.act(c, sch.ID, schedulePause); err != nil {
		t.Fatal(err)
	}
	h.srv.sched.mu.Lock()
	h.srv.sched.firings[h.s.ID] = &firing{id: "sch_x", session: h.s.ID}
	h.srv.sched.mu.Unlock()
	_, err := h.act(c, sch.ID, scheduleResume)
	wantRefused(t, err, CodeNotPermitted)
	tools := &scheduleTools{e: h.srv.sched, id: kid, allowed: map[event.ToolCallID]allowedCall{}}
	if p, err := tools.vet(context.Background(), "schedule_create", json.RawMessage(`{"prompt":"p","cron":"0 9 * * *","newSession":true}`)); err != nil || p == nil {
		t.Fatalf("%+v %v", p, err)
	}
	h.srv.sched.mu.Lock()
	delete(h.srv.sched.firings, h.s.ID)
	h.srv.sched.mu.Unlock()
	if got, err := h.act(c, sch.ID, scheduleResume); err != nil || got.State != schedule.Active {
		t.Fatalf("%+v %v", got, err)
	}
}
