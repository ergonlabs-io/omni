package api

import (
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/appsig"
	"github.com/ergonlabs-io/omni/internal/event"
)

// One press for a yes that only a person may give, from the signed app.
//
// approval.confirm asks the person in the daemon's own prompt, because any program
// running as the person can reach this socket and claim the person said yes. The
// desktop app's main process is the exception: when the daemon can tell, from the
// kernel and the system's code signing, that the process on the other end is omni's
// own signed app, the very one this daemon shipped in (appsig), it takes that app's
// word that the person pressed Allow in its window, for the requests onePress names,
// and doesn't ask again. The app says so only just after a press the system
// delivered to its window, one press for one yes (desktop/src/main/daemon.ts).
//
// The kernel says who is at the other end of a socket by the process that last used
// it, read by that process's PID as it is now: a process that used the socket and
// then exec'd is named as what it became, though the new program never touched the
// socket. So who connected proves nothing, and neither does who wrote. A press is
// taken only on a connection that asked for a challenge first, and only when the
// process at the other end is the same one, by audit token (which exec changes), when
// the challenge was given and when the yes came, and is the signed app then. A
// program that asks for the challenge and then becomes the app is named the app at
// the challenge, but has to read the challenge and write the yes with it, which makes
// it the last user again, so the token differs. What is left is the app writing that
// yes itself on a socket it was started with, which it never does: it holds no
// socket it may have been started with, as the kernel shows it (no close-on-exec), or
// it gets the prompt (appsig). The app's window has to be connected here too, on a
// connection of the same process, so what the person was shown came from this
// daemon, not from something standing in its place on the socket's path.
//
// Anything that fails here is not an error: the daemon asks in its prompt, as before.

// onePress says which requests a tainted session's yes may come from the signed
// app's press alone: browser steps, which the person sees in full on the app's card.
// Everything else (commands, file edits, MCP tools, questions) keeps the daemon's
// prompt as well. To widen it to every tainted request a person may answer from the
// app, this function's body becomes `return r.ReasonCode != event.ReasonPersonOnly`.
func onePress(r event.ApprovalRequest) bool {
	return r.ReasonCode == event.ReasonAction && r.Subject.Action != nil && browserTiers[r.Subject.Action.Tier]
}

// browserTiers are the browsers a step can run in. A files step and one nobody could
// place aren't browser steps.
var browserTiers = map[event.ActionTier]bool{
	event.TierBrowse: true, event.TierAccounts: true, event.TierAsMe: true, event.TierPractice: true,
}

// challenge is one connection's, for its next approval.confirm, and for the one
// approval the person pressed Allow on.
type challenge struct {
	value    string
	session  event.SessionID
	approval event.ApprovalID
	decision event.ApprovalOption
	token    appsig.Token
	read     bool // the token was read
}

// approvalChallenge gives this connection a challenge for its next approval.confirm
// of the approval p names, and notes who is at the other end as it does.
//
// The app's main process names the approval its window had the pointer or the focus
// on when the system delivered the press, and that button's answer, fixed then
// (desktop/src/main/daemon.ts), so a press can be that one yes and no other: not for
// an approval sent to the window after it, not another session's, not a wider answer
// (allow always for allow once), and not a second one.
func (c *call) approvalChallenge(p ChallengeParams) (ChallengeResult, error) {
	if err := c.mayAsk(); err != nil {
		return ChallengeResult{}, err
	}
	if p.ApprovalID == "" || p.Decision == "" {
		return ChallengeResult{}, invalidParams("approvalId and decision are required: the approval and the button the person pressed")
	}
	w, err := c.waitingRequest(p.SessionID, p.ApprovalID)
	if err != nil {
		return ChallengeResult{}, err
	}
	ch := challenge{value: rand.Text(), session: w.meta.ID, approval: p.ApprovalID, decision: p.Decision}
	if c.c.peer.nc != nil {
		if tok, err := c.s.peerToken(c.c.peer.nc); err == nil {
			ch.token, ch.read = tok, true
		}
	}
	c.c.mu.Lock()
	c.c.challenge = ch
	c.c.mu.Unlock()
	return ChallengeResult{Challenge: ch.value}, nil
}

// takeChallenge spends this connection's challenge, whatever it was.
func (c *call) takeChallenge() challenge {
	c.c.mu.Lock()
	defer c.c.mu.Unlock()
	ch := c.c.challenge
	c.c.challenge = challenge{}
	return ch
}

// pressedInApp says why this call's press can't stand for the person's yes, or nil
// if it can. mayAsk has passed.
func (c *call) pressedInApp(p ConfirmParams, w waitingRequest, ch challenge) error {
	switch {
	case !p.Pressed:
		return errors.New("no press")
	case !onePress(w.req):
		return errors.New("this kind of request needs omni's own prompt as well")
	case w.req.ReasonCode == event.ReasonPersonOnly || w.req.Subject.Type == "ask" || len(p.Response) > 0:
		return errors.New("this request needs omni's own prompt")
	case ch.value == "" || p.Challenge != ch.value:
		return errors.New("no challenge, or another one")
	case ch.session != w.meta.ID || ch.approval != w.req.ApprovalID || ch.decision != p.Decision:
		return errors.New("the press was for another approval, or another answer")
	case !ch.read || c.c.peer.nc == nil || c.s.signedApp == nil:
		return errors.New("the daemon can't tell which process this client is")
	}
	now, err := c.s.peerToken(c.c.peer.nc)
	if err != nil || now != ch.token {
		return errors.New("the process at the other end changed")
	}
	if !c.s.windowOf(now) {
		return errors.New("the app's window isn't connected to this daemon")
	}
	if err := c.s.signedApp(now); err != nil {
		return err
	}
	// The same process still: the check took a moment.
	if again, err := c.s.peerToken(c.c.peer.nc); err != nil || again != now {
		return errors.New("the process at the other end changed")
	}
	return nil
}

// windowOf says whether the process tok names has a window connection here: one
// that renounced, so it carries a page's frames, and that it used last.
func (s *Server) windowOf(tok appsig.Token) bool {
	s.mu.Lock()
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		if !c.renounced.Load() || c.peer.nc == nil || c.ctx.Err() != nil {
			continue
		}
		if t, err := s.peerToken(c.peer.nc); err == nil && t == tok {
			return true
		}
	}
	return false
}

// appWant is what the signed app has to be for this daemon: signed by its own team,
// the app it is inside, at its version.
func appWant(version, team, bundle, home, tmp string) appsig.Want {
	v := version
	if len(v) > 1 && v[0] == 'v' {
		v = v[1:]
	}
	return appsig.Want{Team: team, Version: v, Bundle: bundle, Home: home, TempDir: tmp}
}

// errNoSignedApp is signedApp for a daemon that trusts no app.
func errNoSignedApp(why string) func(appsig.Token) error {
	err := fmt.Errorf("%w: %s", appsig.ErrNotTheApp, why)
	return func(appsig.Token) error { return err }
}
