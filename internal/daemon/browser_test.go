package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/project"
)

func TestABrowserProfileIsItsProjectsAlone(t *testing.T) {
	home := t.TempDir()
	got, err := browserProfile(home, "prj_ABC234")
	if err != nil || got != filepath.Join(home, "browser", "prj_ABC234") {
		t.Fatalf("%q %v", got, err)
	}
	for _, id := range []event.ProjectID{"", "shared", "..", "prj_A/../prj_B", "prj_", "prj_A B", "prj_A\x00"} {
		if got, err := browserProfile(home, id); err == nil {
			t.Errorf("%q gave %q", id, got)
		}
	}

	defer func(was func() error) { appsReachable = was }(appsReachable)
	appsReachable = func() error { return nil }
	prepare := prepareBrowser(home, func() bool { return false })
	browser := firstparty.Definition{Name: browserServer, Tier: event.TierBrowse}
	if _, err := prepare(browser, firstparty.Scope{Session: "ses_1"}); !errors.Is(err, errNoProject) {
		t.Errorf("a session with no project: %v", err)
	}
	// With no screen to show a window on, the browser is told, so it refuses to pop out.
	defer func(was func() bool) { hasGUI = was }(hasGUI)
	for _, gui := range []bool{true, false} {
		hasGUI = func() bool { return gui }
		args, err := prepare(browser, firstparty.Scope{Project: "prj_ABC234"})
		if err != nil {
			if strings.Contains(err.Error(), "Chrome") || strings.Contains(err.Error(), "browser") {
				break // no Chrome here: the flag can't be seen
			}
			t.Fatal(err)
		}
		if slices.Contains(args, "--no-gui") == gui {
			t.Errorf("gui %v: %v", gui, args)
		}
	}
	if args, err := prepare(firstparty.Definition{Name: browserServer}, firstparty.Scope{}); args != nil || err != nil {
		t.Errorf("a server that isn't a browser: %v %v", args, err)
	}
}

// What a session holds, and nothing a repository or model says, is what picks the
// profile: the daemon's launcher view for the session carries its project.
func TestASessionsBrowserIsForItsProject(t *testing.T) {
	var got []firstparty.Scope
	def := browserCatalog()[0]
	def.Tier = event.TierBrowse
	launcher := firstparty.New(firstparty.Options{
		Dir: shortDir(t), Catalog: []firstparty.Definition{def},
		Enabled: func() []string { return []string{browserServer} },
		Prepare: func(_ firstparty.Definition, s firstparty.Scope) ([]string, error) {
			got = append(got, s)
			return nil, errors.New("not launched")
		},
	})
	defer launcher.Close()
	n := &Native{FirstParty: launcher, Capacity: capacity.New(capacity.Options{})}
	session := api.NativeSession{Meta: event.SessionMeta{ID: "ses_1", ProjectID: "prj_A"}}
	if _, err := n.config(session, familyOnly{}, Reach{}, nil, nil, nil, "").FirstParty.Open(context.Background(), browserServer); err == nil || !strings.Contains(err.Error(), "not launched") {
		t.Fatalf("launched: %v", err)
	}
	if len(got) != 1 || got[0] != (firstparty.Scope{Project: "prj_A", Session: "ses_1"}) {
		t.Fatalf("%+v", got)
	}
}

func TestWorktreesRenamesAndMovesKeepTheProfile(t *testing.T) {
	repo := gitRepo(t)
	committed(t, repo, "")
	linked := filepath.Join(folder(t), "linked")
	git(t, repo, "worktree", "add", "-q", "-b", "side", linked)

	s, home := newProjects(t)
	main, _, err := s.PlanSession(event.SessionMeta{ID: "ses_1"}, repo)
	if err != nil {
		t.Fatal(err)
	}
	side, _, err := s.PlanSession(event.SessionMeta{ID: "ses_2"}, linked)
	if err != nil {
		t.Fatal(err)
	}
	if main.ProjectID == "" || side.ProjectID != main.ProjectID {
		t.Fatalf("a worktree is another project: %q %q", main.ProjectID, side.ProjectID)
	}
	before, err := browserProfile(home, main.ProjectID)
	if err != nil {
		t.Fatal(err)
	}

	// The project's record is real now; rename it and move its folder.
	p, err := s.projects.ResolveOrCreate(repo)
	if err != nil {
		t.Fatal(err)
	}
	moved := folder(t)
	name := "renamed"
	if _, err := s.UpdateProject(p.ID, project.Update{Name: &name, Folders: []event.Folder{rw(moved)}}); err != nil {
		t.Fatal(err)
	}
	again, _, err := s.PlanSession(event.SessionMeta{ID: "ses_3"}, moved)
	if err != nil {
		t.Fatal(err)
	}
	after, err := browserProfile(home, again.ProjectID)
	if err != nil || after != before {
		t.Fatalf("moved and renamed: %q, was %q (%v)", after, before, err)
	}
}

// mockProfile is a profile with a mock cookie in it, as Chrome lays one out.
func mockProfile(t *testing.T, home string, id event.ProjectID) string {
	t.Helper()
	dir, err := browserProfile(home, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "Default"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Default", "Cookies"), []byte("mock cookie"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// shortDir is a directory with room for a socket's path in it.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "brw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func gone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

func TestClearingAProfileKeepsTheProject(t *testing.T) {
	s, home := newProjects(t)
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	profile := mockProfile(t, home, p.ID)
	if err := s.ClearBrowser(p.ID); err != nil {
		t.Fatal(err)
	}
	if !gone(t, profile) {
		t.Error("the profile is still there")
	}
	if _, err := s.GetProject(p.ID); err != nil {
		t.Errorf("the project went too: %v", err)
	}
	if err := s.ClearBrowser("prj_MISSING"); !errors.Is(err, project.ErrNotFound) {
		t.Errorf("no such project: %v", err)
	}
}

func TestRemovingAProjectRemovesItsProfile(t *testing.T) {
	s, home := newProjects(t)
	dir := folder(t)
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject("c/2", "other", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	profile := mockProfile(t, home, p.ID)
	kept := mockProfile(t, home, other.ID)

	// Not while a session belongs to it.
	startSession(t, s, event.SessionMeta{ID: "ses_1", ProjectID: p.ID}, "")
	err = s.RemoveProject(context.Background(), p.ID)
	if !errors.Is(err, project.ErrHasSessions) || !strings.Contains(err.Error(), "delete them first") {
		t.Fatalf("removed with a session: %v", err)
	}
	if gone(t, profile) {
		t.Fatal("a refused removal took the profile")
	}
	hold, err := s.sessions.Hold(context.Background(), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.Delete(); err != nil {
		t.Fatal(err)
	}
	hold.Release()

	if err := s.RemoveProject(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	if !gone(t, profile) {
		t.Error("the profile outlived its project")
	}
	if gone(t, kept) {
		t.Error("another project's profile went")
	}
	if _, err := s.GetProject(p.ID); !errors.Is(err, project.ErrNotFound) {
		t.Errorf("the project is still there: %v", err)
	}
	// Its folder starts a new project, with a new ID and so an empty profile.
	fresh, _, err := s.PlanSession(event.SessionMeta{ID: "ses_2"}, dir)
	if err != nil || fresh.ProjectID == p.ID {
		t.Errorf("%q %v", fresh.ProjectID, err)
	}
}

// Below the signed-in level no sign-in survives a launch of omni's browser: each one
// starts from an empty profile. A browser that keeps sign-ins starts from the one it
// had. Whichever it is, it is the code's to say, as enablement has it.
func TestNoSignInSurvivesALaunchBelowTheSignedInLevel(t *testing.T) {
	if keepsSignIns(firstparty.Catalog()) != (enablement.Check(enablement.SignedIn) == nil) {
		t.Fatalf("omni's browser keeps sign-ins %v, and the signed-in level is %v", keepsSignIns(firstparty.Catalog()), enablement.Check(enablement.SignedIn))
	}
	home := t.TempDir()
	defer func(was func() error) { appsReachable = was }(appsReachable)
	appsReachable = func() error { return nil }
	prepare := prepareBrowser(home, func() bool { return false })
	shipped := firstparty.Catalog()[0]
	if shipped.Name != browserName {
		t.Fatalf("the catalog's first server is %s", shipped.Name)
	}
	kept := shipped
	kept.SignIns = enablement.Mock // a browser whose sign-ins level is allowed
	for _, c := range []struct {
		def  firstparty.Definition
		kept bool
	}{
		{shipped, enablement.Check(enablement.SignedIn) == nil},
		{kept, true},
		{firstparty.Definition{Name: browserServer, Tier: event.TierBrowse}, false},
	} {
		profile := mockProfile(t, home, "prj_ABC234")
		// Without Chrome here the launch stops after the profile is chosen, which is
		// all this looks at.
		_, _ = prepare(c.def, firstparty.Scope{Project: "prj_ABC234", Session: "ses_1"})
		cookies := filepath.Join(profile, "Default", "Cookies")
		if gone(t, cookies) == c.kept {
			t.Errorf("%s with sign-ins from %s: the cookies were kept %v", c.def.Name, c.def.SignIns, !gone(t, cookies))
		}
		if err := os.RemoveAll(profile); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartingPrunesProfilesWithNoProject(t *testing.T) {
	s, home := newProjects(t)
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	kept := mockProfile(t, home, p.ID)
	orphan := mockProfile(t, home, "prj_GONE")
	shared := filepath.Join(home, "browser", "shared")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := pruneBrowsers(home, s.projects, true); err != nil {
		t.Fatal(err)
	}
	if gone(t, kept) || !gone(t, orphan) || !gone(t, shared) {
		t.Errorf("kept %v, orphan gone %v, shared gone %v", !gone(t, kept), gone(t, orphan), gone(t, shared))
	}
	// A browser that keeps no sign-ins keeps no profile from before the daemon started.
	if err := pruneBrowsers(home, s.projects, false); err != nil {
		t.Fatal(err)
	}
	if !gone(t, kept) {
		t.Error("a profile outlived the start of a daemon whose browser keeps no sign-ins")
	}
	if err := pruneBrowsers(t.TempDir(), s.projects, true); err != nil {
		t.Errorf("no browser folder: %v", err)
	}
}

// A wake fork, and a wrapped session whatever its bridge, is offered no browser
// and can't open one, with the same omni.conf that gives a plain native session one.
func TestAWakeForkAndAWrappedSessionHaveNoBrowser(t *testing.T) {
	def := browserCatalog()[0]
	def.Tier = event.TierBrowse
	launcher := firstparty.New(firstparty.Options{
		Dir: shortDir(t), Catalog: []firstparty.Definition{def},
		Enabled: func() []string { return []string{browserServer} },
		Prepare: func(firstparty.Definition, firstparty.Scope) ([]string, error) {
			return nil, errors.New("not launched")
		},
	})
	defer launcher.Close()
	n := &Native{FirstParty: launcher, Capacity: capacity.New(capacity.Options{})}
	plain := event.SessionMeta{ID: "ses_1", ProjectID: "prj_A", Kind: "native"}
	if got := n.config(api.NativeSession{Meta: plain}, familyOnly{}, Reach{}, nil, nil, nil, "").FirstParty.Enabled(); len(got) != 1 {
		t.Fatalf("a plain session lost it: %v", got)
	}
	for name, meta := range map[string]event.SessionMeta{
		"wake":     {ID: "ses_2", ProjectID: "prj_A", Kind: "native", Role: event.RoleWake, ForkOf: "ses_1"},
		"claude":   {ID: "ses_3", ProjectID: "prj_A", Kind: "wrapped:claude"},
		"codex":    {ID: "ses_4", ProjectID: "prj_A", Kind: "wrapped:codex"},
		"wrapped?": {ID: "ses_5", ProjectID: "prj_A", Kind: "wrapped:other"},
	} {
		run := n.config(api.NativeSession{Meta: meta}, familyOnly{}, Reach{}, nil, nil, nil, "").FirstParty
		if got := run.Enabled(); len(got) != 0 {
			t.Errorf("%s: offered %v", name, got)
		}
		if _, err := run.Open(context.Background(), browserServer); !errors.Is(err, firstparty.ErrBrowserOff) {
			t.Errorf("%s: opened: %v", name, err)
		}
		if p := (&Panes{launcher: launcher}); true {
			v, err := p.View(context.Background(), meta)
			if err == nil {
				if err := v.Refused(); !errors.Is(err, firstparty.ErrBrowserOff) {
					t.Errorf("%s: its pane: %v", name, err)
				}
			}
		}
	}
}

// On Linux a browser for real websites starts only when a Secret Service answers, and
// the refusal says why none did. Practice sites keep Playwright's defaults.
func TestABrowserForRealSitesNeedsAKeyringThatAnswers(t *testing.T) {
	was, wasOS := keyring, goos
	t.Cleanup(func() { keyring, goos = was, wasOS })
	keyring = func() error { return errors.New("no Secret Service answers on the session bus") }
	goos = "darwin"
	if args, err := atRest(enablement.PublicSites); err != nil || !slices.Equal(args, []string{"--os-keys"}) {
		t.Fatalf("macOS: %v %v", args, err)
	}
	goos = "linux"
	if args, err := atRest(enablement.Mock); err != nil || args != nil {
		t.Fatalf("practice: %v %v", args, err)
	}
	args, err := atRest(enablement.PublicSites)
	if !errors.Is(err, errNoKeyring) || !strings.Contains(err.Error(), "no Secret Service answers") {
		t.Fatalf("no keyring: %v %v", args, err)
	}
	keyring = func() error { return nil }
	if args, err := atRest(enablement.PublicSites); err != nil || !slices.Equal(args, []string{"--os-keys"}) {
		t.Fatalf("a keyring: %v %v", args, err)
	}
}

// A Linux launch refused for want of a keyring still empties the profile first, so a
// browser below the signed-in level keeps no sign-in on disk through the refusal.
func TestAProfileIsEmptiedEvenWhenThereIsNoKeyring(t *testing.T) {
	was, wasOS := keyring, goos
	t.Cleanup(func() { keyring, goos = was, wasOS })
	keyring = func() error { return errors.New("no Secret Service answers on the session bus") }
	goos = "linux"
	home := t.TempDir()
	profile := mockProfile(t, home, "prj_ABC234")
	def := firstparty.Definition{Name: browserServer, Tier: event.TierBrowse, Level: enablement.PublicSites}
	if def.KeepsSignIns() == nil {
		t.Fatal("the browser keeps sign-ins; the test proves nothing")
	}
	_, err := prepareBrowser(home, func() bool { return false })(def, firstparty.Scope{Project: "prj_ABC234", Session: "ses_1"})
	if !errors.Is(err, errNoKeyring) {
		t.Fatalf("launched with no keyring: %v", err)
	}
	if !gone(t, filepath.Join(profile, "Default", "Cookies")) {
		t.Error("the refused launch left the profile's cookies")
	}
}
