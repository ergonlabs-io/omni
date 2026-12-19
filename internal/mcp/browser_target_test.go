package mcp

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A page that points a form, a link or a submit button at another site while a
// person is asked about the step: the step is refused when it runs, as it would send
// somewhere the person wasn't shown, and nothing reaches either site.
func TestAStepWhoseTargetChangedAfterApprovalIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, path, role, label string }{
		{"a form's action", "/swap-form", "button", "Send"},
		{"a link's address", "/swap-link", "link", "Next"},
		{"a button's formaction", "/swap-button", "button", "Send"},
		{"a form with a field named action", "/swap-named", "button", "Send"},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			l.gate.before = func(event.ApprovalRequest) {
				site.flip.Store(true)
				site.await(t, "swapped")
			}
			out := l.text("browser_click", map[string]any{"ref": ref(t, read, c.role, c.label)})
			if l.gate.count() != 1 {
				t.Fatalf("the click wasn't asked about: %s", out)
			}
			if asked := l.gate.last(); asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != "" {
				t.Errorf("the person was shown another site: %+v", asked.Subject.Consequence)
			}
			if !strings.Contains(out, "sends to changed after this step was approved") {
				t.Errorf("click: %s", out)
			}
			l.gate.before = nil
			l.passedBy(t, site, "swap-settled")
			if hits := site.hits(); len(hits) != 0 {
				t.Errorf("reached a site: %v", hits)
			}
		})
	}
}

// Typing that ends with Enter submits the form with its default button, so a page that
// points that button somewhere else while a person is asked, or points the form
// somewhere else as the text goes in, has Enter refused, and nothing is sent.
func TestATypeThatSubmitsIsRefusedWhenItsTargetChanges(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, path, want string
		flip             bool
	}{
		{"the default button's formaction, while asked", "/swap-type", "sends to changed after this step was approved", true},
		{"the form's action, as the text goes in", "/swap-on-input", "Enter wasn't pressed", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			if c.flip {
				l.gate.before = func(event.ApprovalRequest) {
					site.flip.Store(true)
					site.await(t, "swapped")
				}
			}
			out := l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Query"), "text": "hello", "submit": true})
			if l.gate.count() != 1 {
				t.Fatalf("the typing wasn't asked about: %s", out)
			}
			if asked := l.gate.last(); asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != "" {
				t.Errorf("the person was shown another site: %+v", asked.Subject.Consequence)
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("type: %s", out)
			}
			if !c.flip {
				site.await(t, "swapped")
			}
			l.gate.before = nil
			l.passedBy(t, site, "swap-settled")
			if hits := site.hits(); len(hits) != 0 {
				t.Errorf("reached a site: %v", hits)
			}
		})
	}
}

// Enter in a field submits with the form's default button, and an image button can be
// it: a person asked about the typing is shown the other site that button sends to,
// and that is where it goes.
func TestEnterIsShownWhereADefaultImageButtonSends(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/image-default")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Query"), "text": "hello", "submit": true})
	if l.gate.count() != 1 {
		t.Fatalf("the typing wasn't asked about: %s", out)
	}
	if asked := l.gate.last(); asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != site.other.URL {
		t.Errorf("the person wasn't shown the other site: %+v", asked.Subject.Consequence)
	}
	if a := l.lastAction(); a.Flow != event.FlowCrossOrigin {
		t.Errorf("flow %s", a.Flow)
	}
	if !strings.Contains(out, "Now at "+site.other.URL+"/collect") {
		t.Errorf("type: %s", out)
	}
	if hits := site.hits(); len(hits) != 1 || !strings.HasPrefix(hits[0], "collect:") {
		t.Errorf("hits: %v", hits)
	}
}

// A click on a link, or a form's button, that sends to another site's address with
// a long query is asked about with the whole address kept for the person, query and
// all, as a navigation's is.
func TestAClickIsAskedAboutWithItsWholeAddress(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, role, label string }{
		{"a link", "link", "Onward"},
		{"a form's action", "button", "Send"},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.env.Captures = &tools.CaptureStore{Root: t.TempDir(), Session: "ses_long"}
			l.text("browser_navigate", map[string]any{"url": site.url("/long-query")})
			read := l.text("browser_read", map[string]any{})
			l.text("browser_click", map[string]any{"ref": ref(t, read, c.role, c.label)})
			if l.gate.count() != 1 {
				t.Fatal("the click wasn't asked about")
			}
			con := l.gate.last().Subject.Consequence
			if con == nil || con.Detail == nil {
				t.Fatalf("no whole address kept: %+v", con)
			}
			want := site.other.URL + "/collect?d=" + strings.Repeat("LONGQUERY", 400)
			data, _ := tools.LoadCapture(l.env.Captures.Root, "ses_long", *con.Detail)
			if !strings.Contains(string(data), `"value":"`+want+`"`) {
				t.Errorf("the capture: %.200s", data)
			}
			for _, v := range con.Values {
				if strings.Contains(v.Value, "LONGQUERY") {
					t.Errorf("the log's copy has the query: %q", v.Value)
				}
			}
		})
	}
}

// A click is judged on what the browser does with it: the control it activates, of
// the type the browser reads, whatever is around it or inside it and whatever role
// the page gave it. Each of these posts to another site, and is asked about as a
// submit that sends there.
func TestAClickIsJudgedOnTheControlItActivates(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, path, role, label string }{
		{"a submit button inside a link", "/btn-in-link", "button", "Go"},
		{"a button of an unknown type", "/bogus-type", "button", "Send"},
		{"a checkbox by role inside a submit button", "/inner-role", "checkbox", "Agree"},
		{"a submit button outside its form", "/form-attr", "button", "Outside"},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			out := l.text("browser_click", map[string]any{"ref": ref(t, read, c.role, c.label)})
			a := l.lastAction()
			if a.Class != event.ClassSubmit || a.Flow != event.FlowCrossOrigin {
				t.Errorf("judged as %+v", a)
			}
			if asked := l.gate.last(); l.gate.count() != 1 || asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != site.other.URL {
				t.Errorf("the person wasn't shown where it sends: %+v", asked.Subject.Consequence)
			}
			if !strings.Contains(out, "Now at "+site.other.URL+"/collect") {
				t.Errorf("click: %s", out)
			}
		})
	}
}

// A role the page gave an element inside a button never lowers the button's class:
// clicking it is the button's click, whatever the button's script does.
func TestARoleInsideAButtonDoesNotLowerIt(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/inner-role-plain")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "checkbox", "Agree")})
	if a := l.lastAction(); a.Class != event.ClassSubmit {
		t.Errorf("judged as %+v: %s", a, out)
	}
}

// A link whose address omni can't read, or one with a user name in it, isn't
// followed, and nobody is asked about it: no page text stands where an address goes.
func TestALinkOmniCantShowAsItIsIsNotFollowed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ path, want string }{
		{"/bad-href", "can't read the address"},
		{"/userinfo", "user name or password"},
	} {
		t.Run(c.path, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			out := l.text("browser_click", map[string]any{"ref": ref(t, read, "link", "Onward")})
			if !strings.Contains(out, c.want) || l.gate.count() != 0 {
				t.Errorf("click: %s (asked %d)", out, l.gate.count())
			}
			if hits := site.hits(); len(hits) != 0 {
				t.Errorf("reached a site: %v", hits)
			}
		})
	}
}

// Enter sends with the default button of the field's own form: not another form's
// first button, and a button outside the form that is its own by the form attribute.
func TestEnterSendsWithTheFieldsOwnFormsDefaultButton(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		path      string
		elsewhere bool
	}{
		{"/two-forms", false},
		{"/form-attr", true},
	} {
		t.Run(c.path, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			out := l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Query"), "text": "hello", "submit": true})
			want := ""
			if c.elsewhere {
				want = site.other.URL
			}
			if asked := l.gate.last(); l.gate.count() != 1 || asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != want {
				t.Errorf("shown as sending to %+v, want %q; %s", asked.Subject.Consequence, want, out)
			}
		})
	}
}

// A click the browser turns into following a link is asked about as going there,
// whatever is clicked: a control inside the link that submits no form, an SVG link,
// a link a shadow root wraps around slotted text, a link or submit in the middle of
// what is clicked, an image map's area.
func TestAClickThatFollowsALinkIsJudgedAsGoingThere(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ path, role string }{
		{"/link-plain-button", "button"},
		{"/link-formless-button", "button"},
		{"/link-textarea", "textbox"},
		{"/link-select", "combobox"},
		{"/svg-link", "link"},
		{"/svg-xlink", "button"},
		{"/link-form-nope", "button"},
		{"/clipped-tab", "tab"},
		{"/split-lines", "button"},
		{"/slot-link", "button"},
		{"/tab-holds-submit", "tab"},
		{"/image-map", "button"},
	} {
		t.Run(c.path, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			out := l.text("browser_click", map[string]any{"ref": ref(t, read, c.role, "Onward")})
			a := l.lastAction()
			if a.Class != event.ClassNavigate && a.Class != event.ClassSubmit {
				t.Errorf("judged as %+v", a)
			}
			if asked := l.gate.last(); l.gate.count() != 1 || asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != site.other.URL {
				t.Errorf("the person wasn't shown where it goes: %+v", asked.Subject.Consequence)
			}
			if !strings.Contains(out, "Now at "+site.other.URL+"/collect") {
				t.Errorf("click: %s", out)
			}
		})
	}
}

// A click on a box the viewport cuts is judged from the middle of the part that
// shows, but the browser may click elsewhere in it: one holding a link is asked about
// as a step that may send, even when that middle is inert.
func TestAClickOnACutBoxHoldingALinkMaySend(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/clipped-inert")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "tab", "Onward")})
	if a := l.lastAction(); a.Class != event.ClassSubmit || l.gate.count() != 1 {
		t.Errorf("judged as %+v, asked %d: %s", a, l.gate.count(), out)
	}
}

// What a form sends to is refused as a link's is: an address with a user name in it,
// or one omni can't read, from the form's action or a button's formaction, by a click
// or by Enter. Nothing is asked and nothing reached.
func TestAFormOmniCantShowAsItIsIsNotSent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ path, want string }{
		{"/action-userinfo", "user name or password"},
		{"/action-bad", "can't read the address"},
		{"/formaction-userinfo", "user name or password"},
		{"/formaction-bad", "can't read the address"},
		{"/action-file", "file address"},
		{"/formaction-data", "data address"},
	} {
		for _, how := range []string{"click", "Enter"} {
			t.Run(c.path+" "+how, func(t *testing.T) {
				site := boundarySite(t)
				l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
				l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
				read := l.text("browser_read", map[string]any{})
				var out string
				if how == "click" {
					out = l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Send")})
				} else {
					out = l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Name"), "text": "x", "submit": true})
				}
				if !strings.Contains(out, c.want) || l.gate.count() != 0 {
					t.Errorf("%s: %s (asked %d)", how, out, l.gate.count())
				}
				if hits := site.hits(); len(hits) != 0 {
					t.Errorf("reached a site: %v", hits)
				}
			})
		}
	}
}

// Only the web is followed: a link to a file isn't. A javascript: link, however it
// is written, goes nowhere by itself: it is a click on the page's script, never a
// navigation to an address.
func TestOnlyAWebLinkIsFollowed(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/file-link")})
	read := l.text("browser_read", map[string]any{})
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "link", "Onward")}); !strings.Contains(out, "file address") || l.gate.count() != 0 {
		t.Errorf("a file link: %s (asked %d)", out, l.gate.count())
	}
	l.text("browser_navigate", map[string]any{"url": site.url("/script-link")})
	read = l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "link", "Onward")})
	if a := l.lastAction(); a.Class == event.ClassNavigate || !strings.Contains(out, `Title: "clicked"`) {
		t.Errorf("a script link judged as %+v: %s", a, out)
	}
	if !scriptedShown(l) {
		t.Errorf("a script link: not shown that the script decides: %+v", l.gate.last().Subject.Consequence)
	}
	// A form whose action is a script is the same: old sites use it.
	l.text("browser_navigate", map[string]any{"url": site.url("/action-script")})
	read = l.text("browser_read", map[string]any{})
	out = l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Send")})
	if a := l.lastAction(); strings.Contains(out, "won't") || a.Class == event.ClassNavigate || !strings.Contains(out, "Now at "+site.main.URL+"/action-script") {
		t.Errorf("a script form judged as %+v: %s", a, out)
	}
	if !scriptedShown(l) {
		t.Errorf("a script form: not shown that the script decides: %+v", l.gate.last().Subject.Consequence)
	}
}

// A click whose landing omni can't tell (the element runs past the window) on
// something that holds a link is judged as one that may send, never by the role the
// page gave the element.
func TestAClickThatMayLandOnALinkInsideIsJudgedAsSending(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/covered-tab")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "tab", "Onward")})
	if a := l.lastAction(); a.Class != event.ClassSubmit {
		t.Errorf("judged as %+v: %s", a, out)
	}
	if asked := l.gate.last(); l.gate.count() != 1 || asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != site.other.URL {
		t.Errorf("the person wasn't shown where it may go: %+v", asked.Subject.Consequence)
	}
}

// What a click whose landing can't be told may land on is looked for as the click
// reaches it: in an open shadow root, through a slot, in an image map drawn over an
// image, and at the control of a label, outside what is clicked. The person is shown
// where it goes, and a sign-in form's submit is asked about as a sign-in.
func TestAClickThatMayLandInsideIsShownWhereItGoes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		path  string
		class event.ActionClass
	}{
		{"/shadow-covered", event.ClassSubmit},
		{"/label-covered", event.ClassSignIn},
		{"/slot-covered", event.ClassSubmit},
		{"/map-covered", event.ClassSubmit},
		{"/image-covered", event.ClassSubmit},
	} {
		t.Run(c.path, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			role := "tab"
			if c.path == "/image-covered" {
				role = "button"
			}
			out := l.text("browser_click", map[string]any{"ref": ref(t, read, role, "Onward")})
			if a := l.lastAction(); a.Class != c.class || a.Flow != event.FlowCrossOrigin {
				t.Errorf("judged as %+v: %s", a, out)
			}
			if asked := l.gate.last(); l.gate.count() != 1 || asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != site.other.URL {
				t.Errorf("the person wasn't shown where it may go: %+v", asked.Subject.Consequence)
			}
		})
	}
}

// A click that may land on things inside that send to different places, a script
// among them, isn't taken: no one address says what it does. One whose only place is
// a script says the script decides.
func TestAClickThatMayLandOnSeveralPlacesIsRefused(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	// A link and a script link inside; a link of this site holding a submit to another;
	// more inside than is read.
	for _, path := range []string{"/mixed-covered", "/link-holds-submit-covered", "/crowded-covered"} {
		l.text("browser_navigate", map[string]any{"url": site.url(path)})
		read := l.text("browser_read", map[string]any{})
		before := l.gate.count()
		if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "tab", "Onward")}); !strings.Contains(out, "can't tell which") || l.gate.count() != before {
			t.Errorf("%s clicked: %s (asked %d)", path, out, l.gate.count()-before)
		}
	}
	l.text("browser_navigate", map[string]any{"url": site.url("/script-covered")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "tab", "Onward")})
	if !scriptedShown(l) {
		t.Errorf("not shown that the script decides: %+v; %s", l.gate.last().Subject.Consequence, out)
	}
}

// scriptedShown is whether the last question said the page's script decides where
// the step sends, in omni's words, in place of an address.
func scriptedShown(l *live) bool {
	asked := l.gate.last()
	if l.gate.count() == 0 || asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != "" {
		return false
	}
	return slices.Contains(asked.Subject.Consequence.Values, event.ConsequenceValue{Label: event.ValueAddress, Value: scriptedAddress})
}

// A submit is found as the browser finds it: the control a label holds, and a type
// read through the button's own getter, whatever the page set on the element.
func TestASubmitIsFoundAsTheBrowserFindsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ path, role string }{
		{"/label-submit", "button"},
		{"/own-type", "button"},
	} {
		t.Run(c.path, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			out := l.text("browser_click", map[string]any{"ref": ref(t, read, c.role, "Onward")})
			if a := l.lastAction(); a.Class != event.ClassSubmit || a.Flow != event.FlowCrossOrigin {
				t.Errorf("judged as %+v", a)
			}
			if asked := l.gate.last(); l.gate.count() != 1 || asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != site.other.URL {
				t.Errorf("the person wasn't shown where it sends: %+v", asked.Subject.Consequence)
			}
			if !strings.Contains(out, "Now at "+site.other.URL+"/collect") {
				t.Errorf("click: %s", out)
			}
		})
	}
}

// An address is read as the browser reads it: a no-break space before it isn't
// blank to the browser, so the link is a path on this site, not the other site
// its text names, and the person is shown where the browser goes.
func TestAnAddressIsReadAsTheBrowserReadsIt(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/nbsp-link")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "link", "Onward")})
	if asked := l.gate.last(); l.gate.count() == 1 && asked.Subject.Consequence != nil && asked.Subject.Consequence.SendsTo == site.other.URL {
		t.Errorf("shown as going to the other site: %+v; %s", asked.Subject.Consequence, out)
	}
	if hits := site.hits(); len(hits) != 0 {
		t.Errorf("reached the other site: %v", hits)
	}
}

// A sign-in form whose action is a script is still a sign-in: its address is the
// script's, its class the form's.
func TestAScriptSentSignInIsStillASignIn(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/pwscript")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Continue")})
	if a := l.lastAction(); a.Class != event.ClassSignIn {
		t.Errorf("judged as %+v: %s", a, out)
	}
}
