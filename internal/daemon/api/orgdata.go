package api

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The organization's [redact] paths never leave the device: not in a message between
// sessions, local or to a peer (refs, artifacts, review requests, subscriptions), and
// not in what a shared session shows a named client or paired device. A policy that
// can't be read stops all of it, as a policy that can't be read is never no policy.

// KindOrgPath is how a path the org keeps from being shared is counted among what
// was taken out of a message.
const KindOrgPath = "path withheld by organization policy"

// orgPolicyEvery is how long a read of the org's policy is used for: what goes out
// asks for it once a message, and a shared session once an entry.
const orgPolicyEvery = 2 * time.Second

// orgCache keeps the last read of the org's policy for a short while.
type orgCache struct {
	mu  sync.Mutex
	at  time.Time
	p   *org.Policy
	err error
}

// orgRedaction is the org's policy as what leaves the device is checked against: nil
// with no policy, or none that redacts. An error is a policy that can't be trusted,
// and nothing goes out under it.
func (s *Server) orgRedaction() (*org.Policy, error) {
	if s.cfg.OrgPolicy == nil {
		return nil, nil
	}
	c := &s.orgPolicy
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); c.at.IsZero() || now.Sub(c.at) >= orgPolicyEvery || now.Before(c.at) {
		st := s.cfg.OrgPolicy()
		c.at, c.p, c.err = now, st.Policy, st.Err
		if !st.Policy.Redacts() {
			c.p = nil
		}
	}
	return c.p, c.err
}

// orgRefRefusal says why the org's policy keeps ref from going out, or "". A ref is
// matched as written, and, if it is a path, where it is: relative to each folder the
// sender may read, links resolved.
func orgRefRefusal(p *org.Policy, ref string, senderFolders []event.Folder) string {
	if !p.Redacts() {
		return ""
	}
	path := refLine.ReplaceAllString(ref, "")
	if rest, ok := strings.CutPrefix(path, "file://"); ok {
		path = rest
	} else if strings.Contains(path, "://") {
		return ""
	}
	refused := "ref " + fmt.Sprintf("%q", ref) + " is a path the organization's policy keeps from being shared"
	if p.Redacted(path) {
		return refused
	}
	var candidates []string
	if filepath.IsAbs(path) {
		candidates = append(candidates, path)
	} else {
		for _, root := range readableFolders(senderFolders) {
			candidates = append(candidates, filepath.Join(root, path))
		}
	}
	for _, c := range candidates {
		if project.OrgRedacted(p, c) {
			return refused
		}
		if real := realPath(c); real == "" || project.OrgRedacted(p, real) {
			return refused
		}
	}
	return ""
}

// orgRedactor adds the org's [redact] paths to what text going out has taken out of
// it. Nil p adds nothing.
func orgRedactor(p *org.Policy, known *tools.Secrets) func(string) (string, []tools.SecretFound) {
	return func(text string) (string, []tools.SecretFound) {
		clean, found := tools.RedactOutbound(text, known)
		if out, n := p.RedactText(clean); n > 0 {
			clean, found = out, append(found, tools.SecretFound{Kind: KindOrgPath, Count: n})
		}
		return clean, found
	}
}

// orgWithholds says whether a shared entry could carry a file the org keeps from
// being shared: any command (what a command reads can't be told from its words:
// cat link/key, cat sec*/key and grep -r pw . all read one), a tool call whose input,
// locations or output name one, or a diff of one. Such an entry is withheld whole.
// Every other entry has the paths in its words taken out.
func orgWithholds(p *org.Policy, item event.Item) bool {
	if !p.Redacts() {
		return false
	}
	switch b := item.Body.(type) {
	case event.ToolCall:
		if b.ToolKind == event.ToolKindExecute || b.Process != nil {
			return true
		}
		if rawNamesRedacted(p, b.RawOutput) {
			return true
		}
		for _, l := range b.Locations {
			if project.OrgRedacted(p, l.Path) {
				return true
			}
		}
		if b.Seen != nil && project.OrgRedacted(p, b.Seen.Path) {
			return true
		}
		return rawNamesRedacted(p, b.RawInput) || orgTextNames(p, b.Title)
	case event.ApprovalRequest:
		raw, err := json.Marshal(b)
		return err != nil || rawNamesRedacted(p, raw)
	case event.Diff:
		for _, c := range b.Changes {
			if project.OrgRedacted(p, c.Path) {
				return true
			}
		}
	}
	return false
}

// rawNamesRedacted says whether any string in a JSON value names a path the org
// keeps from being shared. What can't be read is held to.
func rawNamesRedacted(p *org.Policy, raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return true
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case string:
			return orgTextNames(p, v) || (filepath.IsAbs(v) && project.OrgRedacted(p, v))
		case []any:
			for _, x := range v {
				if walk(x) {
					return true
				}
			}
		case map[string]any:
			for k, x := range v {
				if orgTextNames(p, k) || walk(x) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

func orgTextNames(p *org.Policy, text string) bool {
	_, n := p.RedactText(text)
	return n > 0
}

// orgWithheld stands in for a shared entry the org's policy keeps back, keeping its
// place in the log.
func orgWithheld(item event.Item) event.Item {
	return event.Item{ID: item.ID, Version: item.Version, Body: event.Notice{Level: "info", Code: "sharing_entry_withheld",
		Text: "An entry that names a path the organization's policy keeps from being shared was withheld."}}
}

// orgUnreadableEntry stands in for every shared entry while the org's policy can't be
// trusted: nothing can say which of them it would keep back.
func orgUnreadableEntry(item event.Item) event.Item {
	return event.Item{ID: item.ID, Version: item.Version, Body: event.Notice{Level: "info", Code: "sharing_entry_withheld",
		Text: "An entry was withheld: this device's organization policy can't be read."}}
}
