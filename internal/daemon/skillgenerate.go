package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

var _ api.Generator = (*Recordings)(nil)

// errNoGeneratorModel is a project whose settings name no model: the generator uses
// that one and no other, with no fallback to omni.conf's or a cheaper one.
var errNoGeneratorModel = errors.New("the skill generator uses the model this project's own settings name, and no other: set native.model in the project's settings")

// generatorModel is the generator's model for a project: the model the project's
// settings name, on the provider config gives it. A free provider's model is refused:
// those are for the mock level, which only tests reach.
func generatorModel(m Models) func(event.ProjectID) (skillgen.Model, error) {
	return func(id event.ProjectID) (skillgen.Model, error) {
		model, own := m.DefaultIn(id)
		if model == "" || !own {
			return nil, errNoGeneratorModel
		}
		base := ""
		if eff, err := m.loadIn(id); err == nil && eff.NativeBackend.V != "" {
			base = eff.Backends.V[eff.NativeBackend.V].BaseURL
		}
		if freeTier(model, base) {
			return nil, fmt.Errorf("%s is a free provider's model, or one its backend may route to one, and a recording's trace never goes to one", strings.TrimSpace(model))
		}
		p, _, err := m.Provider(event.SessionMeta{ProjectID: id, Model: model})
		if err != nil {
			return nil, err
		}
		return skillgen.ProviderModel{P: p, Model: model}, nil
	}
}

// freeTier says whether a model is, or may be routed to, a free provider's: a :free
// variant by any spelling, or a router alias on a backend that routes (OpenRouter's
// auto and free routers pick the endpoint, which the person never chose).
func freeTier(model, base string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if strings.HasSuffix(m, ":free") || strings.Contains(m, ":free:") || strings.HasSuffix(m, "/free") || m == "free" {
		return true
	}
	if u, err := url.Parse(base); err == nil {
		host := strings.ToLower(u.Hostname())
		if host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai") {
			return strings.HasPrefix(m, "openrouter/") || !strings.Contains(m, "/")
		}
	}
	return false
}

func stepField(e skillrec.Event) string {
	if e.Target != nil && e.Target.Name != skillrec.Withheld {
		return e.Target.Name
	}
	return e.URLAfter
}

// PrepareGenerate says what the person is asked to confirm before a skill is made
// from a recording.
func (r *Recordings) PrepareGenerate(ctx context.Context, project event.ProjectID, id string) (api.SkillGeneratePrep, error) {
	if err := r.on(); err != nil {
		return api.SkillGeneratePrep{}, err
	}
	t, err := r.Store.Trace(project, id)
	if err != nil {
		return api.SkillGeneratePrep{}, err
	}
	out := api.SkillGeneratePrep{RecordingID: t.ID, Skill: t.Skill, Goal: t.Goal, State: t.State, Start: t.Start.URL}
	events := map[int]skillrec.Event{}
	for _, e := range t.Events {
		events[e.Seq] = e
		if e.Kind == skillrec.KindType && e.ValueRef != "" && !e.Secret && !e.ValueWithheld {
			out.Constants = append(out.Constants, api.SkillGenStep{Seq: e.Seq, Field: stepField(e)})
		}
		if e.Kind == skillrec.KindSelect && e.OptionRef != "" {
			out.Constants = append(out.Constants, api.SkillGenStep{Seq: e.Seq, Field: stepField(e)})
		}
	}
	for _, seq := range skillgen.StartCandidates(t) {
		out.Starts = append(out.Starts, api.SkillGenStep{Seq: seq, Field: events[seq].URLAfter})
	}
	for _, m := range t.Marks {
		if m.By == "person" {
			out.Mistakes = append(out.Mistakes, m.Seq)
		} else {
			out.Proposed = append(out.Proposed, api.SkillGenStep{Seq: m.Seq, Reason: m.Reason, Field: stepField(events[m.Seq])})
		}
	}
	for _, p := range t.Proposals {
		switch p.Kind {
		case "derivation":
			out.Derivations = append(out.Derivations, api.SkillGenStep{Seq: p.Seq, Tag: p.Tag, Field: stepField(events[p.Seq])})
		case "link":
			out.Links = append(out.Links, api.SkillGenStep{Seq: p.Seq, AfterSeq: p.AfterSeq, Field: stepField(events[p.Seq])})
		}
	}
	if t.Identity != nil {
		out.Identity = &api.SkillGenIdentity{ShownAs: t.Identity.ShownAs, Source: t.Identity.Source.Kind, Bound: t.Identity.IDHMAC != ""}
	}
	frames, err := r.Store.Frames(project, id)
	if err != nil {
		return api.SkillGeneratePrep{}, err
	}
	for _, f := range frames {
		out.Frames = append(out.Frames, api.SkillGenFrame{Seq: f.Seq, Path: f.Path, SHA256: f.SHA256})
	}
	if dir, err := skillgen.SkillDir(r.Home, project, t.Skill); err == nil {
		if _, err := os.Stat(filepath.Join(dir, "pending")); err == nil {
			out.Pending = true
			data, err := os.ReadFile(filepath.Join(dir, "pending", "meta.json"))
			if err != nil {
				return api.SkillGeneratePrep{}, err
			}
			var meta skillgen.Meta
			if err = json.Unmarshal(data, &meta); err != nil {
				return api.SkillGeneratePrep{}, err
			}
			out.PendingHash = meta.PlanHash
		}
	}
	if m, err := r.model(project); err != nil {
		out.ModelProblem = err.Error()
	} else {
		out.Model = m.Name()
	}
	return out, nil
}

func (r *Recordings) model(project event.ProjectID) (skillgen.Model, error) {
	if r.ModelFor == nil {
		return nil, errNoGeneratorModel
	}
	return r.ModelFor(project)
}

// Generate records the person's confirmations and makes the pending version. One
// generation runs per project at a time; the confirmations and the pictures the person
// agreed to are handed to it as they were given, never re-read from files another
// generation could have written since.
func (r *Recordings) Generate(ctx context.Context, project event.ProjectID, p api.SkillGenerateParams, spend api.GenSpend) (api.SkillGenerateResult, error) {
	if err := r.on(); err != nil {
		return api.SkillGenerateResult{}, err
	}
	if !r.startGenerating(project) {
		return api.SkillGenerateResult{}, skillgen.ErrBusy
	}
	defer r.doneGenerating(project)
	m, err := r.model(project)
	if err != nil {
		return api.SkillGenerateResult{}, err
	}
	t, err := r.Store.Trace(project, p.RecordingID)
	if err != nil {
		return api.SkillGenerateResult{}, err
	}
	if p.ConfirmIdentity && t.Identity != nil && t.Identity.IDHMAC == "" {
		if _, err := r.Store.BindIdentity(project, p.RecordingID, r.Keys, string(project)); err != nil {
			return api.SkillGenerateResult{}, err
		}
	}
	rv := skillrec.Review{Marks: p.Marks, StartAt: p.StartAt, Links: p.Links, Constants: p.Constants}
	for _, d := range p.Derivations {
		if rv.Derivations == nil {
			rv.Derivations = map[int]string{}
		}
		rv.Derivations[d.Seq] = d.Tag
	}
	// Kept in the recording, for a review to show later; the generation itself goes by rv.
	if _, err := r.Store.SetReview(project, p.RecordingID, rv); err != nil {
		return api.SkillGenerateResult{}, err
	}
	edge := 0
	if r.ImageLongEdge != nil {
		edge = r.ImageLongEdge(project)
	}
	res, err := skillgen.Generate(ctx, skillgen.Options{ImageLongEdge: edge, Home: r.Home, Store: r.Store, Project: project, Recording: p.RecordingID, Model: m,
		Review: rv, Frames: p.Frames, Replace: p.Replace, ReplaceHash: p.ReplaceHash, Admit: spend.Admit, Charge: spend.Charge, Now: time.Now})
	if err != nil {
		return api.SkillGenerateResult{}, err
	}
	out := api.SkillGenerateResult{Dir: res.Dir, PlanHash: res.PlanHash, Steps: len(res.Plan.Steps), SkillMD: res.SkillMD, FramesSent: res.FramesSent, Model: m.Name()}
	for _, s := range res.Plan.Steps {
		if s.Op == skillrun.OpExtractValue || s.Op == skillrun.OpExtractTable {
			out.Outputs = append(out.Outputs, s.Output)
		}
	}
	for _, q := range res.Questions {
		out.Questions = append(out.Questions, q.Text)
	}
	return out, nil
}

// startGenerating takes the project's one generation slot, or says it is taken.
func (r *Recordings) startGenerating(project event.ProjectID) bool {
	r.genMu.Lock()
	defer r.genMu.Unlock()
	if r.generating == nil {
		r.generating = map[event.ProjectID]bool{}
	}
	if r.generating[project] {
		return false
	}
	r.generating[project] = true
	return true
}

func (r *Recordings) doneGenerating(project event.ProjectID) {
	r.genMu.Lock()
	defer r.genMu.Unlock()
	delete(r.generating, project)
}
