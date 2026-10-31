package daemon

import (
	"context"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/project"
)

// PolicyFiles says where the layers of policy above a repo live.
type PolicyFiles struct {
	Org, User string
	// Session reads a session's record, to find its ancestors. Nil means no session
	// has any.
	Session func(context.Context, event.SessionID) (event.SessionMeta, error)
}

// For makes the rules a session runs under. Every read-write folder it can reach
// has a repo's say, grants included, the same folders whose read_only rules count,
// and so does every read-write folder of the sessions above it. A worktree of its
// own holds only what was committed, which mustn't be a way out of a repo's rules. A
// repo can only narrow, so a folder too many costs nothing but a stricter answer.
// This reads repos, so don't hold anything other work waits on while it runs.
func (f PolicyFiles) For(ctx context.Context, s api.NativeSession) (policy.Engine, error) {
	var l policy.Layers
	var err error
	if l.Org, err = policy.Load(f.Org); err != nil {
		return nil, fmt.Errorf("organization policy: %w", err)
	}
	if l.User, err = policy.Load(f.User); err != nil {
		return nil, fmt.Errorf("policy: %w", err)
	}
	entries, err := s.Log.Read(ctx, 0, 0)
	if err != nil {
		return nil, err
	}
	folders := project.WithGrants(s.Meta.Folders, entries)
	for parent := s.Meta.Parent; parent != nil && f.Session != nil; {
		meta, err := f.Session(ctx, parent.Session)
		if err != nil {
			return nil, fmt.Errorf("project policy: %w", err)
		}
		folders = append(folders, meta.Folders...)
		parent = meta.Parent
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
