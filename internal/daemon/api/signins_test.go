package api

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// A site that keeps its sign-in in storage is listed, on a name under it as well as its
// own, beside the sites with cookies: by the kinds of storage, never what is stored.
func TestSignInsListSitesThatKeepStorage(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	f.cookies = `{"osKeys":true,"fixedKey":0,"cookies":[{"domain":".shop.example","expires":1900000000}],"storage":[` +
		`{"origin":"https://login.shop.example","kinds":["localStorage","indexedDB"]},` +
		`{"origin":"https://shop.example","kinds":["cacheStorage","localStorage"]},` +
		`{"origin":"https://app.notes.example.co.uk:8443","kinds":["indexedDB","made-up"]},` +
		`{"origin":"http://localhost:5173","kinds":["fileSystem"]},` +
		`{"origin":"chrome-extension://abc","kinds":["localStorage"]},` +
		`{"origin":"not an origin","kinds":["localStorage"]}]}`
	got := rpc[BrowserSignIns](t, c, "browser.signIns", BrowserRef{SessionID: s.ID})
	want := []BrowserSite{
		{Site: "example.co.uk", Storage: []string{"indexedDB"}},
		{Site: "localhost", Storage: []string{"fileSystem"}},
		{Site: "shop.example", Cookies: 1, Until: 1900000000, Storage: []string{"cacheStorage", "indexedDB", "localStorage"}},
	}
	if fmt.Sprint(got.Sites) != fmt.Sprint(want) || !got.OSKeyed {
		t.Fatalf("sign-ins: %+v", got)
	}
	if !strings.Contains(got.AtRest, "Chrome doesn't encrypt") {
		t.Errorf("the sentence doesn't say storage isn't encrypted: %q", got.AtRest)
	}
}

// A Linux browser whose cookies show Chrome fell back to its fixed key isn't called
// keyed, whatever it was launched with.
func TestSignInsSayWhenCookiesFellBackToTheFixedKey(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	f.cookies = `{"osKeys":false,"fixedKey":3,"cookies":[{"domain":".shop.example","expires":-1}]}`
	got := rpc[BrowserSignIns](t, c, "browser.signIns", BrowserRef{SessionID: s.ID})
	if got.OSKeyed || !strings.Contains(got.AtRest, "fixed key, not your keyring") || !strings.Contains(got.AtRest, "won't start again") {
		t.Fatalf("sign-ins: %+v", got)
	}
}

// Signing out says how many origins had storage cleared, and fails when the browser
// says some of the site's storage is left, as it does for cookies.
func TestSigningOutFailsWhenStorageIsLeft(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	f.signedOut = `{"site":"shop.example","removed":1,"left":0,"storage":3,"storageLeft":0}`
	out := rpc[BrowserSignOutResult](t, c, "browser.signOut", BrowserSignOutParams{SessionID: s.ID, Site: "shop.example"})
	if out.Removed != 1 || out.Storage != 3 {
		t.Fatalf("sign out: %+v", out)
	}
	// The tabs it closed are said, so the person knows where they went.
	f.signedOut = `{"site":"shop.example","removed":1,"left":0,"storage":3,"storageLeft":0,"tabsClosed":2}`
	if out := rpc[BrowserSignOutResult](t, c, "browser.signOut", BrowserSignOutParams{SessionID: s.ID, Site: "shop.example"}); out.TabsClosed != 2 {
		t.Fatalf("sign out: %+v", out)
	}
	f.signedOut = `{"site":"shop.example","removed":1,"left":0,"storage":3,"storageLeft":1}`
	e := refused(t, c, "browser.signOut", BrowserSignOutParams{SessionID: s.ID, Site: "shop.example"}, CodeBrowserRefused)
	if !strings.Contains(e.Message, "storage couldn't be removed") || !strings.Contains(e.Message, "Clear the project's browser") {
		t.Fatalf("refused with %q", e.Message)
	}
}

// A sign-out that doesn't finish, or leaves the browser's cached pages, says plainly
// which site may still be there, and never reports success: not the transport's error,
// and cookies or storage left come first, as the cache's sentence says they went.
func TestASignOutThatDidntFinishNamesTheSite(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	signOut := BrowserSignOutParams{SessionID: s.ID, Site: "shop.example"}

	f.failStep = fmt.Errorf("%w: %w", firstparty.ErrNoAnswer, fmt.Errorf(`Post "http://omni.invalid/mcp": %w`, context.DeadlineExceeded))
	e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused)
	if !strings.Contains(e.Message, "Signing out of shop.example didn't finish") || !strings.Contains(e.Message, "shop.example may still be signed in") ||
		strings.Contains(e.Message, "omni.invalid") || strings.Contains(e.Message, "deadline") {
		t.Fatalf("refused with %q", e.Message)
	}
	f.failStep = nil

	f.signedOut = `not json`
	if e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused); !strings.Contains(e.Message, "shop.example may still be signed in") {
		t.Fatalf("refused with %q", e.Message)
	}

	f.signedOut = `{"site":"shop.example","removed":2,"left":0,"storage":1,"storageLeft":0,"cacheLeft":true}`
	e = refused(t, c, "browser.signOut", signOut, CodeBrowserRefused)
	if !strings.Contains(e.Message, "shop.example's cookies and storage were removed, but copies of pages") || !strings.Contains(e.Message, "Clear the project's browser") {
		t.Fatalf("refused with %q", e.Message)
	}
	// A tab still on the site is never success, and is named before the cache.
	f.signedOut = `{"site":"shop.example","removed":2,"left":0,"storage":1,"storageLeft":0,"tabsLeft":1,"cacheLeft":true}`
	if e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused); !strings.Contains(e.Message, "a tab still open on shop.example") {
		t.Fatalf("a tab left, refused with %q", e.Message)
	}
	// A tab that came onto the site while signing out may have signed it in again,
	// whatever the counts say: the person is told to sign out again.
	f.signedOut = `{"site":"shop.example","removed":2,"left":0,"storage":1,"storageLeft":0,"lateTabs":1}`
	if e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused); !strings.Contains(e.Message, "A tab opened on shop.example while signing out") || !strings.Contains(e.Message, "sign out of shop.example again") {
		t.Fatalf("a late tab, refused with %q", e.Message)
	}
	f.signedOut = `{"site":"shop.example","removed":2,"left":0,"storage":1,"storageLeft":0,"tabsLeft":1}`
	if e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused); !strings.Contains(e.Message, "sign out of shop.example again") {
		t.Fatalf("a tab left doesn't say to sign out again: %q", e.Message)
	}
	f.signedOut = `{"site":"shop.example","removed":2,"left":1,"storage":1,"storageLeft":0,"cacheLeft":true}`
	if e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused); !strings.Contains(e.Message, "cookies couldn't be removed") {
		t.Fatalf("cookies left, refused with %q", e.Message)
	}
	f.signedOut = `{"site":"shop.example","removed":2,"left":0,"storage":1,"storageLeft":1,"cacheLeft":true}`
	if e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused); !strings.Contains(e.Message, "storage couldn't be removed") {
		t.Fatalf("storage left, refused with %q", e.Message)
	}
	// A sign-out that stopped part way, or an answer that isn't about the site, is
	// never success.
	f.signedOut = `{"site":"shop.example","unfinished":true}`
	if e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused); !strings.Contains(e.Message, "Signing out of shop.example stopped part way") {
		t.Fatalf("unfinished, refused with %q", e.Message)
	}
	for _, answer := range []string{`{}`, `null`, `{"site":"other.example","removed":1,"left":0}`} {
		f.signedOut = answer
		if e := refused(t, c, "browser.signOut", signOut, CodeBrowserRefused); !strings.Contains(e.Message, "may still be signed in") {
			t.Fatalf("%s: refused with %q", answer, e.Message)
		}
	}
	// A count that couldn't be read is never success.
	f.signedOut = `{"site":"shop.example","removed":0,"left":-1,"storage":0,"storageLeft":0}`
	refused(t, c, "browser.signOut", signOut, CodeBrowserRefused)
}

// Any step of the pane that the browser doesn't answer says so in plain words, not the
// transport's: the address the daemon made up to reach it, or a deadline.
func TestAStepTheBrowserDoesntAnswerIsSaidPlainly(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	f.failStep = fmt.Errorf("%w: %w", firstparty.ErrNoAnswer, fmt.Errorf(`Post "http://omni.invalid/mcp": %w`, context.DeadlineExceeded))
	e := refused(t, c, "browser.signIns", BrowserRef{SessionID: s.ID}, CodeBrowserRefused)
	if !strings.Contains(e.Message, "The browser didn't answer") || strings.Contains(e.Message, "omni.invalid") || strings.Contains(e.Message, "deadline") {
		t.Fatalf("refused with %q", e.Message)
	}
}

// On a Mac the sentence names the Keychain item omni's own Chrome for Testing made,
// and says so as that browser ages; Linux keeps its sentence.
func TestTheAtRestSentenceNamesTheKeyAndTheAge(t *testing.T) {
	got := atRestSentence(true, true, 0, 1)
	if runtime.GOOS != "darwin" {
		if got != "Its cookies are encrypted with a key kept in your keyring (Secret Service). What sites keep in storage, such as localStorage, Chrome doesn't encrypt." {
			t.Fatalf("%q", got)
		}
		if atRestSentence(true, true, 0, 200) != got {
			t.Fatal("the age changed the sentence off a Mac")
		}
		return
	}
	const mac = `Its cookies are encrypted with a key kept in your macOS login Keychain, under the item "Chromium Safe Storage" that ` +
		`omni's own Chrome for Testing made. It isn't your Chrome's key. A Chromium you run yourself would use the same item. ` +
		`What sites keep in storage, such as localStorage, Chrome doesn't encrypt.`
	if got != mac {
		t.Fatalf("%q", got)
	}
	if got := atRestSentence(true, false, 0, 1); got != mac+" omni doesn't keep sign-ins yet, so they go when the browser next starts, and nobody can sign in to it." {
		t.Errorf("not kept: %q", got)
	}
	if got := atRestSentence(true, true, 0, 45); got != mac+" omni's Chrome for Testing is 45 days old and doesn't update itself; a newer omni carries security fixes." {
		t.Errorf("old: %q", got)
	}
	got = atRestSentence(true, false, 0, 90)
	if strings.Contains(got, "doesn't keep sign-ins yet") || !strings.HasSuffix(got, " omni's Chrome for Testing is 90 days old and doesn't update itself, "+
		"so omni no longer keeps sign-ins in it: they go when the browser next starts. A newer omni carries security fixes.") {
		t.Errorf("too old: %q", got)
	}
}

// On a Mac a keyed browser's answer names the Keychain item and says how old omni's
// Chrome for Testing is; a practice browser, and Linux, say neither.
func TestSignInsNameTheOwnBrowserOnlyWhereItIsUsed(t *testing.T) {
	for _, c := range []struct {
		days       int
		warn, stop bool
	}{{0, false, false}, {29, false, false}, {30, true, false}, {89, true, false}, {90, true, true}} {
		item, age := ownBrowser("darwin", true, c.days)
		if item != "Chromium Safe Storage" || age == nil || *age != (BrowserAge{Days: c.days, Warn: c.warn, Stop: c.stop}) {
			t.Errorf("%d days: %q %+v", c.days, item, age)
		}
	}
	if item, age := ownBrowser("darwin", false, 100); item != "" || age != nil {
		t.Errorf("practice: %q %+v", item, age)
	}
	if item, age := ownBrowser("linux", true, 100); item != "" || age != nil {
		t.Errorf("linux: %q %+v", item, age)
	}

	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	f.cookies = `{"osKeys":true,"fixedKey":0,"cookies":[]}`
	got := rpc[BrowserSignIns](t, c, "browser.signIns", BrowserRef{SessionID: s.ID})
	mac := runtime.GOOS == "darwin"
	if (got.KeychainItem != "") != mac || (got.BrowserAge != nil) != mac || got.OtherKey {
		t.Errorf("keyed: %+v", got)
	}
}

// A browser that won't start because of whose key its cookies are under answers with
// that said, rather than failing. Any other launch refusal still fails.
func TestSignInsSayWhenTheBrowserIsUnderAnotherKey(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	// The launcher puts the server's name in front, which isn't shown.
	f.failStep = fmt.Errorf("omni.browser: %w", driver.KeyRefusal("Under another key. Clear the project's browser."))
	got := rpc[BrowserSignIns](t, c, "browser.signIns", BrowserRef{SessionID: s.ID})
	if !got.OtherKey || got.OSKeyed || got.Sites == nil || len(got.Sites) != 0 || got.AtRest != "Under another key. Clear the project's browser." {
		t.Fatalf("sign-ins: %+v", got)
	}
	if (got.KeychainItem != "") != (runtime.GOOS == "darwin") {
		t.Errorf("item: %q", got.KeychainItem)
	}
	f.failStep = driver.ErrNoCfT
	refused(t, c, "browser.signIns", BrowserRef{SessionID: s.ID}, CodeChromeNotInstalled)
}
