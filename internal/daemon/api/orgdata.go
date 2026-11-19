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
// being shared. Under any [redact] path, a tool call goes out only if it can be shown
// to stay outside them: it is a read, an edit, a delete or a move whose files are
// named by absolute path, every one of them resolving outside the paths, with nothing
// in its input, title or output naming one; or it touches no file (thinking, a web
// fetch). Every other tool call is withheld whole, with its output: a command (what
// it reads can't be told from its words: cat link/key, cat sec*/key, grep -r pw .), a
// search (it can find a file through a link under another name), an MCP tool or
// script, a wrapped agent's own tools (a Task and the like), and any kind omni
// doesn't know. A diff of one, and an approval that names one, are withheld too.
// Every other entry has the paths in its words taken out; the model's own words are
// only ever stripped of paths, never of what it quotes.
func orgWithholds(p *org.Policy, item event.Item) bool {
	if !p.Redacts() {
		return false
	}
	switch b := item.Body.(type) {
	case event.ToolCall:
		return !toolCallStaysOut(p, b)
	case event.ApprovalRequest:
		raw, err := json.Marshal(b)
		return err != nil || rawNamesRedacted(p, raw)
	case event.Diff:
		for _, c := range b.Changes {
			if !filepath.IsAbs(c.Path) || project.OrgRedacted(p, c.Path) {
				return true
			}
		}
	}
	return false
}

// toolCallStaysOut says whether a tool call can be shown to touch none of the org's
// [redact] paths. See orgWithholds.
func toolCallStaysOut(p *org.Policy, b event.ToolCall) bool {
	// An MCP tool or script says what it touched in its own words, which nothing checks.
	if b.Process != nil || b.Tool == "mcp_script" || strings.HasPrefix(b.Tool, "mcp__") {
		return false
	}
	if rawNamesRedacted(p, b.RawInput) || rawNamesRedacted(p, b.RawOutput) || orgTextNames(p, b.Title) {
		return false
	}
	switch b.ToolKind {
	case event.ToolKindThink, event.ToolKindFetch:
		return true
	case event.ToolKindRead, event.ToolKindEdit, event.ToolKindDelete, event.ToolKindMove:
	default:
		return false
	}
	var paths []string
	for _, l := range b.Locations {
		paths = append(paths, l.Path)
	}
	if b.Seen != nil {
		paths = append(paths, b.Seen.Path)
	}
	if len(paths) == 0 {
		return false
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) || project.OrgRedacted(p, path) {
			return false
		}
	}
	return true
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
