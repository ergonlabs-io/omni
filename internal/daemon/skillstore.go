package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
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
	p, err := r.runPlan(lease)
	if err != nil {
		return nil, err
	}
	sites := p.Origins
	id := fmt.Sprintf("run-%d", time.Now().UnixNano())
	run, err := r.Service.Host.Start(ctx, skillrun.RunOptions{ID: id, Session: session, Sink: sink, Gate: gate, Sites: sites, Headed: true})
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
	opts.Key = lease.Key
	opts.Scope = string(lease.Project)
	opts.Given = lease.Given
	opts.Journal = journal
	opts.RunID = id
	return skillrun.Run(ctx, p, opts)
}

// runPlan materializes the practice origin from the cited recording in a copy.
// This is the plan's logical-origin substitution, not a stored plan edit. Keeping
// the recorded physical origin also preserves the recorder's origin-bound HMAC.
// Host.Start still requires every resulting site to be a fixture running now.
func (r *Recordings) runPlan(lease *skillstore.RunLease) (*skillrun.Plan, error) {
	data, err := json.Marshal(lease.View.Plan)
	if err != nil {
		return nil, err
	}
	var p skillrun.Plan
	if err = json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	for i, origin := range p.Origins {
		if origin != skillrun.LogicalOrigin {
			continue
		}
		if r.Store == nil {
			return nil, errors.New("the practice site's recording is unavailable: record and bind it again")
		}
		recorded := ""
		for _, id := range lease.View.Meta.Source.Recordings {
			trace, err := r.Store.Trace(lease.Project, id)
			if err != nil {
				return nil, err
			}
			if trace.Skill != lease.View.Name {
				return nil, errors.New("the cited recording belongs to another skill")
			}
			if recorded != "" && recorded != trace.Origin {
				return nil, errors.New("the cited recordings disagree about the practice site")
			}
			recorded = trace.Origin
		}
		if recorded == "" || recorded == skillrun.LogicalOrigin {
			return nil, errors.New("the practice site's recording is unavailable: record and bind it again")
		}
		p.Origins[i] = recorded
	}
	if err = skillrun.Validate(&p); err != nil {
		return nil, err
	}
	return &p, nil
}
