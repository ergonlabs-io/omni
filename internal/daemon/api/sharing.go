package api

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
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

func (c *conn) sharingLevel(id event.SessionID) string {
	if c.sharingName == "" {
		return ""
	}
	sum, err := c.s.sums.latest(c.ctx, id)
	if err != nil {
		return ""
	}
	var entries []event.SharingEntry
	if sum.fold.sharing != nil {
		entries = sum.fold.sharing.Entries
	} else if sum.meta.ProjectID != "" && c.s.cfg.Projects != nil {
		p, err := c.s.cfg.Projects.GetProject(sum.meta.ProjectID)
		if err != nil {
			return ""
		}
		ps, err := config.ParseProjectSettings(p.Settings)
		if err != nil {
			return ""
		}
		entries = ps.Sharing()
	}
	if config.CheckSharing(entries) != nil {
		return ""
	}
	for _, e := range entries {
		if e.Audience == "client:"+c.sharingName {
			return e.Level
		}
	}
	return ""
}
func (c *conn) sessionMay(id event.SessionID, grant string) bool {
	if c == nil || c.sharingName == "" {
		return true
	}
	return c.ctx.Err() == nil && c.s.cfg.SharingClients.current(c.sharingName, c.sharingHash) && slices.Contains(sharingGrants(c.sharingLevel(id)), grant)
}

// sharedMethod confines broad protocol grants to methods with a reviewed session
// boundary. A new x-grant method stays refused until its scope has been reviewed.
func sharedMethod(name string) bool {
	switch name {
	case "session.create", "session.fork", "session.revert", "session.killWriter", "session.get", "session.read", "session.subscribe", "session.submit", "session.interrupt", "session.compact", "session.stop", "session.resume", "session.cancel", "session.rename", "session.todo", "session.checkpoints", "session.grantFolder", "session.grantNetwork", "session.grantGitWrite", "approval.list", "approval.decide":
		return true
	}
	return false
}
func (c *conn) sharingAuthorize(m method, raw json.RawMessage) error {
	if c.sharingName == "" {
		return nil
	}
	denied := func() error {
		return fail(rpcServerError, CodeNotPermitted, "this client is not permitted to make this call")
	}
	if c.ctx.Err() != nil || !c.s.cfg.SharingClients.current(c.sharingName, c.sharingHash) {
		return denied()
	}
	switch m.name {
	case "session.list", "daemon.watch", "daemon.unwatch", "session.unsubscribe":
		if m.grant != grantObserve {
			return denied()
		}
		return nil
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

func (s *Server) checkSharing(entries []event.SharingEntry) error {
	if err := config.CheckSharing(entries); err != nil {
		return err
	}
	for _, e := range entries {
		if e.Audience == "my-devices" {
			continue
		}
		if name, ok := strings.CutPrefix(e.Audience, "client:"); ok {
			known, err := s.cfg.SharingClients.known(name)
			if err != nil {
				return err
			}
			if known {
				continue
			}
		} else if name, ok := strings.CutPrefix(e.Audience, "peer:"); ok && s.cfg.SharingPeerKnown != nil {
			known, err := s.cfg.SharingPeerKnown(name)
			if err != nil {
				return err
			}
			if known {
				continue
			}
		}
		return invalidParams("unknown sharing audience %q", e.Audience)
	}
	return nil
}

// cutSharingClients fails closed on policy changes, discarding queued snapshots
// and closing open subscriptions too. Reconnection re-evaluates every grant.
func (s *Server) cutSharingClients() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		if c.sharingName != "" {
			c.cancel()
			c.t.Close()
		}
	}
}

type SessionSharingParams struct {
	SessionID   event.SessionID      `json:"sessionId"`
	Entries     []event.SharingEntry `json:"entries"`
	Inherit     bool                 `json:"inherit,omitempty"`
	Confirm     bool                 `json:"confirm,omitempty"`
	ClientMsgID string               `json:"clientMsgId"`
}

func (c *call) sessionSharing(p SessionSharingParams) (SeqResult, error) {
	if err := c.s.checkSharing(p.Entries); err != nil {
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
	next := p.Entries
	if p.Inherit {
		next, err = c.projectSharing(sum.meta.ProjectID)
		if err != nil {
			return SeqResult{}, err
		}
		if err := c.s.checkSharing(next); err != nil {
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
	seq, err := l.w.once(c.ctx, event.Item{ID: itemIDFor(key), Body: event.Sharing{Action: "override", By: c.c.identity, Entries: p.Entries, Inherit: p.Inherit}}, guardNone)
	if err == nil {
		c.s.cutSharingClients()
	}
	return SeqResult{Seq: seq}, err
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
		changed = !reflect.DeepEqual(was.Sharing(), ps.Sharing())
		if changed {
			// Entries already there may name a client revoked since; only what this
			// write adds or raises has to resolve.
			if err := config.CheckSharing(ps.Sharing()); err != nil {
				return "", err
			}
			var fresh []event.SharingEntry
			for _, e := range ps.Sharing() {
				if !slices.Contains(was.Sharing(), e) {
					fresh = append(fresh, e)
				}
			}
			if err := c.s.checkSharing(fresh); err != nil {
				return "", err
			}
		}
		return text, nil
	})
	if err == nil && changed {
		c.s.cutSharingClients()
	}
	return out, err
}

func (c *conn) shownSession(s Session) Session {
	// No connection is the daemon's own sweep, which has no client to scope to.
	if c == nil {
		return s
	}
	if c.sharingName != "" {
		known := c.s.knownSecrets()
		s.Name, _ = tools.RedactOutbound(s.Name, known)
		s.Title.Text, _ = tools.RedactOutbound(s.Title.Text, known)
	}

	if c.sharingName != "" && s.Parent != nil && !c.sessionMay(s.Parent.Session, grantObserve) {
		s.Parent = nil
	}
	return s
}

// redactShared applies the established outbound secret rules to strings, keeping
// the event's JSON shape. An undecodable item is withheld, never passed through.
func (c *conn) redactShared(item event.Item) event.Item {
	raw, err := json.Marshal(item)
	if err != nil {
		return sharedEntryOmitted(item)
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return sharedEntryOmitted(item)
	}
	known := c.s.knownSecrets()
	var scrub func(any) any
	scrub = func(v any) any {
		switch v := v.(type) {
		case string:
			out, _ := tools.RedactOutbound(v, known)
			return out
		case []any:
			for i := range v {
				v[i] = scrub(v[i])
			}
			return v
		case map[string]any:
			for k, x := range v {
				v[k] = scrub(x)
			}
			return v
		}
		return v
	}
	raw, err = json.Marshal(scrub(value))
	if err != nil {
		return sharedEntryOmitted(item)
	}
	var out event.Item
	if json.Unmarshal(raw, &out) != nil {
		return sharedEntryOmitted(item)
	}
	return out
}
func sharedEntryOmitted(item event.Item) event.Item {
	return event.Item{ID: item.ID, Version: item.Version, Body: event.Notice{Level: "info", Code: "sharing_entry_omitted", Text: "An entry outside this client's scope was omitted."}}
}

func (c *conn) shownPending(in []PendingApproval) []PendingApproval {
	if c.sharingName == "" {
		return in
	}
	out := make([]PendingApproval, len(in))
	for i, p := range in {
		out[i] = p
		out[i].Request = c.shownApprovals([]event.ApprovalRequest{p.Request})[0]
	}
	return out
}

func (c *conn) projectSharingLevel(id event.ProjectID) string {
	if id == "" || c.s.cfg.Projects == nil {
		return ""
	}
	p, err := c.s.cfg.Projects.GetProject(id)
	if err != nil {
		return ""
	}
	ps, err := config.ParseProjectSettings(p.Settings)
	if err != nil {
		return ""
	}
	for _, e := range ps.Sharing() {
		if e.Audience == "client:"+c.sharingName {
			return e.Level
		}
	}
	return ""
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
