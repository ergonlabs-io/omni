package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// PolicyFiles says where the layers of policy above a repo live.
type PolicyFiles struct {
	// Org is where the organization's policy is. The zero Source is none.
	Org  org.Source
	User string
	// Session reads a session's record, to find its ancestors. Nil means no session
	// has any.
	Session func(context.Context, event.SessionID) (event.SessionMeta, error)
	// Project reads a project's policy rules from its settings, and what to call
	// them. Nil means no project has any.
	Project func(event.ProjectID) (rules []string, source string, err error)
}

// For makes the rules a session runs under. Every read-write folder it can reach
// has a repo's say, grants included, the same folders whose read_only rules count,
// and so does every read-write folder of the sessions above it and of those it was
// forked from. A worktree of its own holds only what was committed, which mustn't be
// a way out of a repo's rules. A repo can only narrow, so a folder too many costs nothing but a stricter answer.
// This reads repos, so don't hold anything other work waits on while it runs.
func (f PolicyFiles) For(ctx context.Context, s api.NativeSession) (policy.Engine, error) {
	// Of reads nothing of a log but its grants, so those are all it is given.
	grants, err := loop.GrantsOf(ctx, s.Log)
	if err != nil {
		return nil, err
	}
	return f.Of(ctx, s.Meta, grants)
}

// Of makes the rules from a session's record and log, for one this daemon doesn't run.
func (f PolicyFiles) Of(ctx context.Context, meta event.SessionMeta, entries []event.Entry) (policy.Engine, error) {
	l := policy.Layers{Role: meta.Role}
	var err error
	// An enrolled device with no policy it can trust runs nothing, rather than run
	// as if the organization had said nothing.
	st := org.Load(f.Org)
	if st.Err != nil {
		return nil, st.Err
	}
	if l.Org, err = orgRules(st.Policy); err != nil {
		return nil, err
	}
	if l.User, err = policy.Load(f.User); err != nil {
		return nil, fmt.Errorf("policy: %w", err)
	}
	if f.Project != nil && meta.ProjectID != "" {
		rules, source, err := f.Project(meta.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("project settings policy: %w", err)
		}
		if l.Project, err = policy.ParseList(source+" policy", rules); err != nil {
			return nil, fmt.Errorf("project settings policy: %w", err)
		}
	}
	folders := append(project.WithGrants(meta.Folders, entries), meta.Inherited...)
	if f.Session != nil {
		above, err := f.above(ctx, meta)
		if err != nil {
			return nil, fmt.Errorf("project policy: %w", err)
		}
		folders = append(folders, above...)
	}
	seen := map[string]bool{}
	for _, folder := range folders {
		if folder.Access != event.AccessRW || seen[folder.Path] {
			continue
		}
		seen[folder.Path] = true
		rules, err := config.LoadProjectPolicy(folder.Path)
		if err != nil {
			return nil, fmt.Errorf("project policy: %w", err)
		}
		parsed, err := policy.ParseList(config.ProjectConfigPath(folder.Path)+" policy", rules)
		if err != nil {
			return nil, fmt.Errorf("project policy: %w", err)
		}
		l.Repo = append(l.Repo, parsed)
	}
	return policy.New(l), nil
}

// Base is the layers above any session's own: the organization's and the owner's.
// An enrolled device with no policy it can trust has none, and an error.
func (f PolicyFiles) Base() (policy.Layers, error) {
	st := org.Load(f.Org)
	if st.Err != nil {
		return policy.Layers{}, st.Err
	}
	var l policy.Layers
	var err error
	if l.Org, err = orgRules(st.Policy); err != nil {
		return policy.Layers{}, err
	}
	if l.User, err = policy.Load(f.User); err != nil {
		return policy.Layers{}, fmt.Errorf("policy: %w", err)
	}
	return l, nil
}

// orgRules are the organization's rules, and the ones its settings imply: with
// sandbox.network off no command may ask for the network, and with a writable
// allow-list none may ask to write anywhere. A person's yes to an escalation can't
// lift what the org set, so these deny ahead of the floor's ask.
func orgRules(p *org.Policy) ([]policy.Rule, error) {
	if p == nil {
		return nil, nil
	}
	var implied []string
	if on, set := p.Set["sandbox.network"]; set && !on {
		implied = append(implied, "tool * escalate:network deny", "tool * escalate:full deny")
	}
	if p.Restricts("sandbox.writable") {
		implied = append(implied, "tool * escalate:full deny")
	}
	rules, err := policy.ParseList(fmt.Sprintf("%s %s v%d", p.Path, p.Org, p.Version), append(implied, p.Rules...))
	if err != nil {
		return nil, fmt.Errorf("organization policy: %w", err)
	}
	return rules, nil
}

// above lists the folders of every session a session came from, for a session too
// old to have Inherited. A parent has to be there. A session it was forked from can
// have been deleted since, and nothing about a fork needs it to outlive the copy.
func (f PolicyFiles) above(ctx context.Context, from event.SessionMeta) ([]event.Folder, error) {
	var folders []event.Folder
	seen := map[event.SessionID]bool{}
	queue := []event.SessionMeta{from}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		var sources []event.SessionID
		if s.Parent != nil {
			sources = append(sources, s.Parent.Session)
		}
		if s.ForkOf != "" {
			sources = append(sources, s.ForkOf)
		}
		for _, id := range sources {
			if seen[id] {
				continue
			}
			seen[id] = true
			meta, err := f.Session(ctx, id)
			if errors.Is(err, sessionlog.ErrNotFound) && (s.Parent == nil || id != s.Parent.Session) {
				continue
			}
			if err != nil {
				return nil, err
			}
			folders = append(folders, meta.Folders...)
			queue = append(queue, meta)
		}
	}
	return folders, nil
}
