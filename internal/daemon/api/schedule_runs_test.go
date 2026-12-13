package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/schedule"
)

const hourly = "0 * * * *"

func (h *scheduling) runsOf(id string) []schedule.Run {
	h.t.Helper()
	return h.get(id).Runs
}

// statuses is each run's status, and how many times a missed one stands for.
func statuses(runs []schedule.Run) []string {
	out := []string{}
	for _, r := range runs {
		s := r.Status
		if r.Times > 0 {
			s += "x" + string(rune('0'+r.Times))
		}
		out = append(out, s)
	}
	return out
}

func wantStatuses(t *testing.T, runs []schedule.Run, want ...string) {
	t.Helper()
	if got := statuses(runs); !slices.Equal(got, want) {
		t.Fatalf("runs = %v, want %v: %+v", got, want, runs)
	}
}

// appSchedule is one as the app makes it: a folder, and a new session each time.
func (h *scheduling) appSchedule(spec schedule.Spec) (schedule.Schedule, string) {
	h.t.Helper()
	dir := filepath.Join(h.home, "work", "invoices")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	return rpc[ScheduleResult](h.t, h.c, "schedule.create", CreateScheduleParams{
		ClientMsgID: spec.Prompt + spec.In + spec.Cron, Path: dir, NewSession: true, Spec: spec,
	}).Schedule, dir
}

func TestARunSaysDoneOrFailed(t *testing.T) {
	h := schedulingHarness(t)
	sch, dir := h.appSchedule(schedule.Spec{Prompt: "p", Cron: hourly, TimeZone: "UTC"})
	if sch.Folder != dir {
		t.Fatalf("folder = %q", sch.Folder)
	}
	h.clock.go2(scheduleStart.Add(time.Hour + time.Minute))
	h.settled()
	h.native.mu.Lock()
	h.native.fail = errors.New("the model is down")
	h.native.mu.Unlock()
	h.clock.go2(scheduleStart.Add(2*time.Hour + time.Minute))
	h.settled()
	runs := h.runsOf(sch.ID)
	wantStatuses(t, runs, schedule.RunDone, schedule.RunFailed)
	if runs[0].SessionID == "" || runs[0].EndedAtMs == 0 || runs[0].Detail != "" || runs[1].Detail != "the model is down" || runs[0].SessionID == runs[1].SessionID {
		t.Fatalf("%+v", runs)
	}
}

func TestARunOverItsSpendingLimitSaysSoPlainly(t *testing.T) {
	h := schedulingHarness(t)
	h.native.spend = 5000
	sch, _ := h.appSchedule(schedule.Spec{Prompt: "p", In: "10m", MaxTokensPerFiring: 100})
	h.clock.go2(scheduleStart.Add(11 * time.Minute))
	h.settled()
	runs := h.runsOf(sch.ID)
	wantStatuses(t, runs, schedule.RunFailed)
	if runs[0].Detail != overSpent {
		t.Fatalf("%+v", runs)
	}
}

func TestTimesTheMachineSleptThroughAreListed(t *testing.T) {
	h := schedulingHarness(t)
	run, _ := h.appSchedule(schedule.Spec{Prompt: "run late", Cron: hourly, TimeZone: "UTC"})
	skip, _ := h.appSchedule(schedule.Spec{Prompt: "skip", Cron: "30 * * * *", TimeZone: "UTC", OnMissed: schedule.MissedSkip})
	once, _ := h.appSchedule(schedule.Spec{Prompt: "once", In: "10m", OnMissed: schedule.MissedSkip})
	h.clock.go2(scheduleStart.Add(5*time.Hour + 45*time.Minute))
	h.settled()

	// 11:00 to 15:00 went by: the last runs late, and the four before it didn't run.
	runs := h.runsOf(run.ID)
	wantStatuses(t, runs, "missedx4", schedule.RunDone)
	if !strings.Contains(runs[0].Detail, "asleep") || runs[1].LateMs == 0 {
		t.Fatalf("%+v", runs)
	}
	// 10:30 to 15:30, and none of them runs.
	wantStatuses(t, h.runsOf(skip.ID), "missedx6")
	wantStatuses(t, h.runsOf(once.ID), "missedx1")
	if got := h.get(once.ID); got.State != schedule.Done {
		t.Fatalf("a one-shot that was skipped is %s", got.State)
	}
}

func TestAScheduleHeldByARestartShowsWhatDidntRun(t *testing.T) {
	h := schedulingHarness(t)
	sch, _ := h.appSchedule(schedule.Spec{Prompt: "p", Cron: hourly, TimeZone: "UTC"})
	h.restart2()
	h.clock.go2(scheduleStart.Add(2*time.Hour + 30*time.Minute))
	h.pass()
	got := h.get(sch.ID)
	wantStatuses(t, got.Runs, "missedx1")
	if got.State != schedule.Held || !strings.Contains(got.Runs[0].Detail, "turn it on") {
		t.Fatalf("%+v", got)
	}
	h.update(sch.ID, scheduleResume, "")
	h.settled()
	wantStatuses(t, h.runsOf(sch.ID), "missedx1", schedule.RunDone)
}

func TestARunStillGoingMakesTheNextOneNotRun(t *testing.T) {
	h := schedulingHarness(t)
	hold := make(chan struct{})
	h.native.hold = hold
	sch, _ := h.appSchedule(schedule.Spec{Prompt: "p", Cron: hourly, TimeZone: "UTC", TimeLimit: "24h"})
	h.clock.go2(scheduleStart.Add(time.Hour + time.Minute))
	h.pass()
	wantStatuses(t, h.runsOf(sch.ID), schedule.RunRunning)
	h.clock.go2(scheduleStart.Add(2*time.Hour + time.Minute))
	h.pass()
	runs := h.runsOf(sch.ID)
	wantStatuses(t, runs, schedule.RunRunning, "missedx1")
	if !strings.Contains(runs[1].Detail, "still going") {
		t.Fatalf("%+v", runs)
	}
	close(hold)
	h.settled()
}

// A loop that doesn't answer an interrupt is ended anyway, so no run outlives its
// limit by more than the grace.
func TestARunThatWontStopIsEndedAtItsTimeLimit(t *testing.T) {
	h := schedulingHarness(t)
	hold := make(chan struct{})
	h.native.hold = hold
	sch, _ := h.appSchedule(schedule.Spec{Prompt: "p", Cron: hourly, TimeZone: "UTC", TimeLimit: "10m"})
	start := scheduleStart.Add(time.Hour + time.Minute)
	h.clock.go2(start)
	h.pass()
	h.clock.go2(start.Add(10*time.Minute - time.Second))
	h.pass()
	session := h.runsOf(sch.ID)[0].SessionID
	if h.notice(session, noticeInterrupt) != nil {
		t.Fatal("stopped before its limit")
	}
	h.clock.go2(start.Add(10 * time.Minute))
	h.pass()
	if h.notice(session, noticeInterrupt) == nil {
		t.Fatal("not interrupted at its limit")
	}
	wantStatuses(t, h.runsOf(sch.ID), schedule.RunRunning)
	h.clock.go2(start.Add(10*time.Minute + stopGrace))
	h.pass()
	runs := h.runsOf(sch.ID)
	wantStatuses(t, runs, schedule.RunTimedOut)
	if runs[0].Detail != timedOutWorking || h.notice(session, noticeCancelled) == nil {
		t.Fatalf("%+v", runs)
	}
	if n := h.left(func(e *scheduler) int { return len(e.firings) }); n != 0 {
		t.Fatalf("%d firings left", n)
	}
	close(hold)
}

func TestARunAPersonStoppedSaysSo(t *testing.T) {
	h := schedulingHarness(t)
	hold := make(chan struct{})
	h.native.hold = hold
	sch, _ := h.appSchedule(schedule.Spec{Prompt: "p", In: "10m"})
	h.clock.go2(scheduleStart.Add(11 * time.Minute))
	h.pass()
	session := h.runsOf(sch.ID)[0].SessionID
	if !pollUntil(testTimeout, func() bool { return h.native.turns.Load() == 1 }) {
		t.Fatal("no turn")
	}
	rpc[CancelResult](t, h.c, "session.cancel", CancelParams{SessionID: session, ClientMsgID: "stop"})
	close(hold)
	h.settled()
	wantStatuses(t, h.runsOf(sch.ID), schedule.RunStopped)
}

func TestPauseAndDeleteStopWhatIsToCome(t *testing.T) {
	h := schedulingHarness(t)
	paused, _ := h.appSchedule(schedule.Spec{Prompt: "paused", Cron: hourly, TimeZone: "UTC"})
	deleted, _ := h.appSchedule(schedule.Spec{Prompt: "deleted", Cron: hourly, TimeZone: "UTC"})
	h.update(paused.ID, schedulePause, "")
	rpc[Empty](t, h.c, "schedule.delete", ScheduleRef{ScheduleID: deleted.ID})
	h.clock.go2(scheduleStart.Add(3 * time.Hour))
	h.settled()
	h.wantTurns(0)
	got := rpc[ListSchedulesResult](t, h.c, "schedule.list", ListSchedulesParams{}).Schedules
	if len(got) != 1 || got[0].ID != paused.ID || got[0].State != schedule.Paused || len(got[0].Runs) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestATimeLimitHasBounds(t *testing.T) {
	for _, bad := range []string{"30s", "25h", "soon"} {
		if _, err := schedule.Plan(schedule.Spec{Prompt: "p", In: "10m", TimeLimit: bad}, scheduleStart); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	sch, err := schedule.Plan(schedule.Spec{Prompt: "p", In: "10m"}, scheduleStart)
	if err != nil || sch.TimeLimit() != schedule.DefaultTimeLimit {
		t.Fatalf("%v %v", sch.TimeLimit(), err)
	}
}

// A process a session started has the socket and the owner's grants. It still can't
// say that something may run with nobody there.
func TestOnlyAPersonMakesOrResumesASchedule(t *testing.T) {
	const fromSession = agentsTool
	f := newFakeProcs()
	h := schedulingHarness(t)
	h.c.Close()
	before := h.tune
	h.tune = func(s *Server) {
		before(s)
		s.procs, s.peerOf, s.self = f, f.connected, theDaemon
	}
	h.restart()
	f.put(peer.Process{PID: fromSession, PPID: theDaemon, PGID: fromSession, TPGID: -1}, fromSession)
	person := h.clientAs(f, theirClient, "cli")
	agent := h.clientAs(f, fromSession, "sh")

	dir := filepath.Join(h.home, "work", "d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	create := CreateScheduleParams{ClientMsgID: "k", Path: dir, Spec: schedule.Spec{Prompt: "p", Cron: hourly}}
	refused(t, agent, "schedule.create", create, CodeNotPermitted)
	sch := rpc[ScheduleResult](t, person, "schedule.create", create).Schedule
	rpc[ScheduleResult](t, agent, "schedule.update", UpdateScheduleParams{ScheduleID: sch.ID, Action: schedulePause})
	refused(t, agent, "schedule.update", UpdateScheduleParams{ScheduleID: sch.ID, Action: scheduleResume}, CodeNotPermitted)
	refused(t, agent, "schedule.update", UpdateScheduleParams{ScheduleID: sch.ID, Action: scheduleExtend, By: "1h"}, CodeNotPermitted)
	rpc[ScheduleResult](t, person, "schedule.update", UpdateScheduleParams{ScheduleID: sch.ID, Action: scheduleResume})
}

func (h *scheduling) grant(id event.SessionID, msg, path string, access event.FolderAccess) {
	h.t.Helper()
	rpc[SeqResult](h.t, h.c, "session.grantFolder", GrantFolderParams{SessionID: id, ClientMsgID: msg, Path: path, Access: access})
}

func (h *scheduling) extraFolder() string {
	h.t.Helper()
	dir := filepath.Join(h.home, "elsewhere")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	return dir
}

func TestANewSessionNeverHasAFolderGrantedSinceApproval(t *testing.T) {
	h := schedulingHarness(t)
	s := h.session(h.c, "s")
	sch := h.create(schedule.Spec{Prompt: "p", In: "10m"}, s.ID, true)
	extra := h.extraFolder()
	h.grant(s.ID, "g", extra, event.AccessRW)
	h.clock.go2(scheduleStart.Add(11 * time.Minute))
	h.settled()
	meta, err := h.store.Get(context.Background(), firingSession(sch.ID, time.UnixMilli(sch.NextAtMs)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(meta.Folders, sch.Folders) || len(meta.Folders) == 0 {
		t.Fatalf("folders = %+v, approved %+v", meta.Folders, sch.Folders)
	}
}

func TestAFiringIntoASessionGivenMoreFoldersPausesUntilResumed(t *testing.T) {
	h := schedulingHarness(t)
	s := h.session(h.c, "s")
	sch := h.create(schedule.Spec{Prompt: "p", Cron: hourly, TimeZone: "UTC"}, s.ID, false)
	h.grant(s.ID, "g", h.extraFolder(), event.AccessRO)
	h.clock.go2(scheduleStart.Add(time.Hour + time.Minute))
	h.settled()
	h.wantTurns(0)
	got := h.get(sch.ID)
	if got.State != schedule.Paused || got.Reason != widened {
		t.Fatalf("%+v", got)
	}
	if again := h.update(sch.ID, scheduleResume, ""); len(again.Folders) != len(sch.Folders)+1 {
		t.Fatalf("resume didn't approve the folders it has now: %+v", again.Folders)
	}
	h.settled()
	h.wantTurns(1)
}

// A run the daemon went down in the middle of is listed as one that didn't finish, not
// as running for ever.
func TestARunCutShortByARestartSaysSo(t *testing.T) {
	h := schedulingHarness(t)
	hold := make(chan struct{})
	h.native.hold = hold
	sch, _ := h.appSchedule(schedule.Spec{Prompt: "p", In: "10m"})
	h.clock.go2(scheduleStart.Add(11 * time.Minute))
	h.pass()
	if !pollUntil(testTimeout, func() bool { return h.native.turns.Load() == 1 }) {
		t.Fatal("no turn")
	}
	h.restart2()
	close(hold)
	h.pass()
	runs := h.runsOf(sch.ID)
	wantStatuses(t, runs, schedule.RunFailed)
	if !strings.Contains(runs[0].Detail, "stopped before this run finished") || runs[0].EndedAtMs == 0 {
		t.Fatalf("%+v", runs)
	}
}
