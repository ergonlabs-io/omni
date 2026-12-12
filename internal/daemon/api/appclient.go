package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The desktop app can say yes to a tainted session's approvals, and to whatever else
// takes a person's token, as a terminal of the person's own can (approvaltoken.go).
// The yes is bound to the person's own client, not to having a terminal: for the app
// that client is its main process, which is the one place the token is ever held.
//
// Who may hold one. approval.authenticateApp gives a token only to a connection whose
// process the kernel says:
//
//   - is the one that connected (its PID and start time, read as it connected);
//   - wasn't started by a session or by this daemon, at any depth, and isn't on a
//     terminal a session is using (sessionsReach, the terminal rule's own test);
//   - is running the main executable of a packaged omni app: a file the kernel names,
//     links resolved, in an app bundle with the app's code (app.asar) and its own
//     omni beside it (appImage);
//   - wasn't started with what would run other code in it: no debugger or inspector
//     switch, and nothing in its environment that loads code or runs it as plain
//     Node (injected). The packaged app also has Electron's fuses for these off.
//
// What a token is. An HMAC, under the key the terminal tokens use, of its expiry, a
// nonce, and the PID, start time and connection it was given to. So it:
//
//   - works only on the connection it was given on. The renderer's frames reach the
//     daemon on connections of their own, through the main process, so a token that
//     reached a page would be no use there. The main process never gives one to a
//     page, and opens each connection it carries a page's frames on with
//     approval.renounceApp, before anything the page sends: from then on that
//     connection gets no app token and holds none, though its peer is the main
//     process. That is the daemon's line, not a check on the page's frames, which
//     the main process also makes (omni-desktop's src/main/approve.ts);
//   - works once: the nonce is spent when it is used, so a token seen in passing
//     can't be replayed;
//   - lasts two minutes, as it is asked for right before the call it is for;
//   - is checked again when used, against everything above, so a client that has
//     stopped qualifying, or another process given the token, is refused;
//   - lives in memory only, here and in the app: a restart of either ends it, and it
//     is never in a file, an environment, a command line or a log.
//
// The threat this answers is a process in a session trying to approve its own calls:
// a command in omni's sandbox (which can't reach this socket at all), a command with
// the sandbox off or external, a Claude Code or Codex session and anything it starts,
// and a model told to do it by what it read. Each is started, at some depth, by this
// daemon or by a launch holding a session, so it is refused before its executable is
// looked at. A page in the app's window, which draws what agents and websites wrote,
// can only ask the main process to approve one call, and the main process asks the
// person first (Touch ID, or a system dialog where there is none), so a script in a
// page gets no yes the person didn't give.
//
// What it doesn't answer, as for a terminal: omni runs as the person, so a process
// that leaves its session's tree entirely (through launchd, say) can start a copy of
// the app, or make an app bundle that looks like one, and ask from there. Electron's
// fuses and the checks above stop the easy ways to run its own code in the real app,
// not every way: the app isn't signed yet, so the system doesn't stop a library being
// loaded into a copy. Malware already running as the person outside omni is out of
// scope here, as it is for the terminal rule. See the limits in the permissions docs.

// appTokenLife is how long an app token lasts. The app asks for one right before the
// one call it is for.
const appTokenLife = 2 * time.Minute

// appTokenPrefix starts every app token: a terminal token starts with a digit.
const appTokenPrefix = "app1."

// appClient is what an app token is bound to: one process, on one connection.
type appClient struct {
	pid    int
	start  string
	serial uint64
}

func notTheApp(format string, a ...any) (appClient, error) {
	return appClient{}, fail(rpcServerError, CodeNotPermitted, "only the omni app's own main process can get an app token: "+format, a...)
}

// desktopApp says whether this connection is the omni app's main process, or why it
// doesn't count as that.
func (c *call) desktopApp() (appClient, error) {
	s, who := c.s, c.c.peer
	if c.c.remote != nil || c.c.scoped() {
		return notTheApp("this client isn't on this device's own socket")
	}
	if c.c.noAppToken.Load() {
		return notTheApp("this connection carries the app window's own calls, and said at its start that it takes no app token")
	}
	if who.pid <= 0 {
		return notTheApp("the daemon can't tell which process this client is")
	}
	table, err := s.procs.Snapshot()
	if err != nil {
		return notTheApp("the daemon can't read the process table: %v", err)
	}
	me, ok := table[who.pid]
	if !ok || me.Start != who.start {
		return notTheApp("the process that opened this connection has gone")
	}
	if why := s.sessionsReach(c.ctx, table, me); why != "" {
		return notTheApp("%s", why)
	}
	img, err := s.images(me.PID)
	if err != nil {
		return notTheApp("the daemon can't read what this client is running: %v", err)
	}
	// The PID could have gone and come back as something else while it looked.
	if now, err := s.procs.Get(me.PID); err != nil || now.Start != who.start {
		return notTheApp("the process that opened this connection has gone")
	}
	if why := appImage(runtime.GOOS, img.Path); why != "" {
		return notTheApp("%s", why)
	}
	if why := injected(img.Args, img.Env); why != "" {
		return notTheApp("%s", why)
	}
	return appClient{me.PID, who.start, c.c.serial}, nil
}

// appResources is where a packaged app keeps its code and its omni, given its main
// executable: Contents/Resources in a macOS bundle, resources beside it elsewhere.
func appResources(goos, exe string) (string, bool) {
	if goos == "darwin" {
		macos := filepath.Dir(exe)
		contents := filepath.Dir(macos)
		if filepath.Base(macos) != "MacOS" || filepath.Base(contents) != "Contents" || !strings.HasSuffix(filepath.Dir(contents), ".app") {
			return "", false
		}
		return filepath.Join(contents, "Resources"), true
	}
	return filepath.Join(filepath.Dir(exe), "resources"), true
}

// appImage says why exe isn't a packaged omni app's main executable, or "" if it is.
func appImage(goos, exe string) string {
	if !filepath.IsAbs(exe) {
		return "the kernel names no file for this client"
	}
	res, ok := appResources(goos, exe)
	if !ok {
		return fmt.Sprintf("%s isn't an app's main executable", exe)
	}
	for _, f := range []string{"app.asar", filepath.Join("bin", "omni")} {
		if info, err := os.Stat(filepath.Join(res, f)); err != nil || !info.Mode().IsRegular() {
			return fmt.Sprintf("%s isn't a packaged omni app: it has no %s", exe, f)
		}
	}
	return ""
}

// injected says what in a process's start would run code other than the app's own in
// it, or "".
func injected(args, env []string) string {
	for _, a := range args[min(1, len(args)):] {
		for _, flag := range []string{"--inspect", "--remote-debugging", "--js-flags"} {
			if strings.HasPrefix(a, flag) {
				return fmt.Sprintf("it was started with %s", flag)
			}
		}
	}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(name, "DYLD_"), strings.HasPrefix(name, "LD_"),
			name == "ELECTRON_RUN_AS_NODE", name == "NODE_OPTIONS":
			return fmt.Sprintf("it was started with %s set", name)
		}
	}
	return ""
}

func (s *Server) appMAC(a appClient, expires int64, nonce string) []byte {
	mac := hmac.New(sha256.New, s.tokenKey)
	fmt.Fprintf(mac, "app\x00%d\x00%s\x00%d\x00%s\x00%d", expires, nonce, a.pid, a.start, a.serial)
	return mac.Sum(nil)
}

// approvalAuthenticateApp gives the app's main process a token for one call.
func (c *call) approvalAuthenticateApp(Empty) (AuthenticateResult, error) {
	if c.c.scoped() {
		return AuthenticateResult{}, c.c.noToken()
	}
	a, err := c.desktopApp()
	if err != nil {
		return AuthenticateResult{}, err
	}
	var n [16]byte
	rand.Read(n[:])
	nonce := base64.RawURLEncoding.EncodeToString(n[:])
	expires := c.s.now().Add(appTokenLife).Unix()
	mac := base64.RawURLEncoding.EncodeToString(c.s.appMAC(a, expires, nonce))
	return AuthenticateResult{Token: appTokenPrefix + strconv.FormatInt(expires, 10) + "." + nonce + "." + mac}, nil
}

// holdsAppToken reports whether token is an app token good for this connection now,
// and spends it if it is: it works once.
func (c *call) holdsAppToken(token string) bool {
	parts := strings.Split(strings.TrimPrefix(token, appTokenPrefix), ".")
	if len(parts) != 3 {
		return false
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	now := c.s.now()
	if err != nil || now.Unix() >= expires {
		return false
	}
	mac, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	a, err := c.desktopApp()
	if err != nil || !hmac.Equal(mac, c.s.appMAC(a, expires, parts[1])) {
		return false
	}
	return c.s.appTokens.spend(parts[1], expires, now.Unix())
}

// approvalRenounceApp marks this connection as one that never gets or holds an app
// token. There is no undoing it.
func (c *call) approvalRenounceApp(Empty) (Empty, error) {
	c.c.noAppToken.Store(true)
	return Empty{}, nil
}

// usedTokens are the nonces of app tokens already used, kept until they'd have
// expired anyway.
type usedTokens struct {
	mu   sync.Mutex
	used map[string]int64
}

// spend marks nonce used, and reports whether it wasn't already.
func (u *usedTokens) spend(nonce string, expires, now int64) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, ok := u.used[nonce]; ok {
		return false
	}
	if u.used == nil {
		u.used = map[string]int64{}
	}
	for n, e := range u.used {
		if e <= now {
			delete(u.used, n)
		}
	}
	u.used[nonce] = expires
	return true
}
