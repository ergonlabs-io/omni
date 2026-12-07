package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// A client the daemon doesn't serve is told which side to update, in words and in
// data.update.
func TestAMismatchNamesWhichSideToUpdate(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		protocol int
		update   string
		words    string
	}{
		{OldestProtocol - 1, UpdateClient, "update omni-desktop 0.9"},
		{ProtocolVersion + 1, UpdateDaemon, "update omni"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		_, _, err := Dial(ctx, h.socket, HelloParams{Protocol: tc.protocol, Client: ClientInfo{Name: "omni-desktop", Version: "0.9"}})
		cancel()
		var e *Error
		if !errors.As(err, &e) || e.Data.Code != CodeVersionMismatch {
			t.Fatalf("protocol %d: %v", tc.protocol, err)
		}
		if e.Data.Update != tc.update || !strings.HasSuffix(e.Message, tc.words) ||
			!strings.Contains(e.Message, fmt.Sprint(tc.protocol)) || !strings.Contains(e.Message, "omni 1.2.3") {
			t.Errorf("protocol %d: %q, update %q", tc.protocol, e.Message, e.Data.Update)
		}
		if e.Data.Range == nil || *e.Data.Range != Protocols() || !slices.Equal(e.Data.Supported, []int{ProtocolVersion}) {
			t.Errorf("protocol %d: %+v", tc.protocol, e.Data)
		}
	}
}

// The field is required: a hello without it doesn't pass as version 0, or as any.
func TestHelloNeedsAProtocol(t *testing.T) {
	h := newHarness(t)
	for _, params := range []string{`{"client":{"name":"raw"}}`, `{"protocol":null,"client":{"name":"raw"}}`} {
		ws := raw(t, h, localOrigin)
		r := exchange(t, ws, `{"jsonrpc":"2.0","id":1,"method":"daemon.hello","params":`+params+`}`)
		if r.Error == nil || r.Error.Data.Code != CodeInvalidParams || !strings.Contains(r.Error.Message, "protocol") {
			t.Errorf("%s: %+v", params, r.Error)
		}
	}
}

func TestHelloSaysWhatTheDaemonServes(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, hello, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: "x"}, Capabilities: []string{"later"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if hello.Protocol != ProtocolVersion || hello.Protocols != Protocols() {
		t.Errorf("%+v", hello)
	}
	// The harness has attachments and nothing that is set up apart.
	want := []string{CapApprovals, CapAttachments, CapEscalations, CapRoster, CapSessions, CapTasks}
	if !slices.Equal(hello.Capabilities, want) {
		t.Errorf("capabilities %v", hello.Capabilities)
	}
	v := rpc[VersionResult](t, c, "daemon.version", Empty{})
	if v.Protocol != ProtocolVersion || v.Protocols != Protocols() || v.Version != "1.2.3" {
		t.Errorf("%+v", v)
	}
}

func TestDaemonMethodsListsWhatIsServed(t *testing.T) {
	h := newHarness(t)
	got := rpc[MethodsResult](t, h.client("x"), "daemon.methods", Empty{})
	byName := map[string]MethodInfo{}
	for _, m := range got.Methods {
		byName[m.Name] = m
	}
	for _, name := range []string{"session.list", "daemon.hello", "artifact.begin", "task.readOutput", "daemon.methods"} {
		if m, ok := byName[name]; !ok || !m.Allowed || m.Stability != StabilityStable {
			t.Errorf("%s: %+v", name, m)
		}
	}
	// Nothing in the harness keeps schedules, runs a browser, pairs or records.
	for _, name := range []string{"schedule.list", "browser.open", "peer.links", "skill.list", "memory.list"} {
		if _, ok := byName[name]; ok {
			t.Errorf("%s is listed", name)
		}
	}
	if !slices.IsSortedFunc(got.Methods, func(a, b MethodInfo) int { return strings.Compare(a.Name, b.Name) }) {
		t.Error("not sorted")
	}
}

// What a session's storage can say reaches a client as a code of its own, not as
// "internal".
func TestStorageErrorsHaveCodes(t *testing.T) {
	for _, tc := range []struct {
		err          error
		code, reason string
	}{
		{fmt.Errorf("%w: seq 4: bad", sessionlog.ErrCorrupt), CodeLogDamaged, ""},
		{sessionlog.ErrExists, CodeSessionExists, ""},
		{sessionlog.ErrLeaseHeld, CodeSessionBusy, ReasonLeaseHeld},
		{fmt.Errorf("open: %w", sessionlog.ErrLocked), CodeSessionBusy, ReasonOpenElsewhere},
	} {
		e := errorOf(tc.err)
		if e.Data.Code != tc.code || e.Data.ReasonCode != tc.reason {
			t.Errorf("%v: %+v", tc.err, e.Data)
		}
	}
}
