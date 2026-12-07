package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// projectWith makes a project over a fresh folder with these settings, in a home
// whose omni.conf is conf.
func projectWith(t *testing.T, conf, settings string) (*Projects, project.Project, string) {
	t.Helper()
	home := t.TempDir()
	t.Chdir(t.TempDir())
	if conf != "" {
		if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := NewProjects(home, nil)
	dir := folder(t)
	p, err := s.projects.Create("c1", "shop", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	if settings != "" {
		if p, err = s.projects.SetSettings(p.ID, settings, -1); err != nil {
			t.Fatal(err)
		}
	}
	return s, p, dir
}

func TestProjectSettingsShapeASession(t *testing.T) {
	extra := folder(t)
	s, p, dir := projectWith(t, "", `
read_only = ["docs"]

[native]
model = "project-model"

[sandbox]
writable = ["`+extra+`"]
`)
	models := Models{Home: s.home}
	s.DefaultModel = models.DefaultIn
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta, _, err := s.PlanSession(event.SessionMeta{ProjectID: p.ID, Kind: api.NativeKind}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Model != "project-model" || meta.ModelFrom != event.ModelFromProject {
		t.Errorf("model = %q from %q", meta.Model, meta.ModelFrom)
	}
	if !slices.Contains(meta.Folders, rw(extra)) || !slices.Contains(meta.Folders, ro(filepath.Join(dir, "docs"))) {
		t.Errorf("folders = %v", meta.Folders)
	}

	// A model the client names is the session's, and doesn't follow the project.
	meta, _, err = s.PlanSession(event.SessionMeta{ProjectID: p.ID, Model: "mine"}, dir)
	if err != nil || meta.Model != "mine" || meta.ModelFrom != "" {
		t.Errorf("named model = %q from %q, %v", meta.Model, meta.ModelFrom, err)
	}
}

// A project's writable folders can't undo a repo's read_only.
func TestProjectCantLoosenARepoReadOnly(t *testing.T) {
	s, p, dir := projectWith(t, "", "")
	vendor := filepath.Join(dir, "vendor")
	if err := os.MkdirAll(vendor, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".omni.conf"), []byte("read_only = [\"vendor\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.projects.SetSettings(p.ID, "[sandbox]\nwritable = [\""+vendor+"\"]\n", -1); err != nil {
		t.Fatal(err)
	}
	meta, _, err := s.PlanSession(event.SessionMeta{ProjectID: p.ID}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(meta.Folders, ro(vendor)) || slices.Contains(meta.Folders, rw(vendor)) {
		t.Errorf("folders = %v, want vendor read-only", meta.Folders)
	}

	// Nor can a grant later: a project's own read_only holds a grant too.
	docs := filepath.Join(dir, "docs")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.projects.SetSettings(p.ID, "read_only = [\"docs\"]\n", -1); err != nil {
		t.Fatal(err)
	}
	got := startSession(t, s, event.SessionMeta{ID: "ses_grant", ProjectID: p.ID}, dir)
	plan, err := s.PlanFolderGrant(context.Background(), got.ID, "k1", docs, event.AccessRW)
	if err != nil {
		t.Fatal(err)
	}
	if g := plan.Grant.Body.(event.FolderGrant); g.Access != event.AccessRO {
		t.Errorf("grant = %+v, want read-only", g)
	}
}

// omni.conf turning the network off holds against a project turning it on, and a
// project that turns it on starts its native sessions with a network grant.
func TestProjectNetwork(t *testing.T) {
	for _, c := range []struct {
		conf string
		want bool
	}{{"", true}, {"[sandbox]\nnetwork = false\n", false}} {
		s, p, dir := projectWith(t, c.conf, "[sandbox]\nnetwork = true\n")
		models := Models{Home: s.home}
		s.Network = models.NetworkIn
		meta := startSession(t, s, event.SessionMeta{ID: "ses_net", Kind: api.NativeKind, ProjectID: p.ID}, dir)
		granted := slices.ContainsFunc(entries(t, s, meta.ID), func(e event.Entry) bool {
			g, ok := e.Item.Body.(event.NetworkGrant)
			return ok && g.Allow
		})
		if granted != c.want {
			t.Errorf("omni.conf %q: network granted = %v, want %v", c.conf, granted, c.want)
		}
	}
}

func TestWriteProjectConfigConfirmsAndLogs(t *testing.T) {
	s, p, _ := projectWith(t, "", "")
	ref := api.ProjectConfigRef{ProjectID: p.ID}
	set := func(key, value string, confirm bool) (api.ProjectConfigWriteResult, error) {
		return s.WriteProjectConfig(ref, "test-client", "project.config.set", nil, confirm, func(text string) (string, error) {
			return config.SetProjectSetting(text, key, value)
		})
	}
	// Off takes the taint gate away from Claude Code and Codex.
	_, err := set("bridge", "false", false)
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeConfirmationRequired || len(refused.Data.Loosened) != 1 {
		t.Fatalf("unconfirmed loosening: %v", err)
	}
	if got, _ := s.projects.Get(p.ID); got.Settings != "" {
		t.Fatalf("written anyway: %q", got.Settings)
	}
	res, err := set("bridge", "false", true)
	if err != nil || res.Project.Defaults.Bridge || len(res.Loosened) != 1 || !strings.Contains(res.Note, "relaunched") {
		t.Fatalf("confirmed: %+v, %v", res, err)
	}
	// Tightening needs nothing.
	if _, err := set("budget.session_max_dollars", "2", false); err != nil {
		t.Fatal(err)
	}
	history, err := s.ProjectConfigHistory(ref)
	if err != nil || len(history.Changes) != 2 || !history.Changes[0].Confirmed || history.Changes[0].By != "test-client" {
		t.Fatalf("history = %+v, %v", history, err)
	}
	stale := int64(0)
	if _, err := s.WriteProjectConfig(ref, "c", "m", &stale, false, func(string) (string, error) { return "", nil }); !errors.Is(err, project.ErrSettingsChanged) {
		t.Errorf("stale rev: %v", err)
	}
	if _, err := set("native.allow_real_credentials", "true", true); err == nil {
		t.Error("set a key only omni.conf may")
	}
	if _, err := set("policy", `["tool bash"]`, true); err == nil {
		t.Error("took a policy rule that doesn't parse")
	}

	got, err := s.ProjectConfig(api.ProjectConfigRef{Path: filepath.Join(p.Folders[0].Path, "sub")})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(got.Entries, func(e api.ProjectConfigEntry) bool { return e.Key == "bridge" })
	if i < 0 || got.Entries[i].Layer != "project" || !strings.Contains(got.Entries[i].Source, "shop") {
		t.Errorf("entries = %+v", got.Entries)
	}
}

// The old Defaults field keeps working, and turning the bridge back on through it
// needs confirming like any other way.
func TestUpdateProjectDefaults(t *testing.T) {
	s, p, _ := projectWith(t, "", "bridge = false\n")
	on := project.Defaults{Model: "m", Bridge: true}
	var refused *api.Error
	if _, err := s.UpdateProject(p.ID, project.Update{Defaults: &on}); !errors.As(err, &refused) || refused.Data.Code != api.CodeConfirmationRequired {
		t.Fatalf("unconfirmed: %v", err)
	}
	got, err := s.UpdateProject(p.ID, project.Update{Defaults: &on, Confirmed: true, By: "old-client"})
	if err != nil || got.Defaults.Model != "m" || !got.Defaults.Bridge || !first(s.bridgeOn(p.ID)) {
		t.Fatalf("confirmed: %+v, %v", got, err)
	}
	// The old field can't turn the bridge off: an old client sends false for a bridge
	// it read as unset, so false leaves it to the default, which is on.
	off := project.Defaults{Model: "m"}
	got, err = s.UpdateProject(p.ID, project.Update{Defaults: &off})
	if on, byDefault := s.bridgeOn(p.ID); err != nil || !on || !byDefault || !got.Defaults.Bridge {
		t.Fatalf("false on the old field: %+v, %v, on %v, by default %v", got.Defaults, err, on, byDefault)
	}
}

func TestProjectSettingsReachModels(t *testing.T) {
	s, p, _ := projectWith(t, "[budget]\nsession_max_dollars = 1\n[native]\nmax_depth = 1\n", "[budget]\nsession_max_dollars = 3\n[native]\nmax_depth = 2\nmax_steps = 7\n")
	m := Models{Home: s.home}
	if b, err := m.BudgetIn(p.ID); err != nil || b.SessionDollars != 3 {
		t.Errorf("budget = %+v, %v", b, err)
	}
	if b, err := m.Budget(); err != nil || b.SessionDollars != 1 {
		t.Errorf("global budget = %+v, %v", b, err)
	}
	if l := m.TreeLimitsIn(p.ID); l.MaxDepth != 2 {
		t.Errorf("tree limits = %+v", l)
	}
	if got := m.SettingsIn(p.ID, "x").Limits.MaxSteps; got != 7 {
		t.Errorf("max steps = %d", got)
	}
	// A project whose record is gone has no settings, and the global ones hold.
	if b, err := m.BudgetIn("prj_GONE"); err != nil || b.SessionDollars != 1 {
		t.Errorf("gone project's budget = %+v, %v", b, err)
	}
}

// A native session that follows its project's model picks up a new one at its next
// run, until its model has answered it. From then on it keeps that model, and
// says the project's new one is for new sessions.
func TestARunningSessionFollowsItsProjectUntilPinned(t *testing.T) {
	s, p, dir := projectWith(t, "", "[native]\nmodel = \"first\"\n")
	m := Models{Home: s.home}
	s.DefaultModel = m.DefaultIn
	meta, ignored, err := s.PlanSession(event.SessionMeta{ID: "ses_follow", Kind: api.NativeKind, ProjectID: p.ID}, dir)
	if err != nil {
		t.Fatal(err)
	}
	log, lease, err := s.StartSession(context.Background(), meta, ignored)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer lease.Release()
	n := &Native{ProjectModel: m.DefaultIn, Budget: m.BudgetIn}
	run := func() api.NativeSession {
		t.Helper()
		ns := api.NativeSession{Meta: meta, Log: log, Lease: lease}
		started := ns.Meta.Model
		ns, err := n.followProject(ns)
		if err != nil {
			t.Fatal(err)
		}
		if err := n.logApplied(context.Background(), ns, started); err != nil {
			t.Fatal(err)
		}
		return ns
	}
	appendItem := func(body event.Body) {
		t.Helper()
		if _, err := log.Append(context.Background(), lease.Epoch(), event.Item{ID: event.ItemID(fmt.Sprintf("it:%d", time.Now().UnixNano())), Version: event.Version, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	if got := run(); got.Meta.Model != "first" {
		t.Fatalf("model = %q", got.Meta.Model)
	}
	if _, err := s.projects.SetSettings(p.ID, "[native]\nmodel = \"second\"\n[budget]\nsession_max_dollars = 4\n", -1); err != nil {
		t.Fatal(err)
	}
	if got := run(); got.Meta.Model != "second" {
		t.Fatalf("model = %q", got.Meta.Model)
	}
	// The run freezes its prefix on second, and second answers.
	appendItem(event.ContextPrefix{Family: "anthropic", Model: "second"})
	appendItem(event.ModelOutput{Family: "anthropic", Items: []json.RawMessage{json.RawMessage(`{"type":"text","text":"hi"}`)}})
	if _, err := s.projects.SetSettings(p.ID, "[native]\nmodel = \"third\"\n[budget]\nsession_max_dollars = 4\n", -1); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := run(); got.Meta.Model != "second" {
			t.Fatalf("a pinned session moved to %q", got.Meta.Model)
		}
	}
	logged, err := log.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	for _, e := range logged {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeProjectSettings {
			notices = append(notices, n.Text)
		}
	}
	if len(notices) != 2 || !strings.Contains(notices[0], "second") || !strings.Contains(notices[0], "SessionDollars 4") ||
		!strings.Contains(notices[1], "names third; this session stays on second") {
		t.Errorf("notices = %q", notices)
	}
}

func TestLayerOf(t *testing.T) {
	for source, want := range map[string]string{
		"(built-in default)":                     "builtin",
		"project settings of shop (prj_X)":       "project",
		"-c":                                     "command",
		"command line":                           "command",
		"$OMNI_MODE":                             "env",
		"/repo/.omni.conf:3":                     "repo",
		"/home/me/.omni/omni.conf:12":            "global",
		"org policy (acme v7)":                   "org",
		"org policy (/etc/omni/org/policy.toml)": "org",
	} {
		if got := LayerOf(source); got != want {
			t.Errorf("%q: %s, want %s", source, got, want)
		}
	}
}

func first(on, _ bool) bool { return on }
