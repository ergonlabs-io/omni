package api

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
)

// fakeRecordings is the daemon's recorder, as this package sees it.
type fakeRecordings struct {
	mu     sync.Mutex
	starts []SkillRecordStartParams
	ops    []string
	where  []event.ProjectID
}

func (f *fakeRecordings) Start(_ context.Context, project event.ProjectID, p SkillRecordStartParams) (SkillRecordStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, p)
	f.where = append(f.where, project)
	return SkillRecordStatus{RecordingID: "rec_0123456789abcdef"}, nil
}

func (f *fakeRecordings) Control(_ context.Context, project event.ProjectID, p SkillRecordControlParams) (SkillRecordStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, p.Op)
	return SkillRecordStatus{RecordingID: p.RecordingID, Seq: 3}, nil
}

func (f *fakeRecordings) Abort(_ context.Context, project event.ProjectID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, "abort "+id)
	return nil
}

func (f *fakeRecordings) Stop(_ context.Context, project event.ProjectID, id string) (SkillRecordSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, "stop")
	return SkillRecordSummary{RecordingID: id, State: "recorded", Steps: 4}, nil
}

// Remote clients see no recordings: nothing a paired device can hold reaches a
// recording's methods.
func TestRemoteClientsCantReachRecordings(t *testing.T) {
	if slices.Contains(RemoteGrantable, grantRecord) {
		t.Fatal("a paired device can be granted recordings")
	}
	for name, m := range methodTable {
		if strings.HasPrefix(name, "skill.") && m.grant != grantRecord {
			t.Errorf("%s is under grant %q", name, m.grant)
		}
	}
	h := newHarness(t)
	rec := &fakeRecordings{}
	h.srv.cfg.Recordings = rec
	h.srv.grantsFor = func(ClientInfo) []string { return RemoteGrants(RemoteGrantable) }
	phone := h.client("phone")
	refused(t, phone, "skill.record.start", SkillRecordStartParams{Path: h.home, Name: "x", URL: "http://127.0.0.1:1/"}, CodeNotPermitted)
	refused(t, phone, "skill.record.control", SkillRecordControlParams{SkillRecordRef: SkillRecordRef{Path: h.home, RecordingID: "rec_0123456789abcdef"}, Op: "status"}, CodeNotPermitted)
	refused(t, phone, "skill.record.stop", SkillRecordRef{Path: h.home, RecordingID: "rec_0123456789abcdef"}, CodeNotPermitted)
	if len(rec.starts)+len(rec.ops) != 0 {
		t.Fatal("a refused call reached the recorder")
	}
}

// A recording is the person's: a process a session started has no token, so it can't
// start one, and a person's client can.
func TestOnlyAPersonStartsARecording(t *testing.T) {
	h, f := terminalHarness(t)
	rec := &fakeRecordings{}
	h.srv.cfg.Recordings = rec
	c := h.client("person")
	s := h.session(c, "s")
	holder := os.Getpid()
	h.wrap("wrapped")
	f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
	f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	f.put(peer.Process{PID: 300, PPID: 200, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	inside := h.clientAs(f, 300, "inside")
	start := SkillRecordStartParams{ProjectID: s.ProjectID, Name: "read-portfolio", URL: "http://127.0.0.1:1/accounts"}
	if e := refused(t, inside, "skill.record.start", start, CodeNotPermitted); !strings.Contains(e.Message, "terminal") {
		t.Fatalf("%q", e.Message)
	}
	if len(rec.starts) != 0 {
		t.Fatal("a process inside a session started a recording")
	}
	f.connectAs(theirClient)
	person := h.client("theirs")
	start.Token = tokenOf(t, person)
	got := rpc[SkillRecordStatus](t, person, "skill.record.start", start)
	if got.RecordingID == "" || len(rec.starts) != 1 || rec.starts[0].Token != "" || rec.where[0] != s.ProjectID {
		t.Fatalf("%+v %+v", got, rec.starts)
	}
	// Controls need the token too: without it, a process in a session can't steer or
	// stop the person's recording.
	ref := SkillRecordRef{ProjectID: s.ProjectID, RecordingID: got.RecordingID}
	refused(t, inside, "skill.record.control", SkillRecordControlParams{SkillRecordRef: ref, Op: "pause"}, CodeNotPermitted)
	refused(t, inside, "skill.record.stop", ref, CodeNotPermitted)
	if len(rec.ops) != 0 {
		t.Fatalf("a control with no token reached the recorder: %v", rec.ops)
	}
	ref.Token = start.Token
	ctl := rpc[SkillRecordStatus](t, person, "skill.record.control", SkillRecordControlParams{SkillRecordRef: ref, Op: "mistake"})
	sum := rpc[SkillRecordSummary](t, person, "skill.record.stop", ref)
	if ctl.Seq != 3 || sum.Steps != 4 || !slices.Equal(rec.ops, []string{"mistake", "stop"}) {
		t.Fatalf("%+v %+v %v", ctl, sum, rec.ops)
	}
	// A project that isn't there is refused before the recorder hears of it.
	refused(t, person, "skill.record.stop", SkillRecordRef{ProjectID: "prj_nowhere", RecordingID: got.RecordingID, Token: start.Token}, CodeNotFound)
}

// A recording is its client's: when the connection goes, a terminal closed or killed,
// the recording stops, interrupted, rather than run on with nobody reading it.
func TestARecordingStopsWithItsConnection(t *testing.T) {
	h, f := terminalHarness(t)
	rec := &fakeRecordings{}
	h.srv.cfg.Recordings = rec
	c := h.client("person")
	s := h.session(c, "s")
	f.connectAs(theirClient)
	person := h.client("theirs")
	start := SkillRecordStartParams{ProjectID: s.ProjectID, Name: "read-portfolio", URL: "http://127.0.0.1:1/accounts", Token: tokenOf(t, person)}
	got := rpc[SkillRecordStatus](t, person, "skill.record.start", start)
	person.Close()
	deadline := time.Now().Add(testTimeout)
	for {
		rec.mu.Lock()
		ops := slices.Clone(rec.ops)
		rec.mu.Unlock()
		if slices.Contains(ops, "abort "+got.RecordingID) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the recording outlived its connection: %v", ops)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
