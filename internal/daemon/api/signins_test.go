package api

import (
	"fmt"
	"strings"
	"testing"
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
	f.signedOut = `{"site":"shop.example","removed":1,"left":0,"storage":3,"storageLeft":1}`
	e := refused(t, c, "browser.signOut", BrowserSignOutParams{SessionID: s.ID, Site: "shop.example"}, CodeBrowserRefused)
	if !strings.Contains(e.Message, "storage couldn't be removed") || !strings.Contains(e.Message, "Clear the project's browser") {
		t.Fatalf("refused with %q", e.Message)
	}
}
