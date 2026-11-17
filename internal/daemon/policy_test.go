package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// logOf is a log with these bodies on it, for what reads one.
func logOf(t *testing.T, bodies ...event.Body) sessionlog.Log {
	t.Helper()
	store := sessionlog.NewStore(t.TempDir())
	ctx := context.Background()
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_policy", Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	for i, body := range bodies {
		item := event.Item{ID: event.ItemID(fmt.Sprintf("i%d", i)), Version: event.Version, Body: body}
		if _, err := log.Append(ctx, lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
	return log
}

func writePolicyFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeOrgPolicy installs an org policy with one rule, as MDM would.
func writeOrgPolicy(t *testing.T, src org.Source, rule string) {
	t.Helper()
	if err := os.MkdirAll(src.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writePolicyFile(t, filepath.Join(src.Dir, org.MDMFile), fmt.Sprintf("org = \"acme\"\nversion = 1\nrules = [%q]\n", rule))
}

func decideBash(t *testing.T, e policy.Engine) policy.Decision {
	t.Helper()
	v, err := e.Check(context.Background(), policy.Query{Subject: event.Subject{Type: policy.SubjectTool, Tool: "bash"}})
	if err != nil {
		t.Fatal(err)
	}
	return v.Decision
}

func TestPolicyFilesLayer(t *testing.T) {
	dir := t.TempDir()
	files := PolicyFiles{Org: org.ForTests(filepath.Join(dir, "org"), filepath.Join(dir, "cache"), dir), User: filepath.Join(dir, "user")}
	rw, ro, granted := t.TempDir(), t.TempDir(), t.TempDir()
	session := api.NativeSession{
		Meta: event.SessionMeta{Folders: []event.Folder{{Path: rw, Access: event.AccessRW}, {Path: ro, Access: event.AccessRO}}},
		Log:  logOf(t, event.FolderGrant{Path: granted, Access: event.AccessRW}),
	}
	engine := func() policy.Engine {
		t.Helper()
		e, err := files.For(context.Background(), session)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	expect := func(step string, want policy.Decision) {
		t.Helper()
		if got := decideBash(t, engine()); got != want {
			t.Fatalf("%s: got %s, want %s", step, got, want)
		}
	}

	expect("no files", policy.Allow)
	writePolicyFile(t, files.User, "tool bash * ask\n")
	expect("the owner's", policy.Ask)
	writeOrgPolicy(t, files.Org, "tool bash * allow")
	expect("the org beats the owner", policy.Allow)
	writePolicyFile(t, config.ProjectConfigPath(ro), "policy = [\"tool bash * deny\"]\n")
	expect("a read-only folder has no say", policy.Allow)
	writePolicyFile(t, config.ProjectConfigPath(rw), "policy = [\"tool bash * ask\"]\n")
	expect("a repo narrows the org", policy.Ask)
	writePolicyFile(t, config.ProjectConfigPath(granted), "policy = [\"tool bash * deny\"]\n")
	expect("so does a folder granted since", policy.Deny)
}

// A worktree of its own holds what was committed. A repo's rules still bind the
// session that uses one, whatever the checkout has in it.
func TestAChildKeepsTheRulesAboveIt(t *testing.T) {
	top, middle, own := t.TempDir(), t.TempDir(), t.TempDir()
	writePolicyFile(t, config.ProjectConfigPath(top), "policy = [\"tool bash * deny\"]\n")
	metas := map[event.SessionID]event.SessionMeta{
		"ses_top":    {ID: "ses_top", Folders: []event.Folder{{Path: top, Access: event.AccessRW}}},
		"ses_middle": {ID: "ses_middle", Parent: &event.ParentRef{Session: "ses_top"}, Folders: []event.Folder{{Path: middle, Access: event.AccessRW}}},
	}
	f := PolicyFiles{Session: func(_ context.Context, id event.SessionID) (event.SessionMeta, error) { return metas[id], nil }}
	engine, err := f.For(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{Parent: &event.ParentRef{Session: "ses_middle"}, Folders: []event.Folder{{Path: own, Access: event.AccessRW}}},
		Log:  logOf(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := decideBash(t, engine); got != policy.Deny {
		t.Fatalf("got %s", got)
	}
}

func TestPolicyThatCantBeReadIsAnError(t *testing.T) {
	bad := "tool bash * perhaps\n"
	for name, setup := range map[string]func(t *testing.T, f PolicyFiles, repo string){
		"org": func(t *testing.T, f PolicyFiles, _ string) { writeOrgPolicy(t, f.Org, strings.TrimSpace(bad)) },
		"org enrolled, no policy": func(t *testing.T, f PolicyFiles, _ string) {
			if err := os.Mkdir(f.Org.Dir, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"user": func(t *testing.T, f PolicyFiles, _ string) { writePolicyFile(t, f.User, bad) },
		"repo": func(t *testing.T, _ PolicyFiles, repo string) {
			writePolicyFile(t, config.ProjectConfigPath(repo), "policy = [\"perhaps\"]\n")
		},
		"repo type": func(t *testing.T, _ PolicyFiles, repo string) {
			writePolicyFile(t, config.ProjectConfigPath(repo), "policy = 3\n")
		},
		"repo toml": func(t *testing.T, _ PolicyFiles, repo string) {
			writePolicyFile(t, config.ProjectConfigPath(repo), "policy = [\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, repo := t.TempDir(), t.TempDir()
			f := PolicyFiles{Org: org.ForTests(filepath.Join(dir, "org"), filepath.Join(dir, "cache"), dir), User: filepath.Join(dir, "user")}
			setup(t, f, repo)
			s := api.NativeSession{
				Meta: event.SessionMeta{Folders: []event.Folder{{Path: repo, Access: event.AccessRW}}},
				Log:  logOf(t),
			}
			if _, err := f.For(context.Background(), s); err == nil {
				t.Fatal("no error, so a rule someone wrote isn't being followed")
			}
		})
	}
}

// A file that can't be read stops the run and says so, where a client can see it.
func TestPolicyThatCantBeReadStopsARun(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "policy")
	writePolicyFile(t, user, "tool bash * perhaps\n")
	c, store, _ := nativeDaemonPolicy(t, PolicyFiles{User: user}.For,
		anthropicReply("", "touch ran"), anthropicReply("done", ""))
	workspace := folder(t)
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "make a file"}}},
	}).Session

	waitForNotice(t, store, created.ID, loop.NoticeCannotRun)
	entries, err := store.Peek(context.Background(), created.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(entries, func(e event.Entry) bool {
		n, ok := e.Item.Body.(event.Notice)
		return ok && strings.Contains(n.Text, user+":1")
	}) {
		t.Fatal("nothing says which rule is the matter")
	}
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran with its policy unread")
	}
}

// A rule on disk reaches a real run: it asks, over the protocol any client uses.
func TestAPolicyFileReachesARun(t *testing.T) {
	user := filepath.Join(t.TempDir(), "policy")
	writePolicyFile(t, user, "tool bash * ask\n")
	c, _, _ := nativeDaemonPolicy(t, PolicyFiles{User: user}.For,
		anthropicReply("", "touch ran"), anthropicReply("done", ""))
	workspace := folder(t)
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "make a file"}}},
	}).Session

	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateRequiresAction })
	pending := nativeCall[api.ListApprovalsResult](t, c, "approval.list", api.ListApprovalsParams{})
	if len(pending.Approvals) != 1 {
		t.Fatalf("%+v", pending)
	}
	req := pending.Approvals[0].Request
	if req.ReasonCode != event.ReasonPolicy || !strings.Contains(req.Title, user) {
		t.Fatalf("%+v", req)
	}
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran before anyone answered")
	}
	nativeCall[api.SeqResult](t, c, "approval.decide", api.DecideParams{ApprovalID: req.ApprovalID, ClientMsgID: "d1", Decision: event.AllowOnce})
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 8 })
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err != nil {
		t.Fatal(err)
	}
}

// A fork of a session in a worktree of its own stands where that session stands.
func TestAForkKeepsTheRulesAboveIt(t *testing.T) {
	top, own := t.TempDir(), t.TempDir()
	writePolicyFile(t, config.ProjectConfigPath(top), "policy = [\"tool bash * deny\"]\n")
	metas := map[event.SessionID]event.SessionMeta{
		"ses_top":   {ID: "ses_top", Folders: []event.Folder{{Path: top, Access: event.AccessRW}}},
		"ses_child": {ID: "ses_child", Parent: &event.ParentRef{Session: "ses_top"}, Folders: []event.Folder{{Path: own, Access: event.AccessRW}}},
	}
	f := PolicyFiles{Session: func(_ context.Context, id event.SessionID) (event.SessionMeta, error) { return metas[id], nil }}
	engine, err := f.For(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ForkOf: "ses_child", Folders: []event.Folder{{Path: own, Access: event.AccessRW}}},
		Log:  logOf(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := decideBash(t, engine); got != policy.Deny {
		t.Fatalf("got %s", got)
	}
}

// A browser child's rules come from the role its record holds, so a policy file that
// allows everything still leaves it without a shell, and its sibling with one.
func TestPolicyFilesGiveABrowserChildNoShell(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user")
	writePolicyFile(t, user, "tool bash * allow\ntool edit * allow\n")
	files := PolicyFiles{Org: org.ForTests(filepath.Join(dir, "org"), filepath.Join(dir, "cache"), dir), User: user}
	for role, want := range map[event.SessionRole]policy.Decision{"": policy.Allow, event.RoleBrowser: policy.Deny} {
		e, err := files.Of(context.Background(), event.SessionMeta{Role: role}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := decideBash(t, e); got != want {
			t.Errorf("role %q: bash is %s, want %s", role, got, want)
		}
	}
}
