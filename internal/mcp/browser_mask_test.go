package mcp

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// noShot is the agent's text when a screenshot was refused, and fails the test if a
// picture came back.
func noShot(t *testing.T, l *live, path string) string {
	t.Helper()
	l.text("browser_navigate", map[string]any{"url": l.site.url(path)})
	if path == "/late" {
		l.site.await(t, "late-added")
	}
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 {
		t.Fatalf("%s: a picture was shown", path)
	}
	out := string(res.Output)
	if !strings.Contains(out, "No screenshot was taken") || !strings.Contains(out, "browser_read") {
		t.Fatalf("%s: %s", path, out)
	}
	if strings.Contains(out, "hunter2") || strings.Contains(out, "4111") {
		t.Errorf("%s: the refusal shows a value: %s", path, out)
	}
	return out
}

// A page with a password, card or code field gets no screenshot: in the open,
// in a closed shadow root, in a frame of its own origin, in a frame of another site
// (another process), and whatever the page does to hide it or confuse omni's own
// marks. The refusal says why and never what the field holds.
func TestScreenshotsAreRefusedOnPagesWithSecretFields(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	for _, path := range []string{"/mask-open", "/mask-closed", "/mask-frames", "/cross-pw", "/mask-throw", "/mask-strip", "/mask-glass", "/mask-override", "/late"} {
		noShot(t, l, path)
	}
}

// A plain page still gets its screenshot, as a JPEG.
func TestAPlainPageStillGetsAScreenshot(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	root := t.TempDir()
	l.env.Images = &tools.ImageStore{Root: root, Session: "s"}
	l.text("browser_navigate", map[string]any{"url": site.url("/plain")})
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 1 || res.Images[0].MediaType != "image/jpeg" {
		t.Fatalf("no picture: %s", res.Output)
	}
	if _, ok := tools.LoadImage(root, res.Images[0]); !ok {
		t.Fatal("the picture isn't there")
	}
	// A frame of another site (another process) with nothing secret in it still
	// captures: omni looked into it and found nothing.
	l.text("browser_navigate", map[string]any{"url": site.url("/cross-ok")})
	if res := l.browse("browser_screenshot", map[string]any{}); len(res.Images) != 1 {
		t.Fatalf("a harmless cross-site frame: %s", res.Output)
	}
}

// Once text was typed on an origin, by the agent or by the person, that
// origin's pages get no screenshot for the rest of the session, whatever they show.
func TestScreenshotsAreRefusedOnceTextWasTypedOnTheOrigin(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/plain")})
	read := l.text("browser_read", map[string]any{})
	l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Search"), "text": "some words"})
	if out := noShot(t, l, "/plain"); !strings.Contains(out, "typed") {
		t.Errorf("the refusal doesn't say why: %s", out)
	}

	// The person's typing counts the same, on another origin than the agent's.
	l2 := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	v, err := l2.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	l2.text("browser_navigate", map[string]any{"url": site.other.URL + "/inner"})
	paneDo(t, v, map[string]any{"op": "hold", "on": true})
	paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{{"type": "text", "text": "private words"}}})
	paneDo(t, v, map[string]any{"op": "hold", "on": false})
	l2.text("browser_navigate", map[string]any{"url": site.other.URL + "/inner"})
	res := l2.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 || !strings.Contains(string(res.Output), "typed") {
		t.Errorf("a screenshot after the person typed: %s", res.Output)
	}
}

// Text typed anywhere is refused where it shows up on another site, and a hold
// with no field change and no key still counts for every page that was open.
func TestScreenshotsAreRefusedWhereTypedTextShowsUp(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	// The person types a word through a hold on one site, and it shows up on another
	// site, where nothing marks the site as typed on: the text itself is what refuses.
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	vp, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer vp.Close()
	l.text("browser_navigate", map[string]any{"url": site.url("/plain")})
	paneDo(t, vp, map[string]any{"op": "hold", "on": true})
	paneDo(t, vp, map[string]any{"op": "input", "events": []map[string]any{{"type": "text", "text": "zebra-stripes"}}})
	paneDo(t, vp, map[string]any{"op": "hold", "on": false})
	l.text("browser_navigate", map[string]any{"url": strings.Replace(site.other.URL, "localhost", "say.localhost", 1) + "/say?t=zebra-stripes"})
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 || !strings.Contains(string(res.Output), "is on the page") {
		t.Errorf("typed text on another site: %s", res.Output)
	}
	// The same text in a script isn't drawn, and doesn't refuse.
	l.text("browser_navigate", map[string]any{"url": strings.Replace(site.other.URL, "localhost", "script.localhost", 1) + "/script?t=zebra-stripes"})
	if res := l.browse("browser_screenshot", map[string]any{}); len(res.Images) != 1 {
		t.Errorf("typed text only in a script: %s", res.Output)
	}

	l2 := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	v, err := l2.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	l2.text("browser_navigate", map[string]any{"url": site.url("/plain")})
	paneDo(t, v, map[string]any{"op": "hold", "on": true})
	paneDo(t, v, map[string]any{"op": "hold", "on": false})
	res = l2.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 || !strings.Contains(string(res.Output), "typed") {
		t.Errorf("a screenshot after a hold: %s", res.Output)
	}
}

// A page that changes its address without a new document doesn't make
// reads fail, and one that loads a new document still does.
func TestOnlyANewDocumentMakesAReadFail(t *testing.T) {
	// Not parallel: eight reads of a page that keeps pushing state each have the
	// driver's own 5s snapshot limit, which a loaded CI runner beside the other
	// browser tests overran.
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/push")})
	for i := 0; i < 8; i++ {
		if out := l.text("browser_read", map[string]any{}); !strings.Contains(out, "Pushing") {
			t.Fatalf("read %d of a page that pushes state: %s", i, out)
		}
	}
	l.text("browser_navigate", map[string]any{"url": site.url("/renav")})
	for i := 0; i < 60; i++ {
		if out := l.text("browser_read", map[string]any{}); strings.Contains(out, "changed while") {
			return
		}
	}
	t.Error("a page that keeps loading new documents never made a read fail")
}

// A page that loads a new document before a read of it can finish holds the read
// up until it times out: that is said as the page changing, not as a timeout.
func TestAReadThatAReloadingPageHoldsUpSaysThePageChanged(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/reload-fast")})
	for _, step := range []struct {
		tool string
		args map[string]any
	}{
		{"browser_read", map[string]any{}},
		{"browser_find", map[string]any{"text": "Loop"}},
	} {
		if out := l.text(step.tool, step.args); !strings.Contains(out, "The page changed while it was being read") || strings.Contains(out, "Timeout") {
			t.Errorf("%s: %s", step.tool, out)
		}
	}
}

// Text typed into a form and sent, by Enter, by clicking its button, or by a
// script's submit from a click on anything else, goes with the redirects after it, so
// the site those lead to gets no screenshot either.
func TestScreenshotsAreRefusedWhereATypedFormSends(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"Enter", "a click", "a script's submit"} {
		t.Run(how, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			path := "/type-then-send"
			if how == "a script's submit" {
				path = "/script-submit"
			}
			l.text("browser_navigate", map[string]any{"url": site.url(path)})
			read := l.text("browser_read", map[string]any{})
			field := ref(t, read, "textbox", "Name")
			var out string
			if how == "Enter" {
				out = l.text("browser_type", map[string]any{"ref": field, "text": "some words", "submit": true})
			} else {
				l.text("browser_type", map[string]any{"ref": field, "text": "some words"})
				out = l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Send")})
			}
			if !strings.Contains(out, "Now at "+site.other.URL+"/landing") {
				t.Fatalf("send: %s", out)
			}
			res := l.browse("browser_screenshot", map[string]any{})
			if len(res.Images) != 0 || !strings.Contains(string(res.Output), "typed") {
				t.Errorf("a screenshot where the form sent: %s", res.Output)
			}
		})
	}
}

// A page that moves itself on from a document typed into, with no click and no
// Enter (a code field that sends itself when full), carries what was typed: the site
// it lands on gets no screenshot.
func TestAPageThatSendsItselfAfterTypingGetsNoScreenshot(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/code-sends")})
	read := l.text("browser_read", map[string]any{})
	l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Name"), "text": "123456"})
	waitFor(t, "the page to send itself on", func() bool {
		return strings.Contains(l.text("browser_read", map[string]any{}), "from "+site.other.URL+":")
	})
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 || !strings.Contains(string(res.Output), "typed") {
		t.Errorf("a screenshot where the page sent what was typed: %s", res.Output)
	}
}

// omni's own navigation forgets what was typed only once it has replaced the
// document: one to the same page and a fragment leaves the typed form where it was,
// and a click that sends it still arms the window.
func TestANavigationThatKeepsTheTypedDocumentKeepsItTyped(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/type-then-send")})
	read := l.text("browser_read", map[string]any{})
	l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Name"), "text": "some words"})
	l.text("browser_navigate", map[string]any{"url": site.url("/type-then-send#x")})
	read = l.text("browser_read", map[string]any{})
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Send")}); !strings.Contains(out, "Now at "+site.other.URL+"/landing") {
		t.Fatalf("send: %s", out)
	}
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 || !strings.Contains(string(res.Output), "typed") {
		t.Errorf("a screenshot where the form sent: %s", res.Output)
	}
}

// omni's navigation that made no new document is forgotten when it returns: the
// page's own next document at that address, a form posting to itself, is the page's
// move, and the site it then goes on to gets no screenshot.
func TestANavigationThatMadeNoDocumentIsntTakenForTheNextOne(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/pself")})
	read := l.text("browser_read", map[string]any{})
	l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Name"), "text": "some words"})
	l.text("browser_navigate", map[string]any{"url": site.url("/pself#x")})
	read = l.text("browser_read", map[string]any{})
	l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Send")})
	waitFor(t, "the posted page to move on", func() bool {
		return strings.Contains(l.text("browser_read", map[string]any{}), "from "+site.other.URL+":")
	})
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 || !strings.Contains(string(res.Output), "typed") {
		t.Errorf("a screenshot where the typed form went: %s", res.Output)
	}
}

// omni's own navigation that the server redirects is still omni's: leaving a typed
// form that way carries nothing, and the site it lands on isn't marked typed.
func TestARedirectedNavigationIsStillOmnis(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/type-then-send")})
	read := l.text("browser_read", map[string]any{})
	l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Name"), "text": "some words"})
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/bounce")}); !strings.Contains(out, site.other.URL+"/landing") {
		t.Fatalf("navigate: %s", out)
	}
	if res := l.browse("browser_screenshot", map[string]any{}); len(res.Images) != 1 {
		t.Errorf("the site a redirect of omni's own navigation reached was marked typed: %s", res.Output)
	}
}

// Only a click on the document that was typed into sends what was typed: on a fresh
// copy of the form, nothing typed, the site the form leads to still gets a screenshot.
func TestAClickOnAnUntypedDocumentLeavesTheRedirectAlone(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/type-then-send")})
	read := l.text("browser_read", map[string]any{})
	l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Name"), "text": "some words"})
	l.text("browser_navigate", map[string]any{"url": site.url("/type-then-send")})
	read = l.text("browser_read", map[string]any{})
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Send")}); !strings.Contains(out, "Now at "+site.other.URL+"/landing") {
		t.Fatalf("send: %s", out)
	}
	if res := l.browse("browser_screenshot", map[string]any{}); len(res.Images) != 1 {
		t.Errorf("no screenshot where nothing typed was sent: %s", res.Output)
	}
}
