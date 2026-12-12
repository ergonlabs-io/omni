package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/skillstore"
	"golang.org/x/net/websocket"
)

// The app's main process: started by launchd, with no terminal.
const theApp = 400

// fakeImages is what each process runs, as the kernel would say.
type fakeImages struct {
	mu   sync.Mutex
	by   map[int]peer.Image
	gone bool // the next look finds the PID reused, as if the process went meanwhile
	f    *fakeProcs
}

func (i *fakeImages) exec(pid int) (peer.Image, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.gone {
		if p, err := i.f.Get(pid); err == nil {
			p.Start = "reused"
			i.f.put(p, pid)
		}
	}
	img, ok := i.by[pid]
	if !ok {
		return peer.Image{}, errors.New("no such process")
	}
	return img, nil
}

func (i *fakeImages) set(pid int, img peer.Image) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.by[pid] = img
}

// appBundle makes a packaged app as electron-builder lays one out on this system,
// and returns its main executable.
func appBundle(t *testing.T, without string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "omni.app")
	exe := filepath.Join(root, "Contents", "MacOS", "omni")
	if runtime.GOOS != "darwin" {
		exe = filepath.Join(root, "omni")
	}
	res, _ := appResources(runtime.GOOS, exe)
	for _, f := range []string{exe, filepath.Join(res, "app.asar"), filepath.Join(res, "bin", "omni")} {
		if without != "" && strings.HasSuffix(f, without) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return exe
}

// appHarness is terminalHarness with the omni app running as the person opened it.
func appHarness(t *testing.T) (*harness, *fakeProcs, *fakeImages, string) {
	t.Helper()
	f := newFakeProcs()
	exe := appBundle(t, "")
	imgs := &fakeImages{by: map[int]peer.Image{}, f: f}
	f.put(peer.Process{PID: theApp, PPID: 1, PGID: theApp, TPGID: -1, Start: "app"}, theApp)
	imgs.set(theApp, peer.Image{Path: exe, Args: []string{exe}, Env: []string{"HOME=/Users/p"}})
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.procs, s.peerOf, s.self = f, f.connected, theDaemon
		s.now = f.now
		s.images = imgs.exec
	}
	h.start()
	return h, f, imgs, exe
}

func appTokenOf(t *testing.T, c *Client) string {
	t.Helper()
	token := rpc[AuthenticateResult](t, c, "approval.authenticateApp", Empty{}).Token
	if !strings.HasPrefix(token, appTokenPrefix) {
		t.Fatalf("token %q", token)
	}
	return token
}

// waitingTwo is a tainted wrapped session with two approvals up.
func waitingTwo(t *testing.T, h *harness) event.SessionID {
	t.Helper()
	w := h.wrap("wrapped")
	w.append(t, event.Taint{Reason: "read the web", Source: "test"})
	w.append(t, approval("apr_1"))
	w.append(t, approval("apr_2"))
	return w.id
}

func decideOn(id event.SessionID, approval event.ApprovalID, msg, token string) DecideParams {
	return DecideParams{SessionID: id, ApprovalID: approval, ClientMsgID: msg, Decision: event.AllowOnce, Token: token}
}

func TestTheAppSaysYesToATaintedCall(t *testing.T) {
	h, f, _, _ := appHarness(t)
	id := waiting(t, h, true)
	app := h.clientAs(f, theApp, "omni-desktop-approve")
	// The app has no terminal, so the terminal's token isn't for it.
	refused(t, app, "approval.authenticate", Empty{}, CodeNotPermitted)
	refused(t, app, "approval.decide", decideParams(id, "no-token", ""), CodeNotPermitted)
	stillWaiting(t, app, id)
	if rpc[SeqResult](t, app, "approval.decide", decideParams(id, "yes", appTokenOf(t, app))).Seq == 0 {
		t.Fatal("no seq")
	}
}

// A token works once: seen in passing, it can't be used again, on this approval or
// another.
func TestAnAppTokenWorksOnce(t *testing.T) {
	h, f, _, _ := appHarness(t)
	id := waitingTwo(t, h)
	app := h.clientAs(f, theApp, "app")
	token := appTokenOf(t, app)
	rpc[SeqResult](t, app, "approval.decide", decideOn(id, "apr_1", "one", token))
	refused(t, app, "approval.decide", decideOn(id, "apr_2", "two", token), CodeNotPermitted)
	stillWaiting(t, app, id)
}

func TestAnAppTokenExpires(t *testing.T) {
	h, f, _, _ := appHarness(t)
	id := waiting(t, h, true)
	app := h.clientAs(f, theApp, "app")
	token := appTokenOf(t, app)
	f.advance(appTokenLife)
	refused(t, app, "approval.decide", decideParams(id, "late", token), CodeNotPermitted)
	stillWaiting(t, app, id)
}

// The window's pages reach the daemon through the main process on connections of
// their own. A token that got to one is no use there, and isn't spent by trying.
func TestAnAppTokenWorksOnlyOnItsConnection(t *testing.T) {
	h, f, _, _ := appHarness(t)
	id := waiting(t, h, true)
	app := h.clientAs(f, theApp, "app")
	page := h.clientAs(f, theApp, "omni-desktop")
	token := appTokenOf(t, app)
	refused(t, page, "approval.decide", decideParams(id, "page", token), CodeNotPermitted)
	stillWaiting(t, page, id)
	rpc[SeqResult](t, app, "approval.decide", decideParams(id, "app", token))
}

// A token that got to a session's process is no use to it, whatever it is running.
func TestAnAppTokenIsNoUseToAnotherProcess(t *testing.T) {
	h, f, imgs, exe := appHarness(t)
	id := waiting(t, h, true)
	app := h.clientAs(f, theApp, "app")
	token := appTokenOf(t, app)
	for _, pid := range []int{theirClient, 500} {
		f.put(peer.Process{PID: 500, PPID: 1, PGID: 500, TPGID: -1}, 500)
		imgs.set(500, peer.Image{Path: exe, Args: []string{exe}})
		other := h.clientAs(f, pid, "other")
		refused(t, other, "approval.decide", decideParams(id, "other", token), CodeNotPermitted)
	}
	stillWaiting(t, app, id)
}

// Who doesn't get an app token, with the app itself running all along. Each is
// something a process in a session can arrange, or something the daemon can't be
// sure of.
func TestOnlyTheAppsMainProcessGetsAnAppToken(t *testing.T) {
	holder := os.Getpid() // the harness's wrapped sessions are held by this process
	const who = 300
	appImg := func(exe string) peer.Image { return peer.Image{Path: exe, Args: []string{exe}} }
	tests := []struct {
		name string
		set  func(t *testing.T, f *fakeProcs, imgs *fakeImages, exe string)
		want string
	}{
		{"a native session's command, sandboxed or not, running the app", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: 200, PPID: theDaemon, PGID: 200}, 200)
			f.put(peer.Process{PID: who, PPID: 200, PGID: 200}, 200)
			imgs.set(who, appImg(exe))
		}, "started by a session"},
		{"a native session's command with the sandbox external, as the app", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: who, PPID: theDaemon, PGID: who}, who)
			imgs.set(who, appImg(exe))
		}, "started by a session"},
		{"a wrapped agent's child, running the app", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
			f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
			f.put(peer.Process{PID: who, PPID: 200, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
			imgs.set(who, appImg(exe))
		}, "started by a session"},
		{"a wrapped agent's child that left its tree, on the session's terminal", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
			f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
			f.put(peer.Process{PID: who, PPID: 1, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
			imgs.set(who, appImg(exe))
		}, "a session is running"},
		{"a process that left a session's tree, running a shell", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, _ string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, appImg("/bin/sh"))
		}, "isn't an app's main executable"},
		{"a person's own terminal", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, _ string) {
			f.put(peer.Process{PID: who, PPID: theirShell, PGID: who, TPGID: who, TTY: theirTTY}, theirShell)
			imgs.set(who, appImg("/usr/local/bin/omni"))
		}, "isn't an app's main executable"},
		{"an app bundle with no app code", func(t *testing.T, f *fakeProcs, imgs *fakeImages, _ string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, appImg(appBundle(t, "app.asar")))
		}, "no app.asar"},
		{"an app bundle with no omni of its own", func(t *testing.T, f *fakeProcs, imgs *fakeImages, _ string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, appImg(appBundle(t, filepath.Join("bin", "omni"))))
		}, "no bin/omni"},
		{"the app run as Node", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, peer.Image{Path: exe, Args: []string{exe, "x.js"}, Env: []string{"ELECTRON_RUN_AS_NODE=1"}})
		}, "ELECTRON_RUN_AS_NODE"},
		{"the app with a library loaded into it", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, peer.Image{Path: exe, Args: []string{exe}, Env: []string{"DYLD_INSERT_LIBRARIES=/tmp/x.dylib"}})
		}, "DYLD_INSERT_LIBRARIES"},
		{"the app with Node's options", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, peer.Image{Path: exe, Args: []string{exe}, Env: []string{"NODE_OPTIONS=--require /tmp/x.js"}})
		}, "NODE_OPTIONS"},
		{"the app with an inspector", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, peer.Image{Path: exe, Args: []string{exe, "--inspect=9229"}})
		}, "--inspect"},
		{"the app with remote debugging", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, peer.Image{Path: exe, Args: []string{exe, "--remote-debugging-port=9222"}})
		}, "--remote-debugging"},
		{"unknown to the kernel", func(*testing.T, *fakeProcs, *fakeImages, string) {}, "can't tell"},
		{"what it runs unreadable", func(_ *testing.T, f *fakeProcs, _ *fakeImages, _ string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
		}, "can't read what"},
		{"gone while the daemon looked", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, appImg(exe))
			imgs.gone = true
		}, "gone"},
		{"process table unreadable", func(_ *testing.T, f *fakeProcs, imgs *fakeImages, exe string) {
			f.put(peer.Process{PID: who, PPID: 1, PGID: who}, who)
			imgs.set(who, appImg(exe))
			f.breakTable(errors.New("no"))
		}, "process table"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, f, imgs, exe := appHarness(t)
			id := waiting(t, h, true)
			// The real app gets one, before and after: what follows isn't it.
			app := h.clientAs(f, theApp, "app")
			appTokenOf(t, app)
			f.connectAs(who)
			tt.set(t, f, imgs, exe)
			c := h.client("x")
			e := refused(t, c, "approval.authenticateApp", Empty{}, CodeNotPermitted)
			if !strings.Contains(e.Message, tt.want) {
				t.Errorf("message %q, want %q", e.Message, tt.want)
			}
			refused(t, c, "approval.decide", decideParams(id, "d", ""), CodeNotPermitted)
			refused(t, c, "approval.decide", decideParams(id, "d2", "app1.9999999999.bm9uY2U.bWFj"), CodeNotPermitted)
			stillWaiting(t, c, id)
		})
	}
}

// The app's token is checked again as it is used: an app that has stopped being one,
// here a process whose start shows the PID was reused, is refused.
func TestAnAppTokenIsCheckedAgainWhenUsed(t *testing.T) {
	h, f, _, _ := appHarness(t)
	id := waiting(t, h, true)
	app := h.clientAs(f, theApp, "app")
	token := appTokenOf(t, app)
	f.put(peer.Process{PID: theApp, PPID: 1, PGID: theApp, TPGID: -1, Start: "later"}, theApp)
	refused(t, app, "approval.decide", decideParams(id, "yes", token), CodeNotPermitted)
	stillWaiting(t, app, id)
}

// Accepting a taught skill takes a person's token too, and the app's is one, once
// per call: the show that binds the accept to what was shown, and the accept.
func TestSkillAcceptTakesTheAppsToken(t *testing.T) {
	h, f, imgs, exe := appHarness(t)
	setup := h.client("setup")
	s := h.session(setup, "workspace")
	v := apiSkillFixture(t, h, s.ProjectID)
	p := SkillMutation{SkillRef: SkillRef{ProjectID: s.ProjectID, Name: v.Name, Version: "pending"}, PlanHash: v.Meta.PlanHash}

	// A session's process running the app's executable gets nothing.
	f.put(peer.Process{PID: 300, PPID: theDaemon, PGID: 300}, 300)
	imgs.set(300, peer.Image{Path: exe, Args: []string{exe}})
	inside := h.clientAs(f, 300, "inside")
	refused(t, inside, "approval.authenticateApp", Empty{}, CodeNotPermitted)
	refused(t, inside, "skill.show", p.SkillRef, CodeNotPermitted)
	refused(t, inside, "skill.accept", p, CodeNotPermitted)

	app := h.clientAs(f, theApp, "app")
	refused(t, app, "skill.show", p.SkillRef, CodeNotPermitted)
	p.Token = appTokenOf(t, app)
	rpc[*skillstore.View](t, app, "skill.show", p.SkillRef)
	// The token was spent on the show.
	refused(t, app, "skill.accept", p, CodeNotPermitted)
	p.Token = appTokenOf(t, app)
	rpc[*skillstore.View](t, app, "skill.show", p.SkillRef)
	// Past the person's check, what's left is the store's: this skill has no passing
	// trial yet, which TestSkillRunApprovalReachesInterpreterAndAllowsAccept runs.
	p.Token = appTokenOf(t, app)
	err := app.Call(t.Context(), "skill.accept", p, nil)
	var e *Error
	if !errors.As(err, &e) || e.Data.Code == CodeNotPermitted || strings.Contains(e.Message, "person") {
		t.Fatalf("accept with the app's token: %v", err)
	}
}

// A paired device gets no app token, and one it was given is no use to it.
func TestARemoteClientGetsNoAppToken(t *testing.T) {
	h, _ := newRemoteSharingHarness(t)
	d := h.device("phone", "SHA256:phone", grantApproval, grantObserve)
	var e Error
	got := d.request(t, "approval.authenticateApp", Empty{})
	if got["error"] == nil || json.Unmarshal(got["error"], &e) != nil || e.Data.Code != CodeNotPermitted || !strings.Contains(e.Message, "another device") {
		t.Fatalf("got %s", got["error"])
	}
}

// The token is never written anywhere: not in a session's log, a recording, the
// daemon's own files or anything else under the omni home.
func TestAnAppTokenIsWrittenNowhere(t *testing.T) {
	h, f, _, _ := appHarness(t)
	id := waiting(t, h, true)
	app := h.clientAs(f, theApp, "app")
	token := appTokenOf(t, app)
	rpc[SeqResult](t, app, "approval.decide", decideParams(id, "yes", token))
	_, mac, _ := strings.Cut(strings.TrimPrefix(token, appTokenPrefix), ".")
	found := 0
	err := filepath.WalkDir(h.home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeSocket != 0 {
			return nil
		}
		b, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(b), mac) {
			t.Errorf("%s holds the token", path)
		}
		found++
		return nil
	})
	if err != nil || found == 0 {
		t.Fatalf("read %d files: %v", found, err)
	}
	for _, e := range logged(t, h, id) {
		if strings.Contains(mustJSON(t, e), mac) {
			t.Fatalf("the log holds the token: %s", mustJSON(t, e))
		}
	}
}

func TestUsedTokensForgetWhatHasExpired(t *testing.T) {
	var u usedTokens
	now := time.Now().Unix()
	if !u.spend("a", now+1, now) || u.spend("a", now+1, now) {
		t.Fatal("a nonce spent twice")
	}
	if !u.spend("b", now+5, now+2) || len(u.used) != 1 {
		t.Fatalf("kept %v", u.used)
	}
}

func TestAppResourcesFollowsEachLayout(t *testing.T) {
	for _, tt := range []struct{ goos, exe, want string }{
		{"darwin", "/Applications/omni.app/Contents/MacOS/omni", "/Applications/omni.app/Contents/Resources"},
		{"darwin", "/Applications/omni/Contents/MacOS/omni", ""},
		{"darwin", "/usr/local/bin/omni", ""},
		{"linux", "/opt/omni/omni", "/opt/omni/resources"},
	} {
		got, ok := appResources(tt.goos, tt.exe)
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("%s %s: %q %v, want %q", tt.goos, tt.exe, got, ok, tt.want)
		}
	}
	if why := appImage(runtime.GOOS, "omni"); why == "" {
		t.Error("a relative path passes")
	}
}

// A connection the app hands its window says, before anything the page sends, that it
// takes no app token. From then on the app's own process gets none on it, and a token
// it got elsewhere is no use there, whatever the page sends.
func TestAConnectionThatRenouncedGetsNoAppToken(t *testing.T) {
	h, f, _, _ := appHarness(t)
	id := waiting(t, h, true)
	f.connectAs(theApp)
	page := raw(t, h, localOrigin)
	if err := websocket.Message.Send(page, `{"jsonrpc":"2.0","method":"approval.renounceApp"}`); err != nil {
		t.Fatal(err)
	}
	say := func(frame string) *wireError {
		t.Helper()
		return exchange(t, page, frame).Error
	}
	hello := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"daemon.hello","params":{"protocol":%d,"client":{"name":"omni-desktop","version":"1"}}}`, ProtocolVersion)
	if e := say(hello); e != nil {
		t.Fatal(e)
	}
	e := say(`{"jsonrpc":"2.0","id":2,"method":"approval.authenticateApp"}`)
	if e == nil || e.Data.Code != CodeNotPermitted || !strings.Contains(e.Message, "takes no app token") {
		t.Fatalf("got %+v", e)
	}
	app := h.clientAs(f, theApp, "app")
	token := appTokenOf(t, app)
	decide, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "approval.decide", "params": decideParams(id, "page", token)})
	if err != nil {
		t.Fatal(err)
	}
	if e := say(string(decide)); e == nil || e.Data.Code != CodeNotPermitted {
		t.Fatalf("a page's connection used the app's token: %+v", e)
	}
	stillWaiting(t, app, id)
	// The token wasn't spent by the page's try.
	rpc[SeqResult](t, app, "approval.decide", decideParams(id, "app", token))
}
