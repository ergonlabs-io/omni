package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// sharingGrants uses the protocol's grants; sharing never confers a daemon grant.
func sharingGrants(level string) []string {
	switch level {
	case "view":
		return []string{grantObserve}
	case "chat":
		return []string{grantObserve, grantPrompt}
	case "control":
		return []string{grantObserve, grantPrompt, grantManage, grantApproval}
	}
	return nil
}

// SharingPeer is a paired device as a peer: sharing entry sees it.
type SharingPeer struct {
	Found bool
	// Live is a pin that isn't revoked, replaced or run out.
	Live bool
	// Own says this device's person marked it as one of their own devices.
	Own bool
	// Key is the fingerprint of its pinned identity key.
	Key string
	// PriorKeys are the keys its pin succeeded, by verified succession.
	PriorKeys []string
	// Remote is what its pin lets it do as a remote client here.
	Remote []string
}

// scoped says this connection sees only what sharing gives it: a named client, or a
// paired device over the relay. Everything else is the owner's.
func (c *conn) scoped() bool { return c != nil && (c.sharingName != "" || c.remote != nil) }

// shareable says sharing can name this connection at all: a named client, or a
// paired device marked as the person's own, with a pinned key.
func (c *conn) shareable() bool {
	return c != nil && (c.sharingName != "" || (c.remote != nil && c.remote.Own && c.remote.Key != ""))
}

// audience says which sharing entries name this connection.
//
// A named client is its client: entry. A paired device marked as the person's own
// (omni peers mine) is my-devices, and the peer: entry bound to its pinned key or a
// key that key succeeded: never one by its name alone, which a device paired again
// could have. A device not marked as theirs matches nothing: sharing with another
// person's peer isn't available.
func (c *conn) audience() func(event.SharingEntry) bool {
	switch {
	case c == nil:
	case c.sharingName != "":
		want := sharingClientPrefix + c.sharingName
		return func(e event.SharingEntry) bool { return e.Audience == want }
	case c.shareable():
		keys := append([]string{c.remote.Key}, c.remote.PriorKeys...)
		return func(e event.SharingEntry) bool {
			return e.Audience == "my-devices" || (strings.HasPrefix(e.Audience, remoteClientPrefix) && e.Key != "" && slices.Contains(keys, e.Key))
		}
	}
	return func(event.SharingEntry) bool { return false }
}

// stillCurrent says what this connection came in on still holds for grant: a named
// client's credential, or a paired device's pin. The pin's liveness is the link's to
// check, at every part in and out and every call (remoteStillMay); here it is the
// grants the stream opened with, which a change to cuts the stream.
func (c *conn) stillCurrent(grant string) bool {
	switch {
	case c.ctx.Err() != nil:
		return false
	case c.sharingName != "":
		return c.s.cfg.SharingClients.current(c.sharingName, c.sharingHash)
	case c.remote != nil:
		return slices.Contains(c.remote.Grants, grant)
	}
	return true
}

func (c *conn) sharingLevel(id event.SessionID) string {
	if !c.scoped() {
		return ""
	}
	return c.s.sharingLevel(c.ctx, c.audience(), id)
}

// sessionMay says this connection may use grant on a session. A scoped one needs the
// sharing level to give it, and a paired device its pin too.
func (c *conn) sessionMay(id event.SessionID, grant string) bool {
	if !c.scoped() {
		return true
	}
	return c.s.sharingSettled(c.ctx) && c.stillCurrent(grant) && slices.Contains(sharingGrants(c.sharingLevel(id)), grant)
}

// scope is what a named client or a paired device needs for a call to a method to
// get through. The owner's connection isn't scoped: its grants alone decide.
type scope int

const (
	// scopeOwner, the default, is never a named client's or a paired device's. A
	// new method stays refused to them until its scope has been reviewed.
	scopeOwner scope = iota
	// scopeListing answers only with what the client may see, so any scoped
	// client may call it. Its grant is observe.
	scopeListing
	// scopeInSession needs params.sessionId, shared with the client at a level that
	// gives the method's grant. Nonexistent and unshared IDs get the same refusal.
	scopeInSession
	// scopeInProject needs params.projectId, shared with the client at control, and
	// no path. Its grant is manage.
	scopeInProject
)

// listing marks a method any scoped client may call: see scopeListing.
func listing(m method) method {
	m.scope = scopeListing
	return m
}

// shared marks a method a scoped client may call on a session shared with it.
func shared(m method) method {
	m.scope = scopeInSession
	return m
}

// sharedToControl marks a method a scoped client may call only on a session shared
// with it at control. Prompt is deliberately broader in the legacy API: a chat
// level may submit messages only, while stopping or changing a run takes control,
// and from a paired device the manage grant in its pin too.
func sharedToControl(m method) method {
	m.scope = scopeInSession
	m.control = true
	return m
}

// anySession marks a shared method that, with no session, answers for each one the
// client may answer for, and only those.
func anySession(m method) method {
	m.anySession = true
	return m
}

// inSharedProject marks a method a scoped client may call in a project shared with
// it at control: see scopeInProject.
func inSharedProject(m method) method {
	m.scope = scopeInProject
	return m
}

// scopeChecked adds a check a scoped call has to pass after its scope's: see
// method.scopeCheck.
func scopeChecked(m method, check func(*conn, string, json.RawMessage) error) method {
	m.scopeCheck = check
	return m
}

// sharingChange marks a method that can change who sees what: see
// method.changesSharing.
func sharingChange(m method) method {
	m.changesSharing = true
	return m
}

// checkScope panics on a scope that a method's grant contradicts, when the table is
// built, so the checks that would otherwise run on each call never have to.
func checkScope(m method) {
	switch {
	case m.scope == scopeListing && m.grant != grantObserve:
		panic(m.name + ": a listing method takes the observe grant")
	case m.scope == scopeInProject && m.grant != grantManage:
		panic(m.name + ": a project method takes the manage grant")
	case (m.control || m.anySession) && m.scope != scopeInSession:
		panic(m.name + ": only a session method can need control or take no session")
	}
}

// sharingAuthorize is a scoped client's check of a call against its method's scope
// and the sharing in force now. A paired device's grants are scopeChecked twice more, in
// dispatch: against what its stream opened with and against its pin as it is now.
func (c *conn) sharingAuthorize(m method, raw json.RawMessage) error {
	// Before hello there is only hello, which says who a named client is; a paired
	// device is known from the start.
	if !c.scoped() || !c.ready {
		return nil
	}
	if c.remote != nil && !slices.Contains(c.remote.Grants, m.grant) {
		return c.notShared(m.name, "no_grant") // the device's pin doesn't allow it at all
	}
	if !c.stillCurrent(m.grant) {
		return c.notShared(m.name, "not_shared")
	}
	switch m.scope {
	case scopeOwner:
		if m.scopeCheck != nil {
			if err := m.scopeCheck(c, m.name, raw); err != nil {
				return err
			}
		}
		return c.notShared(m.name, "not_shared")
	case scopeListing:
		return nil
	case scopeInProject:
		var p struct {
			ProjectID event.ProjectID `json:"projectId"`
			Path      string          `json:"path"`
		}
		if json.Unmarshal(raw, &p) != nil || p.ProjectID == "" || p.Path != "" || c.projectSharingLevel(p.ProjectID) != "control" {
			return c.notShared(m.name, "not_shared")
		}
	case scopeInSession:
		var p struct {
			SessionID event.SessionID `json:"sessionId"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return c.notShared(m.name, "not_shared")
		}
		if p.SessionID == "" {
			if m.anySession {
				return nil
			}
			return c.notShared(m.name, "not_shared")
		}
		if !c.sessionMay(p.SessionID, m.grant) {
			return c.notShared(m.name, "not_shared")
		}
		if m.control {
			if c.sharingLevel(p.SessionID) != "control" {
				return c.notShared(m.name, "not_shared")
			}
			if c.remote != nil && !slices.Contains(c.remote.Grants, grantManage) {
				return c.notShared(m.name, "no_grant")
			}
		}
	}
	if m.scopeCheck != nil {
		return m.scopeCheck(c, m.name, raw)
	}
	return nil
}

// notShared refuses a scoped client's call, and logs it for a paired device.
func (c *conn) notShared(method, why string) error {
	c.remoteRefused(method, why)
	return fail(rpcServerError, CodeNotPermitted, "this client is not permitted to make this call")
}

// forkMay lets a scoped client fork a session only in place, and only in a project
// shared with it at control, where it could have started one.
func (c *conn) forkMay(method string, raw json.RawMessage) error {
	var p ForkParams
	if json.Unmarshal(raw, &p) != nil || p.Path != "" {
		return c.notShared(method, "not_shared")
	}
	sum, err := c.s.sums.latest(c.ctx, p.SessionID)
	if err != nil || c.projectSharingLevel(sum.meta.ProjectID) != "control" {
		return c.notShared(method, "not_shared")
	}
	return nil
}

// treeMay lets a scoped client cancel or stop a session only if it may manage every
// session below it too, since the call reaches them all.
func (c *conn) treeMay(method string, raw json.RawMessage) error {
	var p struct {
		SessionID event.SessionID `json:"sessionId"`
	}
	refused := func() error { return c.notShared(method, "not_shared") }
	if json.Unmarshal(raw, &p) != nil {
		return refused()
	}
	sums, err := c.s.sums.all(c.ctx)
	if err != nil {
		return refused()
	}
	metas := make([]event.SessionMeta, 0, len(sums))
	top := -1
	for _, sum := range sums {
		if sum.meta.ID == p.SessionID {
			top = len(metas)
		}
		metas = append(metas, sum.meta)
	}
	if top < 0 {
		return refused()
	}
	for _, m := range subtree(metas[top], metas)[1:] {
		if !c.sessionMay(m.ID, grantManage) {
			return refused()
		}
	}
	return nil
}

// authenticateRefused is approval.authenticate's refusal to a scoped client, said in
// words, as a person at the other device must go to a terminal here.
func (c *conn) authenticateRefused(string, json.RawMessage) error { return c.noToken() }

// bindSharing checks a sharing list that is to replace previous, and returns it as
// it is to be written. Only an entry that adds an audience or changes its level has
// to resolve now: one already there may name a client revoked since, which leaves it
// stale, not an error.
//
// A peer: entry is bound to the pinned key of the device it names when it is added,
// and keeps that key while it stays: a key a client sends is never taken. Only a
// device that this one's person lets drive sessions here (omni peers allow) can be
// named. Any other paired device may be another person's, and sharing with another
// person's peer stays off until the observe grant and the peer crypto review are done.
func (s *Server) bindSharing(entries, previous []event.SharingEntry) ([]event.SharingEntry, error) {
	if err := config.CheckSharing(entries); err != nil {
		return nil, err
	}
	out := make([]event.SharingEntry, 0, len(entries))
	for _, e := range entries {
		was := previousEntry(previous, e.Audience)
		fresh := was == nil || was.Level != e.Level
		e.Key = ""
		if was != nil {
			e.Key = was.Key
		}
		switch {
		case e.Audience == "my-devices":
		case strings.HasPrefix(e.Audience, sharingClientPrefix):
			if !fresh {
				break
			}
			known, err := s.cfg.SharingClients.known(strings.TrimPrefix(e.Audience, sharingClientPrefix))
			if err != nil {
				return nil, err
			}
			if !known {
				return nil, invalidParams("unknown sharing audience %q", e.Audience)
			}
		case strings.HasPrefix(e.Audience, remoteClientPrefix):
			name := strings.TrimPrefix(e.Audience, remoteClientPrefix)
			if !fresh {
				// An entry that stays follows its device to a key it rotated to, by a
				// verified succession: the pin's prior keys.
				if was.Key != "" && s.cfg.SharingPeer != nil {
					if peer, err := s.cfg.SharingPeer(name); err == nil && peer.Found && peer.Key != "" && peer.holds(was.Key) {
						e.Key = peer.Key
					}
				}
				break
			}
			peer, err := s.sharingPeer(name)
			if err != nil {
				return nil, err
			}
			switch {
			case was != nil && was.Key == "":
				return nil, invalidParams("%s was written without a device key, so it reaches no device: take the entry out, then add it again", e.Audience)
			case was != nil && !peer.holds(was.Key):
				return nil, invalidParams("%s was shared with a device that is no longer paired under that name: take the entry out, then add it again to share with the one paired now", e.Audience)
			}
			e.Key = peer.Key
		default:
			return nil, invalidParams("unknown sharing audience %q", e.Audience)
		}
		out = append(out, e)
	}
	return out, nil
}

func previousEntry(previous []event.SharingEntry, audience string) *event.SharingEntry {
	for i := range previous {
		if previous[i].Audience == audience {
			return &previous[i]
		}
	}
	return nil
}

// holds says key is this device's: its pinned key, or one its pin succeeded.
func (p SharingPeer) holds(key string) bool {
	return key != "" && (key == p.Key || slices.Contains(p.PriorKeys, key))
}

// checkSharing checks a sharing list about to be written over previous, by any
// path. An entry may lack the key bindSharing gives it (one written by hand, which
// then matches no device), or keep the one it had, but never carry another.
func (s *Server) checkSharing(entries, previous []event.SharingEntry) error {
	bound, err := s.bindSharing(entries, previous)
	if err != nil {
		return err
	}
	for i, e := range entries {
		was := previousEntry(previous, e.Audience)
		if e.Key != "" && e.Key != bound[i].Key && (was == nil || e.Key != was.Key) {
			return invalidParams("%s: a sharing entry's key is the daemon's to write, from the device's pin", e.Audience)
		}
	}
	return nil
}

// sharingPeer is the paired device a fresh peer: entry for name names, or why it
// can't be named.
func (s *Server) sharingPeer(name string) (SharingPeer, error) {
	if s.cfg.SharingPeer == nil {
		return SharingPeer{}, invalidParams("unknown sharing audience %q", remoteClientPrefix+name)
	}
	peer, err := s.cfg.SharingPeer(name)
	switch {
	case err != nil:
		return SharingPeer{}, err
	case !peer.Found:
		return SharingPeer{}, invalidParams("unknown sharing audience %q: no paired device has that name", remoteClientPrefix+name)
	case !peer.Live || peer.Key == "":
		return SharingPeer{}, invalidParams("%s%s: its pairing was revoked or has run out", remoteClientPrefix, name)
	case !peer.Own:
		return SharingPeer{}, invalidParams("%s%s isn't marked as one of your own devices, so it may be another person's, and sharing with another person's peer isn't available yet. If it is yours, mark it first: omni peers mine %s", remoteClientPrefix, name, name)
	}
	return peer, nil
}

// SharingNote is a sharing entry that reaches nobody now, for the owner to see.
type SharingNote struct {
	// ProjectID is the project whose list holds it, or empty for a session's own.
	ProjectID event.ProjectID `json:"projectId,omitempty"`
	// SessionID is the session whose own list holds it, or empty for a project's.
	SessionID event.SessionID `json:"sessionId,omitempty"`
	Audience  string          `json:"audience"`
	// Problem is a code: unkeyed (a peer: entry written without a device key),
	// stale (its device is no longer paired under that name, or not with that key),
	// not_yours (its device isn't marked as the person's own), or revoked (a named
	// client revoked since, or a device's pairing revoked or run out).
	Problem string `json:"problem"`
}

// sharingNotes says which entries of a list reach nobody now. A lookup that fails
// says nothing: this is advice, not a check.
func (s *Server) sharingNotes(entries []event.SharingEntry) []SharingNote {
	var out []SharingNote
	for _, e := range entries {
		problem := ""
		switch {
		case strings.HasPrefix(e.Audience, sharingClientPrefix):
			if known, err := s.cfg.SharingClients.known(strings.TrimPrefix(e.Audience, sharingClientPrefix)); err == nil && !known {
				problem = "revoked"
			}
		case strings.HasPrefix(e.Audience, remoteClientPrefix):
			if e.Key == "" {
				problem = "unkeyed"
				break
			}
			if s.cfg.SharingPeer == nil {
				break
			}
			peer, err := s.cfg.SharingPeer(strings.TrimPrefix(e.Audience, remoteClientPrefix))
			switch {
			case err != nil:
			case !peer.Found || !peer.holds(e.Key):
				problem = "stale"
			case !peer.Live:
				problem = "revoked"
			case !peer.Own:
				problem = "not_yours"
			}
		}
		if problem != "" {
			out = append(out, SharingNote{Audience: e.Audience, Problem: problem})
		}
	}
	return out
}

// cutSharingClients fails closed on policy changes, discarding queued snapshots
// and closing open subscriptions too. Reconnection re-evaluates every grant.
func (s *Server) cutSharingClients() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		if !c.scoped() {
			continue
		}
		// A paired device is told why, so its person knows to connect again. That goes
		// first: the cancel closes the stream too, with no reason of its own.
		if r, ok := c.t.(interface{ CloseWith(string) }); ok {
			r.CloseWith(RemoteWhySharingChanged)
		}
		c.cancel()
		c.t.Close()
	}
}

// RemoteWhySharingChanged is a paired device's stream cut because what is shared
// with it may have changed.
const RemoteWhySharingChanged = "sharing_changed"

type SessionSharingParams struct {
	SessionID   event.SessionID      `json:"sessionId"`
	Entries     []event.SharingEntry `json:"entries"`
	Inherit     bool                 `json:"inherit,omitempty"`
	Confirm     bool                 `json:"confirm,omitempty"`
	ClientMsgID string               `json:"clientMsgId"`
}

func (c *call) sessionSharing(p SessionSharingParams) (SeqResult, error) {
	if err := config.CheckSharing(p.Entries); err != nil {
		return SeqResult{}, err
	}
	if p.Inherit && len(p.Entries) > 0 {
		return SeqResult{}, invalidParams("inherit cannot have entries")
	}
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return SeqResult{}, err
	}
	sum, err := c.s.sums.latest(c.ctx, p.SessionID)
	if err != nil {
		return SeqResult{}, err
	}
	// Restoring inheritance can expose the project to more people too.
	previous := []event.SharingEntry{}
	if sum.fold.sharing != nil {
		previous = sum.fold.sharing.Entries
	} else {
		previous, err = c.projectSharing(sum.meta.ProjectID)
		if err != nil {
			return SeqResult{}, err
		}
	}
	// Keys carry over only from the session's own list. Entries written while it
	// inherits are its first, and bind to the devices paired now, never to a key the
	// project's list may hold for a device gone since.
	var own []event.SharingEntry
	if sum.fold.sharing != nil {
		own = sum.fold.sharing.Entries
	}
	next, err := c.s.bindSharing(p.Entries, own)
	if err != nil {
		return SeqResult{}, err
	}
	if p.Inherit {
		next, err = c.projectSharing(sum.meta.ProjectID)
		if err != nil {
			return SeqResult{}, err
		}
		// What the project has stays bound as it is.
		if next, err = c.s.bindSharing(next, next); err != nil {
			return SeqResult{}, err
		}
	}
	var loosened []config.Loosening
	for _, n := range next {
		old := ""
		for _, o := range previous {
			if o.Audience == n.Audience {
				old = o.Level
			}
		}
		if config.SharingRank(n.Level) > config.SharingRank(old) {
			loosened = append(loosened, config.Loosening{Path: "sharing." + n.Audience, From: old, To: n.Level})
		}
	}
	if len(loosened) > 0 && !p.Confirm {
		return SeqResult{}, ConfirmationRequired(loosened)
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return SeqResult{}, err
	}
	defer c.s.hub.done(l)
	seq, err := l.w.once(c.ctx, event.Item{ID: itemIDFor(key), Body: event.Sharing{Action: "override", By: c.c.identity, Entries: overrideEntries(p.Inherit, next), Inherit: p.Inherit}}, guardNone)
	if err == nil {
		c.s.sharingChanged()
	}
	return SeqResult{Seq: seq}, err
}

// overrideEntries is what a session's override records: the bound list, or none
// for inherit.
func overrideEntries(inherit bool, bound []event.SharingEntry) []event.SharingEntry {
	if inherit {
		return nil
	}
	return bound
}

func (c *call) projectSharing(id event.ProjectID) ([]event.SharingEntry, error) {
	if id == "" {
		return nil, nil
	}
	p, err := c.s.cfg.Projects.GetProject(id)
	if err != nil {
		return nil, err
	}
	ps, err := config.ParseProjectSettings(p.Settings)
	if err != nil {
		return nil, err
	}
	return ps.Sharing(), nil
}

// changeProjectSettings validates audiences inside the actual write callback, so
// set, unset and replace all share the same checks and confirmation path.
func (c *call) changeProjectSettings(pc ProjectConfig, ref ProjectConfigRef, method string, rev *int64, confirm bool, change func(string) (string, error)) (ProjectConfigWriteResult, error) {
	changed := false
	out, err := pc.WriteProjectConfig(ref, c.c.identity, method, rev, confirm, func(old string) (string, error) {
		text, err := change(old)
		if err != nil {
			return "", err
		}
		ps, err := config.ParseProjectSettings(text)
		if err != nil {
			return "", err
		}
		was, _ := config.ParseProjectSettings(old)
		if slices.Equal(was.Sharing(), ps.Sharing()) {
			return text, nil
		}
		// Entries already there may name a client revoked since; only what this
		// write adds or raises has to resolve. peer: entries get their keys here.
		bound, err := c.s.bindSharing(ps.Sharing(), was.Sharing())
		if err != nil {
			return "", err
		}
		if !slices.Equal(bound, ps.Sharing()) {
			if text, err = config.SetProjectSharing(text, bound); err != nil {
				return "", err
			}
		}
		changed = !slices.Equal(was.Sharing(), bound)
		return text, nil
	})
	if err == nil && changed {
		c.s.sharingChanged()
	}
	return out, err
}

func (c *conn) projectSharingLevel(id event.ProjectID) string {
	if id == "" || !c.scoped() {
		return ""
	}
	return c.s.projectList(id, c.s.sharingGen()).level(c.audience())
}

// taints says this client's words are outside content: a named client's, or a
// paired device's not marked as the person's own.
func (c *conn) taints() bool { return c.scoped() && !c.ownDevice() }

// sharedInput is a client's message as the session's log takes it. Only the person's
// own words are the person's (event.SourceHuman): a named client's, a paired device's
// not marked as theirs, and a program's that a session started are a peer's, and
// taint the session first, as another session's message does. A peer's message
// can't cut in or lift a stop (event.UserMessage.Now), isn't what omni's browser may
// type, and doesn't start the mail hop count again.
func (c *call) sharedInput(l *live, id event.ItemID, in Input) (event.Item, error) {
	item := userMessage(id, in)
	taint, err := c.inputTaint()
	if err != nil || taint == nil {
		return item, err
	}
	if err := l.w.SetTaint(c.ctx, *taint); err != nil {
		return event.Item{}, err
	}
	msg := item.Body.(event.UserMessage)
	msg.Source = event.SourcePeer
	item.Body = msg
	return item, nil
}

// inputTaint is the mark a message from this client puts on the session, or nil for
// the person's own. A client on this device's socket is the person's unless a session
// reaches it (sessionsReach): an agent's command, or what one left behind, would
// otherwise speak as the person, and pass on a tainted session's words untainted. Any
// session may have started it, a native one's commands all being the daemon's, so the
// message taints whether or not that session was tainted. When the daemon can't tell,
// the message is refused rather than taken as the person's or marked for good.
func (c *call) inputTaint() (*event.Taint, error) { return c.inputTaintOf("message") }

// inputTaintOf is inputTaint for what a client sends a session (a message, a task's
// input, a form's answer), named for the mark and the refusal. It only ever adds a
// mark: what it says is the person's goes in as it would have anyway.
//
// A refusal because the daemon can't tell has reasonCode caller_unknown. Who
// connected is read once, as the connection arrives, so sending again on the same
// connection can fail the same way, and a client has to connect again.
func (c *call) inputTaintOf(what string) (*event.Taint, error) {
	if c.c.taints() {
		return &event.Taint{Reason: what + " from shared client", Source: c.c.identity, By: event.TaintPeer, Via: event.TaintViaMessage}, nil
	}
	if c.c.scoped() {
		return nil, nil // a paired device marked as the person's own
	}
	why, err := c.sessionReach()
	if err != nil {
		c.s.logf("api: %s from process %d refused: %v", what, c.c.reachPid(), err)
		e := fail(rpcServerError, CodeNotPermitted, "omni couldn't check which program this %s came from, so it didn't go in. Send it again.", what)
		e.Data.ReasonCode = callerUnknown
		return nil, e
	}
	if why == "" {
		return nil, nil
	}
	return &event.Taint{Reason: "a " + what + " from a program a session started", Source: fmt.Sprintf("process %d: %s", c.c.reachPid(), why), By: event.TaintPeer, Via: event.TaintViaMessage}, nil
}

// callerUnknown is the reasonCode of that refusal.
const callerUnknown = "caller_unknown"

// markInput puts on the session at l the mark what this client sends it carries,
// before it goes in (inputTaintOf). It can refuse, never let anything through.
func (c *call) markInput(l *live, what string) error {
	taint, err := c.inputTaintOf(what)
	if err != nil || taint == nil {
		return err
	}
	return l.w.SetTaint(c.ctx, *taint)
}

// The hello grant list is a ceiling across the client's current project/session
// scopes. Every subsequent call still checks the particular session and method.
func (c *conn) currentSharingGrants() []string {
	level := "view" // discovery itself is permitted, with an empty scoped result
	raise := func(wanted string) {
		if config.SharingRank(wanted) > config.SharingRank(level) {
			level = wanted
		}
	}
	if c.s.cfg.Projects != nil {
		cursor := ""
		seen := map[string]bool{}
		for {
			projects, next, err := c.s.cfg.Projects.ListProjects(1000, cursor)
			if err != nil {
				break
			}
			for _, p := range projects {
				raise(c.projectSharingLevel(p.ID))
			}
			if next == "" || seen[next] {
				break
			}
			seen[next] = true
			cursor = next
		}
	}
	if sums, err := c.s.sums.all(c.ctx); err == nil {
		for _, sum := range sums {
			raise(c.sharingLevel(sum.meta.ID))
		}
	}
	return sharingGrants(level)
}
