package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func newProjects(t *testing.T) (*Projects, string) {
	t.Helper()
	home := t.TempDir()
	return NewProjects(home, nil), home
}

func folder(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func rw(path string) event.Folder { return event.Folder{Path: path, Access: event.AccessRW} }
func ro(path string) event.Folder { return event.Folder{Path: path, Access: event.AccessRO} }

func startSession(t *testing.T, s *Projects, meta event.SessionMeta, path string) event.SessionMeta {
	t.Helper()
	got, ignored, err := s.PlanSession(meta, path)
	if err != nil {
		t.Fatal(err)
	}
	log, lease, err := s.StartSession(context.Background(), got, ignored)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	return got
}

func stored(t *testing.T, s *Projects, id event.SessionID) event.SessionMeta {
	t.Helper()
	sessions, err := s.sessions.List(context.Background(), event.SessionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(sessions, func(m event.SessionMeta) bool { return m.ID == id })
	if i < 0 {
		t.Fatalf("no session %s in %+v", id, sessions)
	}
	return sessions[i]
}

func entries(t *testing.T, s *Projects, id event.SessionID) []event.Entry {
	t.Helper()
	ctx := context.Background()
	lease, err := s.sessions.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	log, err := s.sessions.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	got, err := log.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestStartSessionFromAPathMakesTheProject(t *testing.T) {
	s, _ := newProjects(t)
	dir := folder(t)
	meta := startSession(t, s, event.SessionMeta{ID: "ses_1", Kind: "native"}, dir)

	if meta.ProjectID == "" {
		t.Fatal("no project")
	}
	p, err := s.GetProject(meta.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Folders, []event.Folder{rw(dir)}) {
		t.Errorf("project = %+v", p)
	}
	got := stored(t, s, "ses_1")
	if got.ProjectID != p.ID || !slices.Equal(got.Folders, p.Folders) {
		t.Errorf("stored = %+v", got)
	}
}

func TestStartSessionNeedsAProject(t *testing.T) {
	s, _ := newProjects(t)
	if _, _, err := s.PlanSession(event.SessionMeta{ID: "ses_1"}, ""); err == nil {
		t.Error("started with neither project nor path")
	}
	_, _, err := s.PlanSession(event.SessionMeta{ID: "ses_1", ProjectID: "prj_missing"}, "")
	if !errors.Is(err, project.ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
}

func TestSessionKeepsItsFolders(t *testing.T) {
	s, _ := newProjects(t)
	dir, added := folder(t), folder(t)
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	startSession(t, s, event.SessionMeta{ID: "ses_1", ProjectID: p.ID}, "")

	if _, err := s.UpdateProject(p.ID, project.Update{Folders: []event.Folder{ro(dir), rw(added)}}); err != nil {
		t.Fatal(err)
	}
	if got := stored(t, s, "ses_1").Folders; !slices.Equal(got, []event.Folder{rw(dir)}) {
		t.Errorf("running session changed: %v", got)
	}
	meta := startSession(t, s, event.SessionMeta{ID: "ses_2", ProjectID: p.ID}, "")
	if want := []event.Folder{ro(dir), rw(added)}; !slices.Equal(meta.Folders, want) {
		t.Errorf("new session: %v, want %v", meta.Folders, want)
	}
}

func TestRenameAndMoveKeepSessions(t *testing.T) {
	s, _ := newProjects(t)
	from, to := folder(t), folder(t)
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(from)})
	if err != nil {
		t.Fatal(err)
	}
	startSession(t, s, event.SessionMeta{ID: "ses_1", ProjectID: p.ID}, "")
	name := "store"
	if _, err := s.UpdateProject(p.ID, project.Update{Name: &name, Folders: []event.Folder{rw(to)}}); err != nil {
		t.Fatal(err)
	}

	sessions, err := s.sessions.List(context.Background(), event.SessionFilter{ProjectID: p.ID})
	if err != nil || len(sessions) != 1 || sessions[0].ID != "ses_1" {
		t.Errorf("sessions after rename: %+v, %v", sessions, err)
	}
	resolved, err := s.ResolveProject(to)
	if err != nil || resolved == nil || resolved.ID != p.ID {
		t.Errorf("resolve after move: %+v, %v", resolved, err)
	}
}

func TestStartSessionAppliesTheRepoFile(t *testing.T) {
	s, _ := newProjects(t)
	repo := folder(t)
	outside := folder(t)
	conf := `read_only = ["vendor", "../..", "` + outside + `"]` + "\nfolders = [\"/\"]\n"
	if err := os.WriteFile(filepath.Join(repo, ".omni.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	meta := startSession(t, s, event.SessionMeta{ID: "ses_1", ProjectID: p.ID}, "")

	want := []event.Folder{rw(repo), ro(filepath.Join(repo, "vendor"))}
	if !slices.Equal(meta.Folders, want) {
		t.Errorf("session folders = %v, want %v", meta.Folders, want)
	}
	if got, _ := s.GetProject(p.ID); !slices.Equal(got.Folders, []event.Folder{rw(repo)}) {
		t.Errorf("the repo file edited the project: %v", got.Folders)
	}

	var notices []string
	for _, e := range entries(t, s, "ses_1") {
		if n, ok := e.Item.Body.(event.Notice); ok {
			notices = append(notices, n.Text)
		}
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "../..") || !strings.Contains(notices[0], outside) {
		t.Errorf("notices = %q", notices)
	}
}

// A grant must not touch what the frozen prefix could be built from. The
// session's meta is that input; a grant is an item in the log and nothing else.
func TestGrantIsLoggedAndLeavesTheMetaAlone(t *testing.T) {
	s, home := newProjects(t)
	dir, extra := folder(t), folder(t)
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	meta := startSession(t, s, event.SessionMeta{ID: "ses_1", ProjectID: p.ID}, "")
	metaPath := filepath.Join(home, "sessions", "ses_1", "meta.json")
	folders := func() []byte {
		data, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatal(err)
		}
		// The lease moves the epoch, which is not what's being tested.
		return bytes.Join(slices.DeleteFunc(bytes.Split(data, []byte("\n")), func(l []byte) bool {
			return bytes.Contains(l, []byte(`"epoch"`))
		}), []byte("\n"))
	}
	before := folders()

	seq, err := s.GrantFolder(context.Background(), "ses_1", "c/2", extra, event.AccessRO)
	if err != nil {
		t.Fatal(err)
	}

	got := entries(t, s, "ses_1")
	i := slices.IndexFunc(got, func(e event.Entry) bool { return e.Seq == seq })
	if i < 0 {
		t.Fatalf("no entry %d in %+v", seq, got)
	}
	if g, ok := got[i].Item.Body.(event.FolderGrant); !ok || g.Path != extra || g.Access != event.AccessRO {
		t.Errorf("grant = %+v", got[i].Item.Body)
	}
	if after := folders(); !bytes.Equal(before, after) {
		t.Errorf("meta changed:\n%s\n%s", before, after)
	}
	if p, _ := s.GetProject(p.ID); len(p.Folders) != 1 {
		t.Errorf("a grant reached the project: %v", p.Folders)
	}
	if want, have := []event.Folder{rw(dir), ro(extra)}, project.WithGrants(meta.Folders, got); !slices.Equal(want, have) {
		t.Errorf("folders = %v, want %v", have, want)
	}
}

func TestGrantRepeatedIsTheFirstGrant(t *testing.T) {
	s, _ := newProjects(t)
	startSession(t, s, event.SessionMeta{ID: "ses_1", ProjectID: mustProject(t, s).ID}, "")
	ctx := context.Background()
	extra := folder(t)
	first, err := s.GrantFolder(ctx, "ses_1", "c/2", extra, event.AccessRW)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.GrantFolder(ctx, "ses_1", "c/2", extra, event.AccessRW)
	if err != nil || again != first {
		t.Errorf("retry = %d, %v, want %d", again, err, first)
	}
	other, err := s.GrantFolder(ctx, "ses_1", "c/3", extra, event.AccessRW)
	if err != nil || other == first {
		t.Errorf("another client's = %d, %v", other, err)
	}
	if got := entries(t, s, "ses_1"); len(got) != 2 {
		t.Errorf("logged %d grants, want 2", len(got))
	}
}

func mustProject(t *testing.T, s *Projects) project.Project {
	t.Helper()
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGrantRefusesBadInput(t *testing.T) {
	s, _ := newProjects(t)
	ctx := context.Background()
	startSession(t, s, event.SessionMeta{ID: "ses_1", ProjectID: mustProject(t, s).ID}, "")
	dir := folder(t)
	if _, err := s.GrantFolder(ctx, "ses_1", "", dir, event.AccessRW); err == nil {
		t.Error("no client key")
	}
	if _, err := s.GrantFolder(ctx, "ses_1", "k", dir, "admin"); err == nil {
		t.Error("bad access")
	}
	if _, err := s.GrantFolder(ctx, "ses_1", "k", "relative", event.AccessRW); err == nil {
		t.Error("relative path")
	}
	if _, err := s.GrantFolder(ctx, "ses_missing", "k", dir, event.AccessRW); !errors.Is(err, sessionlog.ErrNotFound) {
		t.Errorf("missing session: %v", err)
	}
}

// With no writer to hand it to, a grant can't go around whoever holds the lease.
func TestGrantWaitsForNoOne(t *testing.T) {
	s, _ := newProjects(t)
	ctx := context.Background()
	log, lease, err := s.StartSession(ctx, event.SessionMeta{ID: "ses_1", ProjectID: mustProject(t, s).ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	if _, err := s.GrantFolder(ctx, "ses_1", "k", folder(t), event.AccessRW); !errors.Is(err, sessionlog.ErrLeaseHeld) {
		t.Errorf("GrantFolder = %v, want ErrLeaseHeld", err)
	}
}

type fakeWriter struct {
	sessionlog.Writer
	key  string
	item event.Item
}

func (f *fakeWriter) Submit(_ context.Context, key string, item event.Item) (uint64, error) {
	f.key, f.item = key, item
	return 42, nil
}

// A running session's log is its writer's, so a grant goes through that.
func TestGrantGoesThroughARunningWriter(t *testing.T) {
	w := &fakeWriter{}
	s := NewProjects(t.TempDir(), func(id event.SessionID) sessionlog.Writer {
		if id == "ses_live" {
			return w
		}
		return nil
	})
	dir := folder(t)
	seq, err := s.GrantFolder(context.Background(), "ses_live", "c/2", dir, event.AccessRW)
	if err != nil || seq != 42 {
		t.Fatalf("GrantFolder = %d, %v", seq, err)
	}
	if g, ok := w.item.Body.(event.FolderGrant); w.key != "c/2" || !ok || g.Path != dir {
		t.Errorf("submitted %q, %+v", w.key, w.item)
	}
}

func TestListProjectsPages(t *testing.T) {
	s, _ := newProjects(t)
	var want []event.ProjectID
	for _, name := range []string{"a", "b", "c"} {
		p, err := s.CreateProject("c/"+name, name, nil)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, p.ID)
	}
	all, next, err := s.ListProjects(0, "")
	if err != nil || len(all) != 3 || next != "" {
		t.Fatalf("all = %d, %q, %v", len(all), next, err)
	}

	var got []event.ProjectID
	cursor := ""
	for range 3 {
		page, n, err := s.ListProjects(2, cursor)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range page {
			got = append(got, p.ID)
		}
		if cursor = n; cursor == "" {
			break
		}
	}
	all, _, _ = s.ListProjects(0, "")
	var order []event.ProjectID
	for _, p := range all {
		order = append(order, p.ID)
	}
	if !slices.Equal(got, order) || len(got) != len(want) {
		t.Errorf("pages gave %v, want %v", got, order)
	}
	if _, _, err := s.ListProjects(2, "nope"); err == nil {
		t.Error("unknown cursor accepted")
	}
}

func TestResolveProjectNeverCreates(t *testing.T) {
	s, _ := newProjects(t)
	got, err := s.ResolveProject(folder(t))
	if err != nil || got != nil {
		t.Errorf("ResolveProject = %+v, %v", got, err)
	}
	if all, _, _ := s.ListProjects(0, ""); len(all) != 0 {
		t.Errorf("created %+v", all)
	}
}

func TestCreateProjectNeedsAClientKey(t *testing.T) {
	s, _ := newProjects(t)
	if _, err := s.CreateProject("", "shop", nil); err == nil {
		t.Error("no client key")
	}
}
