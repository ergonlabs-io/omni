package mcp

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Captures, on the fake browser server: a value planted in a page's text, its
// links, its address and an error reaches the model, and nothing omni keeps but the
// session's captures. No browser, site or model is involved.

const plantedPage = "PLANTED-7f3a9c41"

// capturing is a bench with the fake browser server and a session to keep captures in.
type capturing struct {
	*bench
	sessions string
	session  event.SessionID
}

func newCapturing(t *testing.T) *capturing {
	t.Helper()
	shop := newShop(t, "browser="+plantedPage)
	def := shop.def
	def.Tier = event.TierBrowse
	launcher := firstparty.New(firstparty.Options{Dir: shop.dir, Root: shop.root, Catalog: []firstparty.Definition{def},
		Enabled: func() []string { return []string{shippedName} }})
	t.Cleanup(launcher.Close)
	c := &capturing{bench: newBench(t, Shipped(launcher)...), sessions: t.TempDir(), session: "ses_capture"}
	c.env.Gate = &tally{answer: event.AllowOnce}
	c.env.Images = &tools.ImageStore{Root: c.sessions, Session: c.session}
	c.env.Captures = &tools.CaptureStore{Root: c.sessions, Session: c.session}
	return c
}

// logged is everything the session's log was given, as JSON.
func (c *capturing) logged(t *testing.T) []byte {
	t.Helper()
	c.log.mu.Lock()
	defer c.log.mu.Unlock()
	var all []byte
	for _, item := range c.log.items {
		data, err := event.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		all = append(append(all, data...), '\n')
	}
	return all
}

// files is every file under dir, by path, with its contents.
func files(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		out[path] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAPageIsACaptureKeptApartFromTheLog(t *testing.T) {
	t.Parallel()
	c := newCapturing(t)
	res := c.run(`{"server":"omni.fake","tool":"` + firstpartytest.BrowserRead + `","arguments":{}}`)
	if res.IsError {
		t.Fatalf("got %s", res.Output)
	}
	// The model is shown the page, and its picture, which is marked.
	if !res.Capture || !strings.Contains(text(t, string(res.Output)), "Your account number is "+plantedPage) {
		t.Fatalf("the model wasn't shown the page: capture %v, %.300s", res.Capture, res.Output)
	}
	if len(res.Images) != 1 || !res.Images[0].Capture {
		t.Fatalf("images %+v", res.Images)
	}

	logged := c.logged(t)
	if bytes.Contains(logged, []byte(plantedPage)) {
		t.Fatalf("the log holds the planted value:\n%s", logged)
	}
	var call event.ToolCall
	c.log.mu.Lock()
	for _, item := range c.log.items {
		if tc, ok := item.Body.(event.ToolCall); ok && tc.Status == event.ToolCompleted {
			call = tc
		}
	}
	c.log.mu.Unlock()
	if call.Capture == nil || call.Capture.Session != c.session || len(call.Images) != 1 || !call.Images[0].Capture {
		t.Fatalf("the call isn't marked as a capture: %+v", call)
	}

	// The text and the picture are with the session's captures, and nowhere else in
	// the session: images/ is for pictures a model may be shown from anywhere.
	dir, err := sessionlog.Dir(c.sessions, c.session)
	if err != nil {
		t.Fatal(err)
	}
	kept := files(t, dir)
	text, ok := kept[filepath.Join(dir, tools.CapturesDir, call.Capture.SHA256)]
	if !ok || !bytes.Contains(text, []byte(plantedPage)) {
		t.Fatalf("the capture isn't kept: %v", kept)
	}
	if _, ok := kept[filepath.Join(dir, tools.CapturesDir, call.Images[0].SHA256)]; !ok {
		t.Fatalf("the picture isn't with the captures: %v", kept)
	}
	for path := range kept {
		if filepath.Base(filepath.Dir(path)) != tools.CapturesDir {
			t.Errorf("%s is outside the captures", path)
		}
	}
	if got, ok := tools.LoadCapture(c.sessions, c.session, *call.Capture); !ok || !bytes.Equal(got, text) {
		t.Fatal("the session can't read its own capture back")
	}
	if _, ok := tools.LoadCapture(c.sessions, "ses_fork", *call.Capture); ok {
		t.Fatal("another session read the capture")
	}

	// The page was long enough to be cut, and nothing of it went to the output folder,
	// where a command could read it.
	if out := files(t, c.servers.opts.OutputDir); len(out) != 0 {
		t.Fatalf("the output folder has %v", out)
	}
	if strings.Contains(string(res.Output), "outputFile") {
		t.Fatalf("the result names a file: %.300s", res.Output)
	}
}

func TestABrowsersErrorsAndAddressesAreScrubbedOnTheLog(t *testing.T) {
	t.Parallel()
	c := newCapturing(t)
	res := c.run(`{"server":"omni.fake","tool":"` + firstpartytest.BrowserFail + `","arguments":{"url":"https://bank.example/x?otp=` + plantedPage + `"}}`)
	if !res.IsError {
		t.Fatalf("got %s", res.Output)
	}
	logged := c.logged(t)
	if bytes.Contains(logged, []byte(plantedPage)) {
		t.Fatalf("the log holds the planted value:\n%s", logged)
	}
	// The call's input is on the log, with the address it named scrubbed.
	if !bytes.Contains(logged, []byte(`https://bank.example/x?…`)) {
		t.Fatalf("the input's address isn't on the log scrubbed:\n%s", logged)
	}
	var call event.ToolCall
	c.log.mu.Lock()
	for _, item := range c.log.items {
		if tc, ok := item.Body.(event.ToolCall); ok {
			call = tc
		}
	}
	c.log.mu.Unlock()
	if call.Status != event.ToolFailed || call.Capture == nil {
		t.Fatalf("the failure isn't a capture: %+v", call)
	}
	var in map[string]any
	if err := json.Unmarshal(call.RawInput, &in); err != nil {
		t.Fatal(err)
	}
}

// Without a place for captures, a page's text is kept nowhere: the log says so.
func TestAPageWithNowhereToGoIsNotLogged(t *testing.T) {
	t.Parallel()
	c := newCapturing(t)
	c.env.Captures = nil
	c.run(`{"server":"omni.fake","tool":"` + firstpartytest.BrowserRead + `","arguments":{}}`)
	logged := c.logged(t)
	if bytes.Contains(logged, []byte(plantedPage)) || !bytes.Contains(logged, []byte("not kept")) {
		t.Fatalf("got\n%.2000s", logged)
	}
}
