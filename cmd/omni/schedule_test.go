package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/schedule"
)

func TestScheduleUsage(t *testing.T) {
	t.Parallel()
	env := []string{config.HomeEnvVar + "=" + t.TempDir()}
	for _, args := range [][]string{
		{"schedule"},
		{"schedule", "fly"},
		{"schedule", "create"},
		{"schedule", "create", "a", "b", "--in", "10m"},
		{"schedule", "create", "p", "--nonsense"},
		{"schedule", "create", "p", "--max-tokens", "lots"},
		{"schedule", "pause"},
		{"schedule", "extend", "sch_a"},
		{"schedule", "delete"},
		{"schedule", "list", "extra"},
	} {
		if out, stderr, err := omni(t, env, args...); err == nil || out != "" || stderr == "" {
			t.Errorf("%v: %q, %q, %v", args, out, stderr, err)
		}
	}
	if out, _, err := omni(t, env, "schedule", "--help"); err != nil || !strings.Contains(out, "awake machine") || !strings.Contains(out, "restart holds") {
		t.Fatalf("%q, %v", out, err)
	}
}

func TestOmniSchedule(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	startServe(t, home)
	dir := workDir(t)

	out, stderr, err := omni(t, env, "schedule", "create", "summarise it", "--cron", "0 9 * * *", "--tz", "UTC", "--path", dir)
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	id, _, _ := strings.Cut(out, "\t")
	if !strings.HasPrefix(id, "sch_") || !strings.Contains(out, "active") || !strings.Contains(out, "summarise it") {
		t.Fatal(out)
	}

	out, stderr, err = omni(t, env, "schedule", "list")
	if err != nil || !strings.Contains(out, id) {
		t.Fatalf("%q, %q, %v", out, stderr, err)
	}
	if !strings.Contains(stderr, "awake machine") || !strings.Contains(stderr, "restart holds") {
		t.Fatalf("the list doesn't say what it depends on: %s", stderr)
	}

	if out, stderr, err = omni(t, env, "schedule", "pause", id); err != nil || !strings.Contains(out, schedule.Paused) {
		t.Fatalf("%q, %q, %v", out, stderr, err)
	}
	if out, stderr, err = omni(t, env, "schedule", "resume", id); err != nil || !strings.Contains(out, schedule.Active) {
		t.Fatalf("%q, %q, %v", out, stderr, err)
	}
	if out, stderr, err = omni(t, env, "schedule", "extend", id, "--by", "48h"); err != nil {
		t.Fatalf("%q, %q, %v", out, stderr, err)
	}
	out, stderr, err = omni(t, env, "schedule", "list", "--json")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	var got api.ListSchedulesResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Schedules) != 1 || got.Schedules[0].Author.Kind != schedule.AuthorPerson {
		t.Fatalf("%+v", got)
	}
	if _, stderr, err = omni(t, env, "schedule", "delete", id); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if _, stderr, err = omni(t, env, "schedule", "create", "p", "--cron", "0 9 * * *", "--check", "true", "--path", dir); err == nil || !strings.Contains(stderr, "needs sessionId") {
		t.Fatalf("%q, %v", stderr, err)
	}
	if out, _, _ = omni(t, env, "schedule", "list"); out != "" {
		t.Fatal(out)
	}
	if _, stderr, err = omni(t, env, "schedule", "create", "often", "--cron", "* * * * *", "--path", dir); err == nil || !strings.Contains(stderr, "at most") {
		t.Fatalf("%q, %v", stderr, err)
	}
}

func TestARowShowsACheckAndWhoWroteIt(t *testing.T) {
	t.Parallel()
	row := scheduleRow(schedule.Schedule{ID: "sch_a", Check: "make\x1b[2J test", Wake: schedule.WakeFailure, Prompt: "p", Author: schedule.Author{Kind: schedule.AuthorAgent, Session: "ses_a"}})
	author, check := strings.Index(row, "written by session ses_a"), strings.Index(row, "check ")
	if author < 0 || check < author || !strings.Contains(row, "waking on failure") || strings.ContainsRune(row, '\x1b') {
		t.Fatalf("%q", row)
	}
}

func TestARowSaysAnAgentWroteIt(t *testing.T) {
	t.Parallel()
	row := scheduleRow(schedule.Schedule{ID: "sch_a", State: schedule.Held, Prompt: "p\x1b[2Jq", Reason: "held", Author: schedule.Author{Kind: schedule.AuthorAgent, Session: "ses_a"}})
	if !strings.Contains(row, "written by session ses_a") || strings.ContainsRune(row, '\x1b') {
		t.Fatalf("%q", row)
	}
}
