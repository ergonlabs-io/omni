package daemon

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/schedule"
)

// askingFiring is a model whose scheduled run wants something a person has to say yes
// to, and which is done once it has any answer.
var askingFiring = scheduleAsk(map[string]any{"prompt": "again tomorrow", "cron": "0 9 * * *"})

// appSchedule makes a schedule the way the app does, a new session in a folder each
// time, and moves the clock to its first run.
func appSchedule(t *testing.T, tr *tree, workspace string) string {
	t.Helper()
	tr.defaultModel = "claude-test"
	sch := nativeCall[api.ScheduleResult](t, tr.c, "schedule.create", api.CreateScheduleParams{
		ClientMsgID: "k", Path: workspace, NewSession: true,
		Spec: schedule.Spec{Prompt: "summarise the invoices", In: "10m", TimeLimit: "30m"},
	}).Schedule
	if len(sch.Folders) != 1 || sch.Folder != workspace {
		t.Fatalf("folders = %+v in %q", sch.Folders, sch.Folder)
	}
	tr.ahead.Store(int64(11 * time.Minute))
	nudge(t, tr, workspace)
	return sch.ID
}

// nudge has the daemon look at the clock now, as making a schedule does.
func nudge(t *testing.T, tr *tree, workspace string) {
	t.Helper()
	nativeCall[api.ScheduleResult](t, tr.c, "schedule.create", api.CreateScheduleParams{
		ClientMsgID: "nudge" + time.Now().Format(time.RFC3339Nano), Path: workspace, NewSession: true,
		Spec: schedule.Spec{Prompt: "far off", In: "720h"},
	})
}

func lastRun(t *testing.T, tr *tree, id string) schedule.Run {
	t.Helper()
	for _, sch := range schedulesOn(t, tr) {
		if sch.ID == id && len(sch.Runs) > 0 {
			return sch.Runs[len(sch.Runs)-1]
		}
	}
	return schedule.Run{}
}

func logText(run schedule.Run) string {
	var b strings.Builder
	for _, step := range run.Log {
		b.WriteString(step.Text + "\n")
	}
	return b.String()
}

// A scheduled run that asks a person and gets no answer says it is waiting, and past
// its time limit is stopped and says why. Nothing it asked for happens.
func TestAScheduledRunNobodyAnswersTimesOut(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, askingFiring)
	workspace := folder(t)
	id := appSchedule(t, tr, workspace)
	var run schedule.Run
	waitFor(t, func() bool {
		run = lastRun(t, tr, id)
		return run.Status == schedule.RunWaiting
	})
	if !strings.Contains(logText(run), "Asked for your approval") || run.EndedAtMs != 0 {
		t.Fatalf("%+v", run)
	}

	tr.ahead.Store(int64(2 * time.Hour))
	nudge(t, tr, workspace)
	waitFor(t, func() bool {
		run = lastRun(t, tr, id)
		return run.Status == schedule.RunTimedOut
	})
	if run.Detail != "waiting for your approval timed out" || run.EndedAtMs == 0 {
		t.Fatalf("%+v", run)
	}
	pending := nativeCall[api.ListApprovalsResult](t, tr.c, "approval.list", api.ListApprovalsParams{SessionID: run.SessionID})
	if len(pending.Approvals) != 0 {
		t.Fatalf("still waiting: %+v", pending)
	}
	for _, sch := range schedulesOn(t, tr) {
		if sch.Prompt == "again tomorrow" {
			t.Fatal("what nobody approved happened")
		}
		if sch.ID == id && (sch.Failures != 1 || sch.LastError != run.Detail) {
			t.Fatalf("%+v", sch)
		}
	}
}

// A run that a safety check held something back from says so, however well the rest of
// it went.
func TestAScheduledRunSaysASafetyCheckBlockedAStep(t *testing.T) {
	user := filepath.Join(t.TempDir(), "policy")
	writePolicyFile(t, user, "tool mcp:omni.schedule/schedule_create * deny\n")
	tr := ruledDaemon(t, api.DefaultTreeLimits(), nil, PolicyFiles{User: user}.For, askingFiring)
	id := appSchedule(t, tr, folder(t))
	var run schedule.Run
	waitFor(t, func() bool {
		run = lastRun(t, tr, id)
		return run.EndedAtMs != 0
	})
	if run.Status != schedule.RunBlocked || !strings.Contains(logText(run), "A safety check blocked a step") {
		t.Fatalf("%+v", run)
	}
}

func TestAScheduledRunThatFinishesSaysWhatItSaid(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(string) replaybackend.Exchange { return text("Three invoices, 420 in all.") })
	id := appSchedule(t, tr, folder(t))
	var run schedule.Run
	waitFor(t, func() bool {
		run = lastRun(t, tr, id)
		return run.EndedAtMs != 0
	})
	if run.Status != schedule.RunDone || run.Answer != "Three invoices, 420 in all." {
		t.Fatalf("%+v", run)
	}
	entries := tr.waitFor(t, run.SessionID, func([]event.Entry) bool { return true })
	if len(entries) == 0 {
		t.Fatal("the run's session is empty")
	}
}
