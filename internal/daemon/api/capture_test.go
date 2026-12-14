package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Captures, in the daemon: a value planted in what a browser showed a session
// goes to the local owner who asks for it, and nowhere else: not to a paired phone,
// a peer or anything else without the capture grant, and not into the daemon's own
// log. After the capture retention it is gone from the captures and from the stored
// requests that carried it to the model, while the session runs too. No browser, site
// or model is involved.

const plantedCapture = "PLANTED-c4a7e02b"

type captured struct {
	*harness
	owner   *Client
	id      event.SessionID
	dir     string
	text    event.Capture
	picture event.Image
	clock   time.Time
}

func newCaptured(t *testing.T) *captured {
	t.Helper()
	h := unstartedHarness(t, nil)
	c := &captured{harness: h, clock: time.Now()}
	sessions := filepath.Join(h.home, "sessions")
	h.tune = func(s *Server) {
		s.cfg.SessionFiles = sessions
		s.cfg.Retention = func() time.Duration { return 30 * 24 * time.Hour }
		s.now = func() time.Time { return c.clock }
	}
	h.start()
	c.owner = h.client("desktop")
	c.id = h.session(c.owner, "m1").ID
	dir, err := sessionlog.Dir(sessions, c.id)
	if err != nil {
		t.Fatal(err)
	}
	c.dir = dir

	page, _ := json.Marshal(map[string]any{"output": "Your account number is " + plantedCapture + ". https://bank.example/statement?acct=" + plantedCapture})
	c.text, err = (&tools.CaptureStore{Root: sessions, Session: c.id}).Keep(page)
	if err != nil {
		t.Fatal(err)
	}
	c.picture, err = (&tools.ImageStore{Root: sessions, Session: c.id, Capture: true}).Keep(pngOf(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessionlog.OpenRequests(dir).PutRequest("main", []byte(`{"messages":[{"role":"user","content":"page: `+plantedCapture+`"}]}`)); err != nil {
		t.Fatal(err)
	}
	done := time.Now().UnixMilli()
	note, _ := json.Marshal("[page capture, kept apart from the log for a short time]")
	ask := approval("apr-nav")
	ask.Subject.Consequence = &event.Consequence{Summary: "Go to a page", Site: "https://bank.example",
		Values: []event.ConsequenceValue{{Label: "address", Value: "https://bank.example/next?acct=" + plantedCapture}}}
	h.seed(c.id,
		event.ToolCall{ToolCallID: "tc_1", Tool: "mcp", ToolKind: event.ToolKindOther, Title: "mcp omni.browser browser_snapshot",
			Status: event.ToolCompleted, RawInput: json.RawMessage(`{"server":"omni.browser","tool":"browser_snapshot"}`), RawOutput: note,
			CompletedAtMs: &done, Capture: &c.text, Images: []event.Image{c.picture}},
		// The model's own words keep an address whole on the local log.
		event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: "I read https://bank.example/statement?acct=" + plantedCapture}}},
		ask,
	)
	return c
}

// pngOf is a small picture of a page.
func pngOf(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "site", "public", "favicon.png"))
	if err == nil {
		if err := tools.CheckImage(data, t.TempDir()); err == nil {
			return data
		}
	}
	// A 1x1 PNG.
	return []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\xc9\xfe\x92\xef\x00\x00\x00\x00IEND\xaeB`\x82")
}

func (c *captured) phone() *Client {
	c.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve, grantApproval, grantSchedulePause} }
	return c.client("phone")
}

func TestOnlyTheLocalOwnerGetsWhatABrowserShowed(t *testing.T) {
	c := newCaptured(t)

	// The owner reads the log whole, and a capture when it asks for one.
	mine, _ := json.Marshal(rpc[ReadResult](t, c.owner, "session.read", ReadParams{SessionID: c.id}))
	if !bytes.Contains(mine, []byte("acct="+plantedCapture)) || !bytes.Contains(mine, []byte(c.text.SHA256)) {
		t.Fatalf("the owner's read: %s", mine)
	}
	got := rpc[ReadCaptureResult](t, c.owner, "session.readCapture", ReadCaptureParams{SessionID: c.id, SHA256: c.text.SHA256})
	if !bytes.Contains(got.Data, []byte(plantedCapture)) {
		t.Fatalf("the owner's capture: %+v", got)
	}
	if got := rpc[ReadCaptureResult](t, c.owner, "session.readCapture", ReadCaptureParams{SessionID: c.id, SHA256: c.picture.SHA256}); len(got.Data) == 0 {
		t.Fatal("the owner can't see the picture")
	}
	if got := rpc[ReadCaptureResult](t, c.owner, "session.readCapture", ReadCaptureParams{SessionID: c.id, SHA256: strings.Repeat("0", 64)}); !got.Gone {
		t.Fatalf("a capture the log doesn't name: %+v", got)
	}

	// A phone gets the steps: no capture, no picture of a page, no address whole.
	phone := c.phone()
	refused(t, phone, "session.readCapture", ReadCaptureParams{SessionID: c.id, SHA256: c.text.SHA256}, CodeNotPermitted)
	read := rpc[ReadResult](t, phone, "session.read", ReadParams{SessionID: c.id})
	theirs, _ := json.Marshal(read)
	if bytes.Contains(theirs, []byte(plantedCapture)) || bytes.Contains(theirs, []byte(c.text.SHA256)) || bytes.Contains(theirs, []byte(c.picture.SHA256)) {
		t.Fatalf("the phone's read: %s", theirs)
	}
	if !bytes.Contains(theirs, []byte("https://bank.example/statement?…")) {
		t.Fatalf("the phone isn't told there was an address: %s", theirs)
	}

	var snap SubscribeResult
	if err := phone.Call(t.Context(), "session.subscribe", SubscribeParams{SessionID: c.id, From: new(uint64), Deltas: true}, &snap); err != nil {
		t.Fatal(err)
	}
	all, _ := json.Marshal(snap)
	for range read.Entries {
		e, _ := json.Marshal(nextEntry(t, phone))
		all = append(all, e...)
	}
	if bytes.Contains(all, []byte(plantedCapture)) || bytes.Contains(all, []byte(c.text.SHA256)) {
		t.Fatalf("the phone's subscription: %s", all)
	}
	if len(snap.PendingApprovals) != 1 {
		t.Fatalf("the phone isn't shown the question: %s", all)
	}

	if strings.Contains(c.logged(), plantedCapture) {
		t.Fatalf("the daemon's log: %s", c.logged())
	}
}

func TestCapturesAndTheRequestsThatCarriedThemGoAfterTheRetention(t *testing.T) {
	c := newCaptured(t)
	captures := filepath.Join(c.dir, tools.CapturesDir)
	requests := filepath.Join(c.dir, "requests")

	// Not yet: a week is the default.
	c.clock = time.Now().Add(6 * 24 * time.Hour)
	if got, err := c.srv.SweepCaptures(t.Context()); err != nil || got.Captures != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(captures, c.text.SHA256)); err != nil {
		t.Fatal(err)
	}

	c.clock = time.Now().Add(8 * 24 * time.Hour)
	got, err := c.srv.SweepCaptures(t.Context())
	if err != nil || got.Captures != 2 || got.Requests != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	left, _ := os.ReadDir(captures)
	if len(left) != 0 {
		t.Fatalf("left %v", left)
	}
	if _, err := os.Stat(requests); !os.IsNotExist(err) {
		t.Fatalf("the stored requests are still there: %v", err)
	}
	if got := rpc[ReadCaptureResult](t, c.owner, "session.readCapture", ReadCaptureParams{SessionID: c.id, SHA256: c.text.SHA256}); !got.Gone {
		t.Fatalf("%+v", got)
	}
	// The session is still there, with its log: only what the browser showed went.
	if _, err := os.Stat(c.dir); err != nil {
		t.Fatal(err)
	}
	walk := func() []byte {
		var all []byte
		filepathWalk(t, c.dir, func(data []byte) { all = append(all, data...) })
		return all
	}
	if bytes.Contains(walk(), []byte("Your account number")) {
		t.Fatal("the page's text is still in the session's files")
	}
}

// A capture retention of 0 keeps a session's captures while something runs it, and no
// longer.
func TestNoCaptureRetentionRemovesThemOnceNothingRunsTheSession(t *testing.T) {
	c := newCaptured(t)
	c.srv.cfg.CaptureRetention = func() time.Duration { return 0 }
	held, err := c.store.Acquire(t.Context(), c.id)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.srv.SweepCaptures(t.Context()); err != nil || got.Captures != 0 {
		t.Fatalf("while held: %+v %v", got, err)
	}
	held.Release()
	if got, err := c.srv.SweepCaptures(t.Context()); err != nil || got.Captures != 2 || got.Requests != 1 {
		t.Fatalf("%+v %v", got, err)
	}
}

// A capture past its retention goes even while the session runs or a client follows
// it, and so do the stored requests that carried it, under the writer that has them
// open. The writer goes on, and anything that reads an old request is told the page
// was removed.
func TestARunningSessionLosesItsOldCapturesAndItsRequestsTogether(t *testing.T) {
	for name, hold := range map[string]func(c *captured) func(){
		"running": func(c *captured) func() {
			held, err := c.store.Acquire(t.Context(), c.id)
			if err != nil {
				t.Fatal(err)
			}
			return func() { held.Release() }
		},
		"followed": func(c *captured) func() {
			follower := c.client("phone")
			rpc[SubscribeResult](t, follower, "session.subscribe", SubscribeParams{SessionID: c.id})
			if _, err := c.store.Acquire(t.Context(), c.id); !errors.Is(err, sessionlog.ErrLeaseHeld) {
				t.Fatalf("the follower doesn't hold it: %v", err)
			}
			return func() { follower.Close() }
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCaptured(t)
			// The writer, with its chain open and the page in it.
			writer := sessionlog.OpenRequests(c.dir)
			defer writer.Close()
			old, err := writer.PutRequest("main", []byte(`{"messages":[{"role":"tool","content":"Your account number is `+plantedCapture+`"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			release := hold(c)
			defer release()

			c.clock = time.Now().Add(8 * 24 * time.Hour)
			if got, err := c.srv.SweepCaptures(t.Context()); err != nil || got.Captures != 2 || got.Requests != 1 {
				t.Fatalf("while held: %+v %v", got, err)
			}
			var all []byte
			filepathWalk(t, c.dir, func(data []byte) { all = append(all, data...) })
			if bytes.Contains(all, []byte("Your account number")) {
				t.Fatal("the page's text is still in the session's files")
			}
			_, err = sessionlog.NewRequestReader(c.dir).Get(old)
			if !errors.Is(err, sessionlog.ErrRequestRemoved) || !strings.Contains(err.Error(), "a page omni's browser showed") {
				t.Fatalf("reading the old request: %v", err)
			}

			// The writer goes on, from a new chain.
			next, err := writer.PutRequest("main", []byte(`{"messages":[{"role":"tool","content":"`+project.CaptureGone+`"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			if err := writer.Sync(next); err != nil {
				t.Fatal(err)
			}
			if body, err := sessionlog.NewRequestReader(c.dir).Get(next); err != nil || !bytes.Contains(body, []byte("no longer kept")) {
				t.Fatalf("the next request: %q %v", body, err)
			}
			// Nothing is left for a later sweep.
			if got, err := c.srv.SweepCaptures(t.Context()); err != nil || got.Captures != 0 || got.Requests != 0 {
				t.Fatalf("the next sweep: %+v %v", got, err)
			}
		})
	}
}

func filepathWalk(t *testing.T, dir string, fn func([]byte)) {
	t.Helper()
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil {
			fn(data)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
