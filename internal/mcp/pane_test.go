package mcp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// paneTabs is what the server says the tabs are.
type paneTabs struct {
	Tabs []struct {
		ID     int    `json:"id"`
		URL    string `json:"url"`
		Agent  bool   `json:"agent"`
		Active bool   `json:"active"`
	} `json:"tabs"`
	Held bool `json:"held"`
}

func paneDo(t *testing.T, v *firstparty.Viewer, args map[string]any) (paneTabs, error) {
	t.Helper()
	raw, err := v.Do(context.Background(), args)
	var out paneTabs
	if err == nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: %s", args["op"], raw)
		}
	}
	return out, err
}

// A person's pane on the agent's browser (BR-31): frames, their own navigation, and
// taking it over, against a mock site with no model.
func TestThePaneWatchesNavigatesAndTakesOver(t *testing.T) {
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	origin := strings.TrimSuffix(site.url("/"), "/")

	// The agent goes somewhere and reads it, so it has refs.
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/form")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	read := l.text("browser_read", map[string]any{})
	email := ref(t, read, "textbox", "Email")
	// It leaves the password field focused, for the person to type into.
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "textbox", "Password")}); !strings.Contains(out, "Now at") {
		t.Fatalf("click: %s", out)
	}

	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	st := v.Status()
	if st.Step == nil || st.Step.Phase != firstparty.StepDone || st.Step.Action.Class != event.ClassType || st.Step.Action.Origin != origin || st.Step.Point == nil {
		t.Fatalf("the agent's last step, as the pane has it: %+v", st.Step)
	}

	// Frames come on a stream of their own, as JPEGs, with the tabs.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := v.Frames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	sawTabs, sawFrame := false, false
	sc := bufio.NewScanner(stream)
	sc.Buffer(nil, 8<<20)
	for (!sawTabs || !sawFrame) && sc.Scan() {
		var line struct {
			T    string `json:"t"`
			Data string `json:"data"`
			W    int    `json:"w"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		switch line.T {
		case "tabs":
			sawTabs = true
		case "frame":
			jpeg, err := base64.StdEncoding.DecodeString(line.Data)
			if err != nil || len(jpeg) < 3 || jpeg[0] != 0xFF || jpeg[1] != 0xD8 || line.W != 1280 {
				t.Fatalf("a frame that isn't a 1280-wide JPEG: %d bytes, w %d, %v", len(jpeg), line.W, err)
			}
			sawFrame = true
		}
	}
	if !sawTabs || !sawFrame {
		t.Fatalf("stream ended: tabs %v, frame %v, %v", sawTabs, sawFrame, sc.Err())
	}

	tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
	if err != nil || len(tabs.Tabs) != 1 || !tabs.Tabs[0].Agent || !strings.HasPrefix(tabs.Tabs[0].URL, site.url("/form")) {
		t.Fatalf("tabs: %+v %v", tabs, err)
	}

	// Input before taking over is refused.
	if _, err := paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{{"type": "text", "text": "x"}}}); err == nil || !strings.Contains(err.Error(), "only while you have taken it over") {
		t.Fatalf("input without a takeover: %v", err)
	}

	// Taking over stops every step, reads included.
	if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": true}); err != nil || !tabs.Held {
		t.Fatalf("hold: %+v %v", tabs, err)
	}
	if out := l.text("browser_read", map[string]any{}); !strings.Contains(out, "taken over the browser") {
		t.Fatalf("a read while the person held it: %s", out)
	}
	// A new session taking its turn doesn't end it.
	l.servers.Close()
	other := l.next(t, "ses_other")
	if out := other.text("browser_read", map[string]any{}); !strings.Contains(out, "taken over the browser") {
		t.Fatalf("a new session's read ended the takeover: %s", out)
	}
	other.servers.Close()

	// The person types a password into the page and sends it, and nothing keeps it.
	const typed = "pane-typed-secret-4417"
	if _, err := paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{
		{"type": "keydown", "key": "Meta"}, {"type": "keydown", "key": "a"}, {"type": "keyup", "key": "a"}, {"type": "keyup", "key": "Meta"},
		{"type": "text", "text": typed},
		{"type": "keydown", "key": "Enter"}, {"type": "keyup", "key": "Enter"},
	}}); err != nil {
		t.Fatalf("input while held: %v", err)
	}
	waitFor(t, "the person's own submit reaches the site", func() bool {
		for _, hit := range site.hits() {
			if strings.Contains(hit, "password="+typed) {
				return true
			}
		}
		return false
	})
	if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": false}); err != nil || tabs.Held {
		t.Fatalf("hand back: %+v %v", tabs, err)
	}

	// The next session finds the page as the person left it, and none of what they typed.
	back := l.next(t, "ses_back")
	if out := back.text("browser_navigate", map[string]any{"url": site.url("/form")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	read = back.text("browser_read", map[string]any{})
	if strings.Contains(read, typed) {
		t.Fatalf("what the person typed reached a read:\n%s", read)
	}
	if !strings.Contains(read, "Email") {
		t.Fatalf("read after hand-back: %s", read)
	}
	email = ref(t, read, "textbox", "Email")
	if out := back.text("browser_type", map[string]any{"ref": email, "text": "person@example.invalid"}); !strings.Contains(out, "Now at") {
		t.Fatalf("type after hand-back: %s", out)
	}
	for _, b := range []*bench{l.bench, other.bench, back.bench} {
		b.log.mu.Lock()
		data, _ := json.Marshal(b.log.items)
		b.log.mu.Unlock()
		if strings.Contains(string(data), typed) {
			t.Errorf("what the person typed is in a session's log")
		}
	}

	// A person going somewhere is theirs: the agent has to read again.
	if _, err := paneDo(t, v, map[string]any{"op": "navigate", "url": site.url("/form")}); err != nil {
		t.Fatalf("pane navigate: %v", err)
	}
	if out := back.text("browser_type", map[string]any{"ref": email, "text": "x"}); !strings.Contains(out, "Read it again") {
		t.Fatalf("an agent's ref outlived a person's navigation: %s", out)
	}

	// The pane is held to the browser's level, as the agent is.
	if _, err := paneDo(t, v, map[string]any{"op": "navigate", "url": "https://example.invalid/"}); err == nil || !strings.Contains(err.Error(), "only sites on this computer") {
		t.Fatalf("the pane went off this computer: %v", err)
	}
	// A tab the person opens is theirs.
	tabs, err = paneDo(t, v, map[string]any{"op": "open", "url": site.url("/list")})
	if err != nil || len(tabs.Tabs) != 2 {
		t.Fatalf("open: %+v %v", tabs, err)
	}
	for _, tab := range tabs.Tabs {
		if tab.Active && tab.Agent {
			t.Errorf("a tab the person opened is marked as the agent's: %+v", tab)
		}
	}
	if tabs, err = paneDo(t, v, map[string]any{"op": "close", "tab": tabs.Tabs[1].ID}); err != nil || len(tabs.Tabs) != 1 {
		t.Fatalf("close: %+v %v", tabs, err)
	}
	// The page takes the pane's size, and goes back to its own once no pane watches.
	var sized struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	}
	raw, err := v.Do(context.Background(), map[string]any{"op": "viewport", "width": 584, "height": 766})
	if err != nil || json.Unmarshal(raw, &sized) != nil || sized.Width != 584 || sized.Height != 766 {
		t.Fatalf("viewport: %s %v", raw, err)
	}
	if out := back.text("browser_screenshot", map[string]any{}); !strings.Contains(out, "584x766") {
		t.Errorf("the agent's screenshot doesn't say the page's size: %.300s", out)
	}
	stream.Close()
	waitFor(t, "the page's own size again", func() bool {
		raw, err := v.Do(context.Background(), map[string]any{"op": "tabs"})
		return err == nil && json.Unmarshal(raw, &sized) == nil && sized.Width == 1280
	})
	if _, err := paneDo(t, v, map[string]any{"op": "popout"}); err == nil || !strings.Contains(err.Error(), "no window") {
		t.Errorf("pop out of a headless browser: %v", err)
	}
}

