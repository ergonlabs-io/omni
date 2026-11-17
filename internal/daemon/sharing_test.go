package daemon

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestProjectSharingWritesConfirmValidateAuditAndRevoke(t *testing.T) {
	projects, p, _ := projectWith(t, "", "")
	home := testHome(t)
	srv := api.New(api.Config{Sessions: sessionlog.NewStore(filepath.Join(projects.home, "sessions")), Projects: projects, SharingClients: api.NewSharingClients(filepath.Join(home, "clients.json")), SharingPeer: func(name string) (api.SharingPeer, error) {
		return api.SharingPeer{Found: name == "own-laptop", Live: true, Own: true, Key: "SHA256:own-laptop", Remote: []string{"session.observe"}}, nil
	}, Secrets: func() *tools.Secrets { return tools.NewSecrets(nil) }})
	socket := filepath.Join(home, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	owner, _, err := api.Dial(ctx, socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "owner"}})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	var client api.RegisterClientResult
	if err := owner.Call(ctx, "client.register", api.RegisterClientParams{Name: "reviewer"}, &client); err != nil {
		t.Fatal(err)
	}
	var session api.SessionResult
	if err := owner.Call(ctx, "session.create", api.CreateSessionParams{ProjectID: p.ID, ClientMsgID: "s"}, &session); err != nil {
		t.Fatal(err)
	}
	set := api.ProjectConfigSetParams{ProjectConfigRef: api.ProjectConfigRef{ProjectID: p.ID}, Key: "sharing", Value: `[{audience="client:reviewer",level="view"}]`}
	err = owner.Call(ctx, "project.config.set", set, nil)
	var refusal *api.Error
	if !errors.As(err, &refusal) || refusal.Data.Code != api.CodeConfirmationRequired {
		t.Fatalf("sharing did not require confirmation: %v", err)
	}
	var result api.ProjectConfigWriteResult
	set.Confirm = true
	if err := owner.Call(ctx, "project.config.set", set, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Loosened) != 1 {
		t.Fatal("missing sharing loosening")
	}
	shared, _, err := api.Dial(ctx, socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: client.Name}, Credential: client.Credential})
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close()
	if err := shared.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: session.Session.ID}, nil); err != nil {
		t.Fatal(err)
	}
	// A level increase is a new loosening, even with an existing audience.
	set.Value = `[{audience="client:reviewer",level="control"}]`
	set.Confirm = false
	err = owner.Call(ctx, "project.config.set", set, nil)
	if !errors.As(err, &refusal) || refusal.Data.Code != api.CodeConfirmationRequired {
		t.Fatalf("raise didn't ask: %v", err)
	}
	// Unknown client and paired names are refused, through both set and replace.
	for _, name := range []string{"client:missing", "peer:missing", "everyone"} {
		err := owner.Call(ctx, "project.config.replace", api.ProjectConfigReplaceParams{ProjectConfigRef: set.ProjectConfigRef, Settings: `sharing=[{audience="` + name + `",level="view"}]`, Confirm: true}, nil)
		if !errors.As(err, &refusal) || refusal.Data.Code != api.CodeInvalidParams {
			t.Fatalf("accepted unknown audience %s: %v", name, err)
		}
	}
	if err := owner.Call(ctx, "project.config.unset", api.ProjectConfigUnsetParams{ProjectConfigRef: set.ProjectConfigRef, Key: "sharing"}, nil); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case _, ok := <-shared.Notifications():
			if !ok {
				goto closed
			}
		case <-ctx.Done():
			t.Fatal("project revocation left subscription open")
		}
	}
closed:
	if err := shared.Call(ctx, "session.get", api.SessionRef{SessionID: session.Session.ID}, nil); err == nil {
		t.Fatal("revoked connection still authorized")
	}
	var history api.ProjectConfigHistoryResult
	if err := owner.Call(ctx, "project.config.history", set.ProjectConfigRef, &history); err != nil {
		t.Fatal(err)
	}
	if len(history.Changes) != 2 || len(history.Changes[0].SharingAfter) != 1 || len(history.Changes[1].SharingBefore) != 1 || len(history.Changes[1].SharingAfter) != 0 {
		t.Fatalf("missing grant/revoke audit: %+v", history)
	}
	// Device entries are accepted as settings, without granting remote methods.
	set.Value = `[{audience="my-devices",level="control"},{audience="peer:own-laptop",level="chat"}]`
	set.Confirm = true
	if err := owner.Call(ctx, "project.config.set", set, nil); err != nil {
		t.Fatal(err)
	}
	// C3-19 added session.manage, deliberately: a pin's grants are a ceiling over
	// what sharing gives the device, and control needs it. Anything more is a change
	// to review.
	if !slices.Equal(api.RemoteGrantable, []string{"approval.decide", "session.observe", "session.prompt", "session.manage"}) {
		t.Fatalf("remote grants changed: %v", api.RemoteGrantable)
	}
}

// A sharing entry for a client revoked since it was written must not stop the owner
// changing anything else in the project's settings, or removing the entry.
func TestStaleSharingEntryDoesNotBlockOtherSettingsWrites(t *testing.T) {
	projects, p, _ := projectWith(t, "", "")
	home := testHome(t)
	srv := api.New(api.Config{Sessions: sessionlog.NewStore(filepath.Join(projects.home, "sessions")), Projects: projects, SharingClients: api.NewSharingClients(filepath.Join(home, "clients.json")), Secrets: func() *tools.Secrets { return tools.NewSecrets(nil) }})
	socket := filepath.Join(home, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		<-done
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	owner, _, err := api.Dial(ctx, socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "owner"}})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	ref := api.ProjectConfigRef{ProjectID: p.ID}
	for _, name := range []string{"gone", "kept"} {
		if err := owner.Call(ctx, "client.register", api.RegisterClientParams{Name: name}, nil); err != nil {
			t.Fatal(err)
		}
	}
	both := api.ProjectConfigSetParams{ProjectConfigRef: ref, Key: "sharing", Value: `[{audience="client:gone",level="view"},{audience="client:kept",level="view"}]`, Confirm: true}
	if err := owner.Call(ctx, "project.config.set", both, nil); err != nil {
		t.Fatal(err)
	}
	if err := owner.Call(ctx, "client.revoke", api.RegisterClientParams{Name: "gone"}, nil); err != nil {
		t.Fatal(err)
	}
	// An unrelated change goes through while the stale entry stands.
	if err := owner.Call(ctx, "project.config.set", api.ProjectConfigSetParams{ProjectConfigRef: ref, Key: "nudge", Value: "true"}, nil); err != nil {
		t.Fatalf("stale entry blocked an unrelated write: %v", err)
	}
	// Adding a new entry for the revoked name is still refused.
	err = owner.Call(ctx, "project.config.set", api.ProjectConfigSetParams{ProjectConfigRef: ref, Key: "sharing", Value: `[{audience="client:gone",level="chat"},{audience="client:kept",level="view"}]`, Confirm: true}, nil)
	var refusal *api.Error
	if !errors.As(err, &refusal) || refusal.Data.Code != api.CodeInvalidParams {
		t.Fatalf("raised a revoked client: %v", err)
	}
	// Dropping the stale entry while keeping the other is a tightening.
	if err := owner.Call(ctx, "project.config.set", api.ProjectConfigSetParams{ProjectConfigRef: ref, Key: "sharing", Value: `[{audience="client:kept",level="view"}]`}, nil); err != nil {
		t.Fatalf("removing a stale entry failed: %v", err)
	}
}
