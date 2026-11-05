package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

func TestPlanWrappedPlacesASessionInItsProject(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(t.TempDir(), "shop-api")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Not a model the agent is running, so it stays out of the meta.
	store := project.NewStore(home)
	p, err := store.ResolveOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	model := "project-default"
	if _, err := store.Update(p.ID, project.Update{Defaults: &project.Defaults{Model: model}}); err != nil {
		t.Fatal(err)
	}

	plan := PlanWrapped(home, dir)
	if plan.Warning != "" || len(plan.Notices) != 0 {
		t.Errorf("warning %q, notices %+v", plan.Warning, plan.Notices)
	}
	meta := event.SessionMeta{ID: "s1"}
	plan.Fill(&meta)
	if meta.ProjectID != p.ID || len(meta.Folders) != 1 {
		t.Errorf("meta %+v", meta)
	}
	if meta.Model != "" {
		t.Errorf("model %q", meta.Model)
	}
}

func TestPlanWrappedAppliesRepoRules(t *testing.T) {
	dir := t.TempDir()
	conf := "read_only = [\"docs\", \"../out\"]\n"
	if err := os.WriteFile(filepath.Join(dir, ".omni.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	plan := PlanWrapped(t.TempDir(), dir)
	meta := event.SessionMeta{ID: "s1"}
	plan.Fill(&meta)
	if len(meta.Folders) != 2 || meta.Folders[1].Access != event.AccessRO {
		t.Errorf("folders %+v", meta.Folders)
	}
	if len(plan.Notices) != 1 || plan.Notices[0].Body.(event.Notice).Code != "repo_rule_ignored" {
		t.Errorf("notices %+v", plan.Notices)
	}
}

func TestPlanWrappedGoesOnWithoutAProject(t *testing.T) {
	t.Run("too broad", func(t *testing.T) {
		user, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", user)
		plan := PlanWrapped(t.TempDir(), user)
		if !strings.Contains(plan.Warning, "too broad") {
			t.Errorf("warning %q", plan.Warning)
		}
		if len(plan.Notices) != 1 || plan.Notices[0].Body.(event.Notice).Text != plan.Warning {
			t.Errorf("notices %+v", plan.Notices)
		}
		meta := event.SessionMeta{ID: "s1"}
		plan.Fill(&meta)
		if meta.ProjectID != "" {
			t.Errorf("meta %+v", meta)
		}
	})

	// No project store to be had, for whatever reason: the same, in other words.
	t.Run("unreadable store", func(t *testing.T) {
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "projects"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		plan := PlanWrapped(home, t.TempDir())
		if !strings.Contains(plan.Warning, "no project") {
			t.Errorf("warning %q", plan.Warning)
		}
	})
}

func TestPlanWrappedNudgeIsOffUnlessTheProjectRecordSaysSo(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(t.TempDir(), "shop-api")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store := project.NewStore(home)
	p, err := store.ResolveOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if PlanWrapped(home, dir).Nudge {
		t.Fatal("a new project nudges")
	}
	if _, err := store.Update(p.ID, project.Update{Defaults: &project.Defaults{Nudge: true}}); err != nil {
		t.Fatal(err)
	}
	if !PlanWrapped(home, dir).Nudge {
		t.Fatal("the project's opt-in was not read")
	}
}
