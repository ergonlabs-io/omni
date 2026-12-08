package api

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/memory"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

type noSignIns struct{ MCPAuth }

func (noSignIns) List() ([]auth.BoundServer, error)     { return nil, nil }
func (noSignIns) ListEnv() ([]auth.BoundCommand, error) { return nil, nil }

// refusedAs checks a call was refused as unavailable, with the feature's sentence.
func refusedAs(t *testing.T, c *Client, method string, params any, capability string) {
	t.Helper()
	i := slices.IndexFunc(features, func(f feature) bool { return f.name == capability })
	if got := refused(t, c, method, params, CodeUnavailable); got.Message != features[i].missing {
		t.Errorf("%s: %q, want %q", method, got.Message, features[i].missing)
	}
}

// Every method of a feature the daemon doesn't serve is refused the same way.
func TestAMissingFeatureRefusesEveryMethod(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) { s.cfg.Artifacts = nil }
	h.restart()
	c := h.client("a")
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(methodTable)) {
		f := featureOf(name)
		if f == nil {
			continue
		}
		seen[f.name] = true
		refusedAs(t, c, name, Empty{}, f.name)
	}
	for _, f := range features {
		if len(f.namespaces)+len(f.methods) > 0 && !seen[f.name] {
			t.Errorf("%s: no method was tried", f.name)
		}
	}
}

func TestAServedFeatureIsNotRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		native Native
		turnOn func(h *harness, srv *Server)
		method string
		params any
	}{
		CapAttachments: {method: "artifact.check", params: ArtifactCheckParams{}},
		CapBrowser: {turnOn: func(h *harness, srv *Server) { srv.cfg.Browsers = struct{ Browsers }{} },
			method: "browser.unwatch", params: Empty{}},
		CapDocuments: {native: &drawingNative{fakeNative: newFakeNative()}, method: "document.pages", params: DocumentPagesParams{}},
		CapSchedules: {turnOn: func(h *harness, srv *Server) {
			srv.cfg.Schedules = schedule.NewStore(h.home + "/schedules.json")
		}, method: "schedule.list", params: ListSchedulesParams{}},
		CapMemory: {turnOn: func(h *harness, srv *Server) { srv.cfg.Memory = memory.NewFiles(h.home) },
			method: "memory.list", params: ListMemoryParams{}},
		CapMCPAuth: {turnOn: func(h *harness, srv *Server) { srv.cfg.MCPAuth = noSignIns{} },
			method: "mcpAuth.list", params: Empty{}},
		CapPeers: {turnOn: func(h *harness, srv *Server) { srv.cfg.Links = struct{ Links }{} },
			method: "peer.linkAccept", params: PeerLinkAcceptParams{}},
		CapSharing: {turnOn: func(h *harness, srv *Server) {
			srv.cfg.SharingClients = NewSharingClients(h.home + "/clients.json")
		}, method: "client.register", params: RegisterClientParams{Name: "friend"}},
		CapSkills: {turnOn: func(h *harness, srv *Server) { srv.cfg.Skills = &skillstore.Store{} },
			method: "skill.list", params: SkillRef{}},
		CapChannels: {turnOn: func(h *harness, srv *Server) { srv.cfg.ProjectArtifacts = artifacts.NewProjectStore(h.home) },
			method: "channel.list", params: ListChannelsParams{ProjectID: "prj_a"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := unstartedHarness(t, tc.native)
			if tc.turnOn != nil {
				h.tune = func(srv *Server) { tc.turnOn(h, srv) }
			}
			h.start()
			err := h.client("a").Call(context.Background(), tc.method, tc.params, nil)
			var e *Error
			if err != nil && (!errors.As(err, &e) || e.Data.Code == CodeUnavailable) {
				t.Errorf("%s: %v", tc.method, err)
			}
		})
	}
}

// A feature with more than one part refuses what a missing part would do the same
// way, and so does what has no method of its own.
func TestAMissingPartRefusesAsItsFeature(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(srv *Server) {
		srv.cfg.SharingPeer = func(string) (SharingPeer, error) { return SharingPeer{}, nil }
		srv.cfg.Skills = &skillstore.Store{}
		srv.cfg.Links = struct{ Links }{}
	}
	h.start()
	c := h.client("a")
	refusedAs(t, c, "peer.vouch", PeerVouchParams{Device: "a", To: "b"}, CapPeers)
	refusedAs(t, c, "remote.connect", RemoteConnectParams{Device: "a"}, CapPeers)
	refusedAs(t, c, "client.register", RegisterClientParams{Name: "friend"}, CapSharing)
	refusedAs(t, c, "client.revoke", RegisterClientParams{Name: "friend"}, CapSharing)
	refusedAs(t, c, "skill.record.start", SkillRecordStartParams{}, CapSkills)
	refusedAs(t, c, "skill.generate", SkillGenerateParams{}, CapSkills)
	refusedAs(t, c, "session.create", CreateSessionParams{ClientMsgID: "w", Path: h.home, Agent: "claude"}, CapWrapped)
}
