package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// RunSkill gives the interpreter the daemon's browser host and the API session's
// real log/gate, so omni approve answers the very asks execution waits on.
func (r *Recordings) RunSkill(ctx context.Context, session event.SessionID, sink event.Sink, gate tools.Gate, lease *skillstore.RunLease) (*skillrun.Result, error) {
	if err := r.on(); err != nil {
		return nil, err
	}
	if r.Service == nil || r.Service.Host == nil {
		return nil, errors.New("recorded skill browser host is unavailable")
	}
	sites, err := r.runSites(lease)
	if err != nil {
		return nil, err
	}
	p := lease.View.Plan
	live := make([]string, 0, len(p.Origins))
	for _, o := range p.Origins {
		if s, ok := sites.Origins[o]; ok {
			live = append(live, s)
		} else {
			live = append(live, o)
		}
	}
	id := fmt.Sprintf("run-%d", time.Now().UnixNano())
	run, err := r.Service.Host.Start(ctx, skillrun.RunOptions{ID: id, Session: session, Sink: sink, Gate: gate, Sites: live, Headed: true})
	if err != nil {
		return nil, err
	}
	defer run.Close()
	// Keep the step journal with the version, beyond the ephemeral browser profile.
	path := filepath.Join(r.Home, "projects", string(lease.Project), "skills", lease.View.Name, lease.View.Ref, "steps-"+id+".jsonl")
	journal, err := skillrun.OpenJournal(path)
	if err != nil {
		return nil, err
	}
	defer journal.Close()
	opts := run.Options()
	if r.SkillPolicy != nil {
		engine, err := r.SkillPolicy(ctx, session, lease.Project)
		if err != nil {
			return nil, err
		}
		opts.Env.Policy = engine.Check
	}
	opts.Origins = sites.Origins
	opts.Bound = sites.Bound
	opts.Key = lease.Key
	opts.Scope = string(lease.Project)
	opts.Given = lease.Given
	opts.Journal = journal
	opts.RunID = id
	return skillrun.Run(ctx, p, opts)
}

// runSites says where a plan's logical practice origin is for this run, and the
// origin its account was bound on. The stored plan keeps {origin}: nothing here
// edits it.
type runSites struct {
	Origins map[string]string // plan origin -> the live site the browser goes to
	Bound   map[string]string // plan origin -> the recorded origin the identity HMAC uses
}

// runSites reads the recorded origin from the recordings the version cites, all of
// one skill and one origin in this workspace, and finds the practice site running for
// it now. PracticeSite says which live site that is; without it, only a site still
// running on the recorded origin is.
func (r *Recordings) runSites(lease *skillstore.RunLease) (runSites, error) {
	out := runSites{Origins: map[string]string{}, Bound: map[string]string{}}
	if !slices.Contains(lease.View.Plan.Origins, skillrun.LogicalOrigin) {
		return out, nil
	}
	if r.Store == nil {
		return out, errRebindSite
	}
	recorded := ""
	for _, id := range lease.View.Meta.Source.Recordings {
		trace, err := r.Store.Trace(lease.Project, id)
		if err != nil {
			return out, err
		}
		if trace.Skill != lease.View.Name {
			return out, errors.New("the cited recording belongs to another skill")
		}
		if recorded != "" && recorded != trace.Origin {
			return out, errors.New("the cited recordings disagree about the practice site")
		}
		recorded = trace.Origin
	}
	if recorded == "" || recorded == skillrun.LogicalOrigin {
		return out, errRebindSite
	}
	live := ""
	if r.PracticeSite != nil {
		var err error
		if live, err = r.PracticeSite(lease.Project, lease.View.Name, recorded); err != nil {
			return out, err
		}
	} else if r.Fixtures.Running(recorded) {
		live = recorded
	}
	if live == "" {
		return out, errors.New("the practice site this skill was recorded on isn't running: start it again, then run the skill")
	}
	out.Origins[skillrun.LogicalOrigin] = live
	out.Bound[skillrun.LogicalOrigin] = recorded
	return out, nil
}

var errRebindSite = errors.New("the practice site's recording is unavailable: record and bind it again")
