package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// fakeBrowserDaemon answers the browser commands' calls and records them.
type fakeBrowserDaemon struct {
	calls   []string
	already api.BrowserTakeover // who had the browser before signin
	fail    map[string]error
	popped  chan struct{} // closed on the first browser.popOut, when set
}

func (f *fakeBrowserDaemon) call(_ context.Context, method string, params, out any) error {
	raw, _ := json.Marshal(params)
	f.calls = append(f.calls, method+" "+string(raw))
	if method == "browser.popOut" && f.popped != nil {
		select {
		case <-f.popped:
		default:
			close(f.popped)
		}
	}
	if err := f.fail[method]; err != nil {
		return err
	}
	if st, ok := out.(*api.BrowserState); ok && method == "browser.open" {
		st.Takeover = f.already
		if st.Takeover == "" {
			st.Takeover = api.TakeoverNone
		}
	}
	return nil
}

func (f *fakeBrowserDaemon) methods() string {
	var out []string
	for _, c := range f.calls {
		m, _, _ := strings.Cut(c, " ")
		out = append(out, m)
	}
	return strings.Join(out, ",")
}

var shopProject = browserTargeted{ref: api.BrowserRef{ProjectID: "prj_x"}, name: "project shop"}

// The person signs in at the window, and only their Enter hands the browser back.
func TestSignInHandsBackOnlyWhenThePersonSaysSo(t *testing.T) {
	t.Parallel()
	d := &fakeBrowserDaemon{}
	var out bytes.Buffer
	if err := browserSignIn(context.Background(), d, shopProject, "http://localhost:3000/login", strings.NewReader("\n"), &out); err != nil {
		t.Fatal(err)
	}
	if got := d.methods(); got != "browser.open,browser.takeover,browser.popOut,browser.navigate,browser.handBack" {
		t.Fatalf("calls: %s", got)
	}
	if !strings.Contains(d.calls[3], `"projectId":"prj_x"`) || !strings.Contains(d.calls[3], "localhost:3000/login") {
		t.Fatalf("navigate: %s", d.calls[3])
	}
	if !strings.Contains(out.String(), "project shop") || !strings.Contains(out.String(), "Handed back") {
		t.Fatal(out.String())
	}

	// No line, as when the terminal is closed or input isn't one: it stays the person's.
	d = &fakeBrowserDaemon{}
	out.Reset()
	if err := browserSignIn(context.Background(), d, shopProject, "", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if got := d.methods(); strings.Contains(got, "handBack") {
		t.Fatalf("handed back without being told: %s", got)
	}
	if !strings.Contains(out.String(), "stays yours") {
		t.Fatal(out.String())
	}

	// Nor does leaving with a signal.
	d = &fakeBrowserDaemon{popped: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() { <-d.popped; cancel() }()
	if err := browserSignIn(ctx, d, shopProject, "", pr, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(d.methods(), "handBack") {
		t.Fatalf("a signal handed back: %s", d.methods())
	}
}

// A window that can't be shown hands back what the command took, and only that.
func TestSignInUndoesOnlyItsOwnTakeover(t *testing.T) {
	t.Parallel()
	noScreen := errors.New("There is no screen here to show the browser on.")
	d := &fakeBrowserDaemon{fail: map[string]error{"browser.popOut": noScreen}}
	err := browserSignIn(context.Background(), d, shopProject, "", strings.NewReader("\n"), io.Discard)
	if !errors.Is(err, noScreen) || d.methods() != "browser.open,browser.takeover,browser.popOut,browser.handBack" {
		t.Fatalf("%v: %s", err, d.methods())
	}
	d = &fakeBrowserDaemon{already: api.TakeoverLeft, fail: map[string]error{"browser.popOut": noScreen}}
	err = browserSignIn(context.Background(), d, shopProject, "", strings.NewReader("\n"), io.Discard)
	if !errors.Is(err, noScreen) || strings.Contains(d.methods(), "handBack") || !strings.Contains(err.Error(), "omni browser done") {
		t.Fatalf("%v: %s", err, d.methods())
	}
}

func TestBrowserArguments(t *testing.T) {
	t.Parallel()
	for _, bad := range [][]string{
		{"signout"}, {"signout", "a.com", "b.com"}, {"done", "x"}, {"signins", "--frob"}, {"signin", "a", "b"},
		{"signin", "--session"}, {"frob"}, {"done", "--json"},
	} {
		if _, err := parseBrowserArgs(bad[0], bad[1:]); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
	cmd, err := parseBrowserArgs("signin", []string{"http://localhost:1/", "--session", "ses_1"})
	if err != nil || cmd.url != "http://localhost:1/" || cmd.session != "ses_1" {
		t.Fatalf("%+v %v", cmd, err)
	}
	cmd, err = parseBrowserArgs("signins", []string{"--json", "--session=ses_2"})
	if err != nil || !cmd.json || cmd.session != "ses_2" {
		t.Fatalf("%+v %v", cmd, err)
	}
}

func TestSignInsAreSitesNeverCookies(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	printSignIns(&out, api.BrowserSignIns{
		Sites: []api.BrowserSite{
			{Site: "example.co.uk", Cookies: 3, Until: 1900000000, Storage: []string{"indexedDB", "localStorage"}},
			{Site: "localhost", Cookies: 1},
			{Site: "notes.example", Storage: []string{"localStorage"}},
		},
		AtRest: "Its cookies are encrypted with a key kept in your macOS login Keychain.",
	}, time.UTC)
	want := "SITE           COOKIES  KEPT UNTIL          STORAGE\n" +
		"example.co.uk  3        2030-03-17          indexedDB, localStorage\n" +
		"localhost      1        the browser closes  -\n" +
		"notes.example  0        -                   localStorage\n" +
		"Its cookies are encrypted with a key kept in your macOS login Keychain.\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
	out.Reset()
	printSignIns(&out, api.BrowserSignIns{Sites: []api.BrowserSite{}, AtRest: "x"}, time.UTC)
	if !strings.HasPrefix(out.String(), "The browser keeps nothing") {
		t.Fatal(out.String())
	}
	out.Reset()
	printSignIns(&out, api.BrowserSignIns{Sites: []api.BrowserSite{}, AtRest: "Why it won't start.", OtherKey: true}, time.UTC)
	if out.String() != "Why it won't start.\n" {
		t.Fatalf("another key: %q", out.String())
	}
}

// signOutAnswer is a daemon that answers a sign-out with result.
type signOutAnswer api.BrowserSignOutResult

func (a signOutAnswer) call(_ context.Context, method string, _, out any) error {
	if method != "browser.signOut" {
		return fmt.Errorf("unexpected %s", method)
	}
	*out.(*api.BrowserSignOutResult) = api.BrowserSignOutResult(a)
	return nil
}

func TestSignOutSaysWhatWentWithTheSite(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		got  signOutAnswer
		want string
	}{
		{signOutAnswer{Site: "a.com"}, "The browser kept nothing for a.com.\n"},
		{signOutAnswer{Site: "a.com", Removed: 1}, "Signed out of a.com: 1 cookie removed. It kept nothing in storage.\n"},
		{signOutAnswer{Site: "a.com", Storage: 1}, "Signed out of a.com: 0 cookies removed, and what 1 of its origins kept in storage.\n"},
		{signOutAnswer{Site: "a.com", Removed: 4, Storage: 2}, "Signed out of a.com: 4 cookies removed, and what 2 of its origins kept in storage.\n"},
		{signOutAnswer{Site: "a.com", TabsClosed: 1}, "The browser kept nothing for a.com.\n1 tab that had a.com open was closed.\n"},
		{signOutAnswer{Site: "a.com", Removed: 1, TabsClosed: 3}, "Signed out of a.com: 1 cookie removed. It kept nothing in storage.\n3 tabs that had a.com open were closed.\n"},
	} {
		var out bytes.Buffer
		if err := browserSignOut(context.Background(), c.got, api.BrowserRef{}, "a.com", &out); err != nil || out.String() != c.want {
			t.Errorf("%+v: %q %v, want %q", c.got, out.String(), err, c.want)
		}
	}
}
