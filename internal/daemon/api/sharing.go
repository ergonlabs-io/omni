package api

import (
	"encoding/json"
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
	// Key is the fingerprint of its pinned identity key.
	Key string
	// Remote is what its pin lets it do as a remote client here. A device with none
	// isn't one this device's person drives sessions from.
	Remote []string
}

// scoped says this connection sees only what sharing gives it: a named client, or a
// paired device over the relay. Everything else is the owner's.
func (c *conn) scoped() bool { return c != nil && (c.sharingName != "" || c.remote != nil) }

// audience says which sharing entries name this connection.
//
// A named client is its client: entry. A paired device is any of the person's own
// devices, my-devices, and the peer: entry bound to its pinned key: never one by its
// name alone, which a device paired again could have. A device only gets this far if
// its pin lets it drive sessions here, which is what makes it one of the person's own.
func (c *conn) audience() func(event.SharingEntry) bool {
	switch {
	case c == nil:
	case c.sharingName != "":
		want := sharingClientPrefix + c.sharingName
		return func(e event.SharingEntry) bool { return e.Audience == want }
	case c.remote != nil && c.remote.Key != "":
		key := c.remote.Key
		return func(e event.SharingEntry) bool {
			return e.Audience == "my-devices" || (strings.HasPrefix(e.Audience, remoteClientPrefix) && e.Key == key)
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
	return c.stillCurrent(grant) && slices.Contains(sharingGrants(c.sharingLevel(id)), grant)
}

// sharedMethod confines broad protocol grants to methods with a reviewed session
// boundary. A new x-grant method stays refused until its scope has been reviewed.
func sharedMethod(name string) bool {
	switch name {
	case "session.create", "session.fork", "session.revert", "session.killWriter", "session.get", "session.read", "session.subscribe", "session.submit", "session.interrupt", "session.compact", "session.stop", "session.resume", "session.cancel", "session.rename", "session.todo", "session.checkpoints", "approval.list", "approval.decide":
		return true
	}
	return false
}
func (c *conn) sharingAuthorize(m method, raw json.RawMessage) error {
	// Before hello there is only hello, which says who a named client is; a paired
	// device is known from the start.
	if !c.scoped() || !c.ready {
		return nil
	}
	why := "not_shared"
	denied := func() error {
		c.remoteRefused(m.name, why)
		return fail(rpcServerError, CodeNotPermitted, "this client is not permitted to make this call")
	}
	if c.remote != nil && !slices.Contains(c.remote.Grants, m.grant) {
		why = "no_grant" // the device's pin doesn't allow it at all
		return denied()
	}
	if !c.stillCurrent(m.grant) {
		return denied()
	}
	switch m.name {
	case "approval.authenticate":
		return c.noToken() // said in words, as a person at the other device must go to a terminal here
	case "session.list", "daemon.watch", "daemon.unwatch", "session.unsubscribe", "session.resolve":
		// session.resolve answers only for a session this client may see
		// (sessionResolve), the same way for one it may not as for none.
		if m.grant != grantObserve {
			return denied()
		}
		return nil
	case "approval.list":
		// With no session it lists each one this client may answer for, and only those.
		var p struct {
			SessionID event.SessionID `json:"sessionId"`
		}
		if json.Unmarshal(raw, &p) == nil && p.SessionID == "" {
			return nil
		}
	}
	if m.name == "session.create" {
		var p CreateSessionParams
		if m.grant != grantManage || json.Unmarshal(raw, &p) != nil || p.ProjectID == "" || p.Path != "" || c.projectSharingLevel(p.ProjectID) != "control" {
			return denied()
		}
		return nil
	}
	if !sharedMethod(m.name) {
		return denied()
	}
	var p struct {
		SessionID event.SessionID `json:"sessionId"`
	}
	if json.Unmarshal(raw, &p) != nil || p.SessionID == "" {
		return denied()
	}
	if m.name == "session.fork" {
		var fork ForkParams
		if json.Unmarshal(raw, &fork) != nil || fork.Path != "" {
			return denied()
		}
		sum, err := c.s.sums.latest(c.ctx, p.SessionID)
		if err != nil || c.projectSharingLevel(sum.meta.ProjectID) != "control" {
			return denied()
		}
	}
	// Nonexistent and unshared guessed IDs have the same response.
	if !c.sessionMay(p.SessionID, m.grant) {
		return denied()
	}
	if m.name == "session.cancel" || m.name == "session.stop" {
		sums, err := c.s.sums.all(c.ctx)
		if err != nil {
			return denied()
		}
		descendants := map[event.SessionID]bool{p.SessionID: true}
		for changed := true; changed; {
			changed = false
			for _, sum := range sums {
				if sum.meta.Parent != nil && descendants[sum.meta.Parent.Session] && !descendants[sum.meta.ID] {
					if !c.sessionMay(sum.meta.ID, grantManage) {
						return denied()
					}
					descendants[sum.meta.ID] = true
					changed = true
				}
			}
		}
	}
	// Prompt is deliberately broader in the legacy API. A chat sharing level may
	// submit messages only; stopping or changing a run requires control.
	if m.grant == grantPrompt && m.name != "session.submit" && c.sharingLevel(p.SessionID) != "control" {
		return denied()
	}
	return nil
}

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
		var was *event.SharingEntry
		for i := range previous {
			if previous[i].Audience == e.Audience {
				was = &previous[i]
			}
		}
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
			if !fresh {
				break
			}
			key, err := s.sharingPeerKey(strings.TrimPrefix(e.Audience, remoteClientPrefix))
			if err != nil {
				return nil, err
			}
			if was != nil && was.Key != key {
				return nil, invalidParams("%s was shared with a device that is no longer paired under that name: take the entry out, then add it again to share with the one paired now", e.Audience)
			}
			e.Key = key
		default:
			return nil, invalidParams("unknown sharing audience %q", e.Audience)
		}
		out = append(out, e)
	}
	return out, nil
}

// checkSharing checks a sharing list about to be written over previous, by any
// path. An entry may lack the key bindSharing gives it (one written by hand, which
// then matches no device), but never carry another.
func (s *Server) checkSharing(entries, previous []event.SharingEntry) error {
	bound, err := s.bindSharing(entries, previous)
	if err != nil {
		return err
	}
	for i, e := range entries {
		if e.Key != "" && e.Key != bound[i].Key {
			return invalidParams("%s: a sharing entry's key is the daemon's to write, from the device's pin", e.Audience)
		}
	}
	return nil
}

// sharingPeerKey is the key a peer: entry for name is bound to, or why there is none.
func (s *Server) sharingPeerKey(name string) (string, error) {
	if s.cfg.SharingPeer == nil {
		return "", invalidParams("unknown sharing audience %q", remoteClientPrefix+name)
	}
	peer, err := s.cfg.SharingPeer(name)
	switch {
	case err != nil:
		return "", err
	case !peer.Found:
		return "", invalidParams("unknown sharing audience %q: no paired device has that name", remoteClientPrefix+name)
	case !peer.Live || peer.Key == "":
		return "", invalidParams("%s%s: its pairing was revoked or has run out", remoteClientPrefix, name)
	case len(RemoteGrants(peer.Remote)) == 0:
		return "", invalidParams("%s%s isn't allowed remote control here, so it may be another person's device, and sharing with another person's peer isn't available yet. If it is one of yours, allow it first: omni peers allow %s attach", remoteClientPrefix, name, name)
	}
	return peer.Key, nil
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
	next, err := c.s.bindSharing(p.Entries, previous)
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

func (c *call) sharedInput(l *live, id event.ItemID, in Input) (event.Item, error) {
	item := userMessage(id, in)
	if c.c.sharingName != "" {
		if err := l.w.SetTaint(c.ctx, event.Taint{Reason: "message from shared client", Source: c.c.identity, By: event.TaintPeer}); err != nil {
			return event.Item{}, err
		}
		msg := item.Body.(event.UserMessage)
		msg.Source = event.SourcePeer
		item.Body = msg
	}
	return item, nil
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
