package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// These go by what a session actually gets, not by what config show says: the
// folders it is planned with, a grant, what each command reaches, the bridge, the
// model API it is given, and what a person may say yes to.

func orgIs(p *org.Policy) func() org.Status {
	return func() org.Status { return org.Status{Enrolled: true, Policy: p} }
}

func orgUntrusted() org.Status {
	return org.Status{Enrolled: true, Err: errors.New("organization policy: this device is enrolled but has no organization policy yet")}
}

// orgFiles is an org directory holding policy.toml, as MDM would install it.
func orgFiles(t *testing.T, text string) *org.Source {
	t.Helper()
	root := t.TempDir()
	src := org.ForTests(filepath.Join(root, "org"), filepath.Join(root, "cache"), root)
	if err := os.Mkdir(src.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src.Dir, org.MDMFile), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return &src
}

func orgMkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// The org's writable allow-list and read_only rules bind the folders a session is
// planned with, whatever the project's settings say.
func TestOrgBindsTheFoldersASessionGets(t *testing.T) {
	s, p, dir := projectWith(t, "", "")
	root := folder(t)
	work, other := filepath.Join(root, "work"), filepath.Join(root, "other")
	orgMkdirs(t, filepath.Join(work, "sub"), other, filepath.Join(dir, "secrets"))
	if _, err := s.projects.SetSettings(p.ID, "[sandbox]\nwritable = [\""+filepath.Join(work, "sub")+"\", \""+other+"\"]\n", -1); err != nil {
		t.Fatal(err)
	}
	s.Org = orgIs(&org.Policy{
		Allow:   map[string][]string{"sandbox.writable": {dir + "/**", work + "/**"}},
		Require: map[string][]string{"read_only": {"secrets"}},
	})
	meta, ignored, err := s.PlanSession(event.SessionMeta{ProjectID: p.ID}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(meta.Folders, rw(dir)) || !slices.Contains(meta.Folders, rw(filepath.Join(work, "sub"))) {
		t.Errorf("allowed folders went: %v", meta.Folders)
	}
	if slices.ContainsFunc(meta.Folders, func(f event.Folder) bool { return f.Path == other }) {
		t.Errorf("a writable folder the org doesn't allow was added: %v", meta.Folders)
	}
	if !slices.Contains(meta.Folders, ro(filepath.Join(dir, "secrets"))) {
		t.Errorf("the org's read_only didn't hold: %v", meta.Folders)
	}

	// A project folder outside the allow-list is read-only, and says so.
	s.Org = orgIs(&org.Policy{Allow: map[string][]string{"sandbox.writable": {work + "/**"}}})
	meta, ignored, err = s.PlanSession(event.SessionMeta{ProjectID: p.ID}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(meta.Folders, rw(dir)) || !slices.Contains(meta.Folders, ro(dir)) {
		t.Errorf("folders = %v, want %s read-only", meta.Folders, dir)
	}
	if !strings.Contains(ignored, "organization's policy") {
		t.Errorf("notice %q", ignored)
	}

	// No policy it can trust starts nothing.
	s.Org = orgUntrusted
	if _, _, err := s.PlanSession(event.SessionMeta{ProjectID: p.ID}, dir); err == nil {
		t.Fatal("planned a session under an org policy that can't be trusted")
	}
}

// A grant can't write where the org doesn't allow, however the path is spelled.
func TestOrgBindsAFolderGrant(t *testing.T) {
	s, p, dir := projectWith(t, "", "")
	root := folder(t)
	work, other := filepath.Join(root, "work"), filepath.Join(root, "other")
	orgMkdirs(t, filepath.Join(work, "x"), other)
	s.Org = orgIs(&org.Policy{Allow: map[string][]string{"sandbox.writable": {dir + "/**", work + "/**"}}})
	got := startSession(t, s, event.SessionMeta{ID: "ses_org_grant", ProjectID: p.ID}, dir)
	for path, want := range map[string]event.FolderAccess{
		filepath.Join(work, "x"): event.AccessRW,
		other:                    event.AccessRO,
		work + "/../other":       event.AccessRO,
	} {
		plan, err := s.PlanFolderGrant(context.Background(), got.ID, "k-"+path, path, event.AccessRW)
		if err != nil {
			t.Fatal(err)
		}
		if g := plan.Grant.Body.(event.FolderGrant); g.Access != want {
			t.Errorf("grant of %s = %+v, want %s", path, g, want)
		}
	}
}

// What each command reaches is held to the org's policy as it is when the
// command starts, whatever the session's record and its grants say.
func TestOrgBindsWhatACommandReaches(t *testing.T) {
	root := folder(t)
	work, other := filepath.Join(root, "work"), filepath.Join(root, "other")
	orgMkdirs(t, work, other)
	n := &Native{Org: orgIs(&org.Policy{
		Set:   map[string]bool{"sandbox.network": false},
		Allow: map[string][]string{"sandbox.writable": {work + "/**"}},
	})}
	base := func() (sandbox.Policy, error) {
		return sandbox.Policy{Folders: []event.Folder{rw(work), rw(other)}, Network: true, Project: []event.Folder{rw(work)}}, nil
	}
	got, err := n.orgBound(base)()
	if err != nil {
		t.Fatal(err)
	}
	if got.Network {
		t.Error("a network grant got past the org's sandbox.network = false")
	}
	if !slices.Contains(got.Folders, rw(work)) || !slices.Contains(got.Folders, ro(other)) {
		t.Errorf("folders = %v", got.Folders)
	}
	n.Org = orgUntrusted
	if _, err := n.orgBound(base)(); err == nil {
		t.Fatal("a command ran under an org policy that can't be trusted")
	}
}

// With the network off, and with a writable allow-list, no one can say yes to a
// command that asks to widen its sandbox past them.
func TestOrgDeniesEscalations(t *testing.T) {
	bash := func(esc event.Escalation) policy.Query {
		return policy.Query{Subject: event.Subject{Type: policy.SubjectTool, Tool: "bash", Escalation: esc}}
	}
	for name, c := range map[string]struct {
		text       string
		esc        event.Escalation
		wantDenied bool
	}{
		"network off, network":   {"[set]\n\"sandbox.network\" = false\n", event.EscalateNetwork, true},
		"network off, full":      {"[set]\n\"sandbox.network\" = false\n", event.EscalateFull, true},
		"writable list, full":    {"[allow]\n\"sandbox.writable\" = [\"/work/**\"]\n", event.EscalateFull, true},
		"writable list, network": {"[allow]\n\"sandbox.writable\" = [\"/work/**\"]\n", event.EscalateNetwork, false},
		"nothing set":            {"", event.EscalateNetwork, false},
	} {
		t.Run(name, func(t *testing.T) {
			src := orgFiles(t, "org = \"acme\"\nversion = 1\n"+c.text)
			e, err := PolicyFiles{Org: *src}.Of(context.Background(), event.SessionMeta{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			v, err := e.Check(context.Background(), bash(c.esc))
			if err != nil {
				t.Fatal(err)
			}
			if (v.Decision == policy.Deny) != c.wantDenied {
				t.Fatalf("got %s", v.Decision)
			}
		})
	}
}

// The org's bridge setting is the answer, and with the bridge kept off nothing
// turns it on.
func TestOrgKeepsTheBridgeOff(t *testing.T) {
	s, p, dir := projectWith(t, "", "bridge = true\n")
	if on, _ := s.bridgeOn(p.ID); !on {
		t.Fatal("the project's bridge isn't on to begin with; the test proves nothing")
	}
	s.Org = orgIs(&org.Policy{Set: map[string]bool{"bridge": false}})
	if on, _ := s.bridgeOn(p.ID); on {
		t.Error("the project turned on a bridge the org keeps off")
	}
	w := planWrapped(s.home, dir, s.Org)
	if w.Bridge || !w.BridgeOff {
		t.Errorf("wrapped plan: bridge %v, off %v", w.Bridge, w.BridgeOff)
	}
	w = planWrapped(s.home, dir, orgUntrusted)
	if w.Bridge || !w.BridgeOff {
		t.Errorf("with no trusted policy: bridge %v, off %v", w.Bridge, w.BridgeOff)
	}
}

// A wrapped session has the bridge unless something turns it off: the project's own
// record, or the org. The org's yes is the answer even where a project said no.
func TestTheBridgeIsOnByDefault(t *testing.T) {
	s, p, dir := projectWith(t, "", "")
	if on, byDefault := s.bridgeOn(p.ID); !on || !byDefault {
		t.Fatalf("a project that says nothing: on %v, by default %v", on, byDefault)
	}
	w := planWrapped(s.home, dir, s.Org)
	if !w.Bridge || !w.BridgeDefault || w.BridgeOff || w.BridgeOrg {
		t.Errorf("wrapped plan: %+v", w)
	}
	// No project at all is the same.
	w = planWrapped(s.home, "/", s.Org)
	if !w.Bridge || !w.BridgeDefault || w.BridgeOff {
		t.Errorf("no project: %+v", w)
	}

	s, p, dir = projectWith(t, "", "bridge = false\n")
	if on, byDefault := s.bridgeOn(p.ID); on || byDefault {
		t.Fatalf("a project that turned it off: on %v, by default %v", on, byDefault)
	}
	if w := planWrapped(s.home, dir, s.Org); w.Bridge || w.BridgeOff {
		t.Errorf("turned off for the project: %+v", w)
	}
	s.Org = orgIs(&org.Policy{Set: map[string]bool{"bridge": true}})
	if w := planWrapped(s.home, dir, s.Org); !w.Bridge || w.BridgeDefault || !w.BridgeOrg {
		t.Errorf("the org keeps it on: %+v", w)
	}
}

// The model API a session is given goes by the org's allow-lists, for the
// model and the host its requests go to, and the org's no to real credentials holds
// for a key a person added to omni.
func TestOrgBindsTheModelASessionGets(t *testing.T) {
	newModels := func(t *testing.T, policy string) Models {
		m := modelsIn(t, "")
		withKeys(t, &m)
		if _, _, err := m.Keys.Add(apikeys.Anthropic, addedKey, apikeys.Scope{Projects: []event.ProjectID{"prj_on"}}); err != nil {
			t.Fatal(err)
		}
		m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n"+policy)
		return m
	}
	session := event.SessionMeta{Model: "claude-test", ProjectID: "prj_on"}

	m := newModels(t, "[allow]\nmodels = [\"claude-*\"]\nhosts = [\"api.anthropic.com\"]\n")
	if p, _, err := m.Provider(session); err != nil || p == nil {
		t.Fatalf("an allowed model: %v", err)
	}
	if _, _, err := m.Provider(event.SessionMeta{Model: "claude-other-x", ProjectID: "prj_on"}); err != nil {
		t.Fatalf("an allowed model: %v", err)
	}
	for name, c := range map[string]struct{ policy, model, want string }{
		"model":            {"[allow]\nmodels = [\"claude-*\"]\n", "gpt-test", "model gpt-test"},
		"host":             {"[allow]\nhosts = [\"*.amazonaws.com\"]\n", "claude-test", "api.anthropic.com"},
		"real credentials": {"[set]\n\"native.real_credentials\" = false\n", "claude-test", "real provider credentials"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newModels(t, c.policy)
			_, _, err := m.Provider(event.SessionMeta{Model: c.model, ProjectID: "prj_on"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want it to name %q", err, c.want)
			}
			if name != "real credentials" {
				if err := m.ModelAllowed("prj_on", c.model); err == nil {
					t.Fatal("ModelAllowed let it through")
				}
			}
		})
	}

	// A config the org refuses (here, a native.model it doesn't allow) runs nothing.
	m = newModels(t, "[allow]\nmodels = [\"claude-*\"]\n")
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("[native]\nmodel = \"gpt-test\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Provider(session); err == nil || !strings.Contains(err.Error(), "native.model") {
		t.Fatalf("loaded a config the org refuses: %v", err)
	}
}

// Models answers session.grantNetwork for the org.
func TestModelsSayWhetherTheNetworkIsAllowed(t *testing.T) {
	m := modelsIn(t, "")
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[set]\n\"sandbox.network\" = false\n")
	if err := m.NetworkAllowed(); err == nil {
		t.Fatal("allowed")
	}
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n")
	if err := m.NetworkAllowed(); err != nil {
		t.Fatal(err)
	}
}

// A child's worktree is held to the org's policy as it is now, even for a folder
// its parent was given before the policy said otherwise.
func TestOrgBindsAChildsWorktree(t *testing.T) {
	repo, other := gitRepo(t), folder(t)
	pol := &org.Policy{Allow: map[string][]string{"sandbox.writable": {repo + "/**"}}}
	n := &Native{Org: orgIs(pol)}
	wt, err := n.Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: []event.Folder{rw(repo), rw(other)}},
		Log:  noLog{},
	}, "ses_ORGCHILD")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(wt.Folders, ro(other)) || slices.Contains(wt.Folders, rw(other)) {
		t.Fatalf("folders = %+v, want %s read-only", wt.Folders, other)
	}
	for _, f := range wt.Folders {
		if f.Access == event.AccessRW && !project.OrgWritable(pol, f.Path) {
			t.Errorf("%s is writable, outside the org's allow-list", f.Path)
		}
	}
}

// sandbox.external would run every command with no sandbox, which undoes all the
// org's sandbox settings, so under a policy it is off unless the org turns it on.
func TestOrgKeepsCommandsInTheSandbox(t *testing.T) {
	m := modelsIn(t, "")
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("[sandbox]\nexternal = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !m.SandboxExternal() {
		t.Fatal("omni.conf's sandbox.external isn't on to begin with; the test proves nothing")
	}
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n")
	if m.SandboxExternal() {
		t.Error("omni.conf ran commands with no sandbox under an org policy")
	}
	n := &Native{External: m.SandboxExternal}
	if n.external(api.NativeSession{Meta: event.SessionMeta{Sandbox: event.SandboxExternal}}) {
		t.Error("a session recorded as external ran unconfined under an org policy")
	}
	m.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[set]\n\"sandbox.external\" = true\n")
	if !m.SandboxExternal() {
		t.Error("the org turned sandbox.external on, and it isn't")
	}
}

// An org read_only rule above a session's folder holds for all of it, and one that
// can't be resolved runs nothing rather than nothing read-only.
func TestOrgReadOnlyHoldsFromAbove(t *testing.T) {
	root := folder(t)
	prod, app := filepath.Join(root, "prod"), filepath.Join(root, "prod", "app")
	orgMkdirs(t, app)
	base := func() (sandbox.Policy, error) {
		return sandbox.Policy{Folders: []event.Folder{rw(app)}, Project: []event.Folder{rw(app)}}, nil
	}
	n := &Native{Org: orgIs(&org.Policy{Require: map[string][]string{"read_only": {prod}}})}
	got, err := n.orgBound(base)()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got.Folders, ro(app)) || slices.Contains(got.Folders, rw(app)) {
		t.Errorf("folders = %v, want %s read-only", got.Folders, app)
	}

	s, p, dir := projectWith(t, "", "")
	s.Org = orgIs(&org.Policy{Require: map[string][]string{"read_only": {filepath.Dir(dir)}}})
	meta, _, err := s.PlanSession(event.SessionMeta{ProjectID: p.ID}, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range meta.Folders {
		if f.Access == event.AccessRW {
			t.Errorf("%s is writable under an org read_only rule above it", f.Path)
		}
	}
	s.Org = orgIs(&org.Policy{Require: map[string][]string{"read_only": {prod}}})
	got2 := startSession(t, s, event.SessionMeta{ID: "ses_org_above", ProjectID: p.ID}, dir)
	plan, err := s.PlanFolderGrant(context.Background(), got2.ID, "k-above", app, event.AccessRW)
	if err != nil {
		t.Fatal(err)
	}
	if g := plan.Grant.Body.(event.FolderGrant); g.Access != event.AccessRO {
		t.Errorf("grant of %s = %+v, want read-only", app, g)
	}

	// A rule through a file can't be resolved: what it means to hold is unknown.
	file := filepath.Join(app, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n.Org = orgIs(&org.Policy{Require: map[string][]string{"read_only": {filepath.Join(file, "sub")}}})
	if _, err := n.orgBound(base)(); err == nil {
		t.Error("a command ran under an org read_only rule that couldn't be resolved")
	}
}

// Listing a provider's models sends a key to its host, so the org's no to real
// credentials and its hosts hold there too, for a key a person added as well.
func TestOrgBindsAModelListing(t *testing.T) {
	for name, c := range map[string]struct {
		policy   string
		wantSent bool
	}{
		"no policy":          {"", true},
		"host allowed":       {"[allow]\nhosts = [\"127.0.0.1\"]\n", true},
		"host not allowed":   {"[allow]\nhosts = [\"api.example.com\"]\n", false},
		"no real credential": {"[set]\n\"native.real_credentials\" = false\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			ant := newLister(t, "claude-a")
			s := settingsIn(t, "")
			withKeys(t, &s.Readiness.Models)
			if _, _, err := s.Readiness.Models.Keys.Add(apikeys.Anthropic, addedKey, apikeys.Scope{}); err != nil {
				t.Fatal(err)
			}
			s.catalog.base = map[string]string{provider.FamilyAnthropic: ant.URL}
			if c.policy != "" {
				s.Readiness.Models.org = orgFiles(t, "org = \"acme\"\nversion = 1\n"+c.policy)
			}
			refresh(t, s, provider.FamilyAnthropic, false)
			if sent := ant.sent() > 0; sent != c.wantSent {
				t.Fatalf("asked the provider: %v, want %v", sent, c.wantSent)
			}
		})
	}
}

// The document worker reads the session's folders under the org's policy, as its
// commands do: with no policy it can trust, it reads none.
func TestOrgBindsTheDocumentWorker(t *testing.T) {
	work := folder(t)
	s := api.NativeSession{Meta: event.SessionMeta{ID: "ses_docs", Kind: api.NativeKind, Folders: []event.Folder{rw(work)}}, Log: noLog{}}
	n := &Native{Org: orgIs(&org.Policy{})}
	if got := n.docFolders(s)(); len(got) == 0 {
		t.Fatal("no folders with a policy that allows them; the test proves nothing")
	}
	n.Org = orgUntrusted
	if got := n.docFolders(s)(); len(got) != 0 {
		t.Fatalf("the document worker read %v under an org policy that can't be trusted", got)
	}
}

// A dry run's plan is the launch's, without making the project a launch would.
func TestADryRunPlansAsALaunchAndMakesNoProject(t *testing.T) {
	same := func(t *testing.T, s *Projects, path string) {
		t.Helper()
		before, err := s.projects.List()
		if err != nil {
			t.Fatal(err)
		}
		preview := previewWrapped(s.home, path, s.Org)
		after, err := s.projects.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(after) != len(before) {
			t.Fatalf("the preview of %s made a project: %d, then %d", path, len(before), len(after))
		}
		plan := planWrapped(s.home, path, s.Org)
		if preview.Bridge != plan.Bridge || preview.BridgeDefault != plan.BridgeDefault || preview.BridgeOff != plan.BridgeOff ||
			preview.BridgeOrg != plan.BridgeOrg || preview.Nudge != plan.Nudge || (preview.Warning == "") != (plan.Warning == "") {
			t.Errorf("%s: preview %+v, launch %+v", path, preview, plan)
		}
	}
	s, _, dir := projectWith(t, "", "bridge = false\nnudge = true\n")
	same(t, s, dir)
	same(t, s, folder(t)) // no project there yet
	same(t, s, "/")       // too broad to be one
	s.Org = orgIs(&org.Policy{Set: map[string]bool{"bridge": true}})
	same(t, s, dir)
	same(t, s, folder(t))
	s.Org = orgUntrusted
	same(t, s, folder(t))
}
