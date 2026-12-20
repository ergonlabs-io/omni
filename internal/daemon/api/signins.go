package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// A project's browser keeps what its sites set, sign-ins included, in its profile,
// from the signed-in level up; below it, the profile is emptied each time the
// browser starts, and what it holds lasts only while it runs. A person can see which
// sites it holds something for, and take one away, without clearing the whole profile.
// A site counts when it has cookies or keeps storage (localStorage, IndexedDB, Cache
// Storage, the File System API), where many sites keep their sign-in. Only sites and
// the kinds of storage are shown: never a cookie's name or value, nor what is stored,
// which are the sign-in itself.

// BrowserSignIns is what a project's browser holds, site by site.
type BrowserSignIns struct {
	Sites []BrowserSite `json:"sites"`
	// OSKeyed says the profile's cookies are encrypted with a key the OS keeps, the
	// macOS Keychain or a Secret Service keyring, rather than Chromium's fixed one.
	// Storage other than cookies is never encrypted by Chrome, whatever this says.
	OSKeyed bool `json:"osKeyed"`
	// AtRest is how they are kept on disk, in a sentence to show.
	AtRest string `json:"atRest"`
	// KeychainItem is the macOS login Keychain item omni's own Chrome for Testing keys
	// the cookies with. It is empty on other systems, and for a browser whose cookies
	// aren't under that item, such as one for practice sites.
	KeychainItem string `json:"keychainItem,omitempty"`
	// BrowserAge is how old omni's Chrome for Testing is. It is there only where that
	// is the project's browser: on macOS, for one that keys its cookies with the OS.
	BrowserAge *BrowserAge `json:"browserAge,omitempty"`
	// OtherKey says the browser won't start because its cookies are, or would be, under
	// a key that isn't omni's own: the profile's record names another one or none, or
	// the Keychain item is one omni didn't make. Sites is then empty, as nothing was
	// opened to list, and AtRest says why and what to do.
	OtherKey bool `json:"otherKey,omitempty"`
}

// BrowserAge is how long ago the pinned Chrome for Testing was published. It doesn't
// update itself: a newer omni carries a newer one.
type BrowserAge struct {
	Days int `json:"days"`
	// Warn says it is old enough to tell the person.
	Warn bool `json:"warn"`
	// Stop says it is too old to keep sign-ins in, so they go when the browser next
	// starts.
	Stop bool `json:"stop"`
}

// BrowserSite is one site the browser holds cookies or storage for: a registrable
// domain, such as example.co.uk, or localhost or an address.
type BrowserSite struct {
	Site    string `json:"site"`
	Cookies int    `json:"cookies"`
	// Storage is the kinds of storage the site's origins keep, sorted: localStorage,
	// indexedDB, cacheStorage, fileSystem. None is left out.
	Storage []string `json:"storage,omitempty"`
	// Until is when the last of them expires, in Unix seconds, or 0 when they all end
	// with the browser.
	Until int64 `json:"until"`
}

type BrowserSignOutParams struct {
	SessionID event.SessionID `json:"sessionId,omitempty"`
	ProjectID event.ProjectID `json:"projectId,omitempty"`
	Site      string          `json:"site"`
}

type BrowserSignOutResult struct {
	Site    string `json:"site"`
	Removed int    `json:"removed"`
	// Storage is how many of the site's origins had storage that was cleared.
	Storage int `json:"storage"`
	// TabsClosed is how many tabs sign-out closed because they had the site open, in
	// a frame or in their history, so the person knows where they went.
	TabsClosed int `json:"tabsClosed,omitempty"`
}

// siteName is a site as a person names one, before it's checked against the public
// suffix list.
var siteName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// siteOf is the site a cookie's domain belongs to: its registrable domain, or the
// host itself for localhost, an address, or a name with no public suffix.
func siteOf(domain string) string {
	host := strings.ToLower(strings.TrimPrefix(domain, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "localhost"
	}
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return host
	}
	if site, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return site
	}
	return host
}

// checkSite is a site a person asked to sign out of, as the browser takes it, or an
// error that says why not. A public suffix on its own, such as co.uk, isn't one.
func checkSite(raw string) (string, error) {
	site := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if site == "" || len(site) > 253 {
		return "", invalidParams("site is required")
	}
	if _, err := netip.ParseAddr(site); err == nil {
		return site, nil
	}
	if !siteName.MatchString(site) {
		return "", invalidParams("%q isn't a site: name one such as example.com", raw)
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(site); err != nil && site != "localhost" {
		return "", invalidParams("%q isn't a site on its own: name one such as example.com", raw)
	}
	if site != siteOf(site) {
		return "", invalidParams("%q isn't a site on its own: name the site, such as %s", raw, siteOf(site))
	}
	return site, nil
}

// atRestSentence says how a profile's cookies are kept on disk, on this computer, and
// for how long: kept says they outlive the browser, which they do only from the
// signed-in level up. On macOS, age is how many days old omni's Chrome for Testing is
// (driver.CfTAge); elsewhere it is ignored.
func atRestSentence(osKeyed, kept bool, fixedKey, age int) string {
	if !osKeyed && !kept && fixedKey == 0 {
		// Practice sites, or real websites below the signed-in level: on macOS that
		// browser asks for no key the Mac holds (internal/daemon/browserkey.go).
		return "This browser keeps no sign-ins: its profile is emptied each time it starts, and nobody can sign in to it. " +
			"Until then its cookies are kept under Chromium's fixed key, which anything that can read the profile can undo."
	}
	if fixedKey > 0 {
		return "Some of this browser's cookies are kept under Chromium's fixed key, not your keyring, which anything that can read " +
			"the profile can undo. It won't start again until you clear the project's browser."
	}
	if !osKeyed {
		return "This browser is for practice sites on this computer, so its cookies are kept under Chromium's fixed key, " +
			"which anything that can read the profile can undo. It never holds a real sign-in."
	}
	mac := runtime.GOOS == "darwin"
	how := "Its cookies are encrypted with a key kept in your keyring (Secret Service)."
	if mac {
		how = fmt.Sprintf("Its cookies are encrypted with a key kept in your macOS login Keychain, under the item %q that omni's own "+
			"Chrome for Testing made. It isn't your Chrome's key. A Chromium you run yourself would use the same item.", driver.KeychainItem)
	}
	how += " What sites keep in storage, such as localStorage, Chrome doesn't encrypt."
	stopped := mac && age >= driver.CfTStopDays
	if !kept && !stopped {
		how += " omni doesn't keep sign-ins yet, so they go when the browser next starts, and nobody can sign in to it."
	}
	if mac {
		if old := driver.CfTAgeSentence(age); old != "" {
			how += " " + old
		}
	}
	return how
}

// ownBrowser is what a sign-ins answer says of omni's own Chrome for Testing, which is
// the browser on a Mac (goos) wherever cookies are under an OS key: its Keychain item,
// and its age in days.
func ownBrowser(goos string, keyed bool, days int) (string, *BrowserAge) {
	if goos != "darwin" || !keyed {
		return "", nil
	}
	return driver.KeychainItem, &BrowserAge{Days: days, Warn: days >= driver.CfTWarnDays, Stop: days >= driver.CfTStopDays}
}

// browserSignIns lists the sites a project's browser holds cookies or storage for. It
// starts the browser if it isn't running, as the cookies are in the profile it opens.
func (c *call) browserSignIns(p BrowserRef) (BrowserSignIns, error) {
	_, v, err := c.view(p)
	if err != nil {
		return BrowserSignIns{}, err
	}
	defer v.Close()
	kept := v.SignIns() == nil
	age := driver.CfTAge(time.Now())
	raw, err := v.Do(c.ctx, map[string]any{"op": "signins"})
	var other driver.KeyRefusal
	if errors.As(err, &other) {
		// An answer, not a refusal, so a client can offer to clear the browser.
		out := BrowserSignIns{Sites: []BrowserSite{}, AtRest: other.Error(), OtherKey: true}
		out.KeychainItem, out.BrowserAge = ownBrowser(runtime.GOOS, true, age)
		return out, nil
	}
	if err != nil {
		return BrowserSignIns{}, refusedStep(err)
	}
	var got struct {
		Cookies []struct {
			Domain  string  `json:"domain"`
			Expires float64 `json:"expires"`
		} `json:"cookies"`
		Storage []struct {
			Origin string   `json:"origin"`
			Kinds  []string `json:"kinds"`
		} `json:"storage"`
		OSKeys   bool `json:"osKeys"`
		FixedKey int  `json:"fixedKey"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return BrowserSignIns{}, fmt.Errorf("the browser's sign-ins couldn't be read: %w", err)
	}
	by := map[string]*BrowserSite{}
	siteFor := func(host string) *BrowserSite {
		site := siteOf(host)
		if site == "" {
			return nil
		}
		s := by[site]
		if s == nil {
			s = &BrowserSite{Site: site}
			by[site] = s
		}
		return s
	}
	for _, ck := range got.Cookies {
		s := siteFor(ck.Domain)
		if s == nil {
			continue
		}
		s.Cookies++
		if until := int64(ck.Expires); until > s.Until {
			s.Until = until
		}
	}
	for _, st := range got.Storage {
		u, err := url.Parse(st.Origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			continue
		}
		s := siteFor(u.Hostname())
		if s == nil {
			continue
		}
		for _, k := range st.Kinds {
			if storageKinds[k] && !slices.Contains(s.Storage, k) {
				s.Storage = append(s.Storage, k)
			}
		}
	}
	osKeyed := got.OSKeys && got.FixedKey == 0
	out := BrowserSignIns{Sites: []BrowserSite{}, OSKeyed: osKeyed, AtRest: atRestSentence(osKeyed, kept, got.FixedKey, age)}
	out.KeychainItem, out.BrowserAge = ownBrowser(runtime.GOOS, osKeyed, age)
	for _, s := range by {
		slices.Sort(s.Storage)
		out.Sites = append(out.Sites, *s)
	}
	slices.SortFunc(out.Sites, func(a, b BrowserSite) int { return strings.Compare(a.Site, b.Site) })
	return out, nil
}

// storageKinds are the kinds of storage the browser names, and the only ones listed.
var storageKinds = map[string]bool{"localStorage": true, "indexedDB": true, "cacheStorage": true, "fileSystem": true}

// browserSignOut takes a site away from a project's browser: its cookies, for it and
// every name under it, and the storage of every origin under it, such as login.example.com
// as well as example.com. Every other site stays signed in, though the whole HTTP cache
// goes, as it can't be cleared by site. Taking away is always allowed: it can only sign
// the person out.
func (c *call) browserSignOut(p BrowserSignOutParams) (BrowserSignOutResult, error) {
	site, err := checkSite(p.Site)
	if err != nil {
		return BrowserSignOutResult{}, err
	}
	meta, v, err := c.view(BrowserRef{SessionID: p.SessionID, ProjectID: p.ProjectID})
	if err != nil {
		return BrowserSignOutResult{}, err
	}
	defer v.Close()
	raw, err := v.Do(c.ctx, map[string]any{"op": "signout", "site": site})
	if err != nil {
		if !errors.Is(err, firstparty.ErrNoAnswer) && !errors.Is(err, context.DeadlineExceeded) {
			return BrowserSignOutResult{}, refusedStep(err)
		}
		// The browser was asked and didn't answer in time: nothing says what went, so
		// the person is told the site may still be signed in, never the transport's words.
		return BrowserSignOutResult{}, fail(rpcServerError, CodeBrowserRefused, "Signing out of %s didn't finish, as the browser didn't answer, so %s may still be signed in. Try again, or clear the project's browser to remove everything.", site, site)
	}
	var got struct {
		Site        string `json:"site"`
		Unfinished  bool   `json:"unfinished"`
		Removed     int    `json:"removed"`
		Left        int    `json:"left"`
		Storage     int    `json:"storage"`
		StorageLeft int    `json:"storageLeft"`
		TabsLeft    int    `json:"tabsLeft"`
		TabsClosed  int    `json:"tabsClosed"`
		LateTabs    int    `json:"lateTabs"`
		CacheLeft   bool   `json:"cacheLeft"`
	}
	// An answer for another site, or none, says nothing about this one.
	if err := json.Unmarshal(raw, &got); err != nil || got.Site != site {
		return BrowserSignOutResult{}, fail(rpcServerError, CodeBrowserRefused, "Signing out of %s didn't finish, as the browser's answer couldn't be read, so %s may still be signed in. Try again, or clear the project's browser to remove everything.", site, site)
	}
	if got.Unfinished {
		return BrowserSignOutResult{}, fail(rpcServerError, CodeBrowserRefused, "Signing out of %s stopped part way, so %s may still be signed in. Try again, or clear the project's browser to remove everything.", site, site)
	}
	// A tab that came onto the site while signing out may have put back what was
	// taken, so whatever the counts say, the person is told to sign out again.
	if got.LateTabs != 0 {
		return BrowserSignOutResult{}, fail(rpcServerError, CodeBrowserRefused, "A tab opened on %s while signing out, so %s may have signed in again. omni closed it: sign out of %s again, or clear the project's browser to remove everything.", site, site, site)
	}
	if got.Left != 0 {
		return BrowserSignOutResult{}, fail(rpcServerError, CodeBrowserRefused, "Some of %s's cookies couldn't be removed. Clear the project's browser to remove everything.", site)
	}
	if got.StorageLeft != 0 {
		return BrowserSignOutResult{}, fail(rpcServerError, CodeBrowserRefused, "Some of what %s keeps in storage couldn't be removed. Clear the project's browser to remove everything.", site)
	}
	if got.TabsLeft != 0 {
		return BrowserSignOutResult{}, fail(rpcServerError, CodeBrowserRefused, "%s's cookies and storage were removed, but a tab still open on %s couldn't be closed and may be showing it signed in, or sign it in again. Close that tab and sign out of %s again, or clear the project's browser to remove everything.", site, site, site)
	}
	// Checked last, so that its first words are true: the cookies and storage went.
	if got.CacheLeft {
		return BrowserSignOutResult{}, fail(rpcServerError, CodeBrowserRefused, "%s's cookies and storage were removed, but copies of pages the browser kept, which may include %s's, couldn't be. Clear the project's browser to remove everything.", site, site)
	}
	c.s.panes().poke(meta.ProjectID)
	return BrowserSignOutResult{Site: site, Removed: got.Removed, Storage: got.Storage, TabsClosed: max(got.TabsClosed, 0)}, nil
}
