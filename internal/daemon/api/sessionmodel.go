package api

import (
	"fmt"
	"strings"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/modelname"
)

// ModelEffort says what reasoning effort config asks of a model in a project, for a
// menu to show beside it. An interface because the daemon owns config.
type ModelEffort interface {
	EffortFor(project event.ProjectID, model string) string
}

// sessionModels says what a session's model menu shows: its model, and the models
// it could go on with. Those are model.list's, on the backend sessions run on now,
// in the API style its history is in, as omni doesn't translate a history.
func (c *call) sessionModels(p SessionRef) (SessionModelsResult, error) {
	out := SessionModelsResult{Models: []ModelInfo{}, Providers: []ModelProvider{}}
	sum, err := c.s.sums.latest(c.ctx, p.SessionID)
	if err != nil {
		return out, err
	}
	meta := sum.meta
	out.Current = sum.fold.model(meta)
	if why := c.cantSwitch(meta, sum.fold); why != "" {
		out.Reason = why
		if meta.Kind != nativeKind {
			out.Agent = string(meta.Kind)
		}
		return out, nil
	}
	s, err := c.settings()
	if err != nil {
		return out, err
	}
	list := s.Models()
	out.Backend = list.Backend
	if out.Current == "" {
		out.Current = list.Default
	}
	if e, ok := s.(ModelEffort); ok && out.Current != "" {
		out.Effort = e.EffortFor(meta.ProjectID, out.Current)
	}
	used := map[string]bool{}
	for _, m := range list.Models {
		if m.Backend != list.Backend || !c.speaks(m.Model, sum.fold.family) {
			continue
		}
		m.Default = m.Model == out.Current
		out.Models = append(out.Models, m)
		used[m.Provider] = true
	}
	for _, pr := range list.Providers {
		if used[pr.Name] {
			out.Providers = append(out.Providers, pr)
		}
	}
	out.Switchable = true
	return out, nil
}

// speaks says whether model takes a history in family's API style, as config has
// it now. A session with no history yet takes any.
func (c *call) speaks(model, family string) bool {
	if c.s.cfg.APIStyle == nil {
		return true
	}
	style, ok := c.s.cfg.APIStyle(model)
	return ok && (family == "" || style == family)
}

// cantSwitch says why a session can't be given another model, or "" if it can.
func (c *call) cantSwitch(meta event.SessionMeta, f *fold) string {
	switch {
	case meta.Kind != nativeKind:
		return fmt.Sprintf("%s picks its own model: change it in %s", meta.Kind, meta.Kind)
	case meta.Wake != nil:
		return "a session that answers a peer runs on the model its question chose"
	case f.ended:
		return "the session has ended"
	}
	return ""
}

// sessionSetModel gives a native session another model from its next turn. It is a
// notice on the session's log, so history shows it, a fork copies it, and the next
// run reads it: a turn in progress finishes on the model it started with.
func (c *call) sessionSetModel(p SetSessionModelParams) (SessionResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return SessionResult{}, err
	}
	model := strings.TrimSpace(p.Model)
	if model == "" {
		return SessionResult{}, invalidParams("model is required")
	}
	if modelname.Parse(model).Base == "" {
		return SessionResult{}, invalidParams("%q isn't a model's name", model)
	}
	sum, err := c.s.sums.latest(c.ctx, p.SessionID)
	if err != nil {
		return SessionResult{}, err
	}
	meta := sum.meta
	if why := c.cantSwitch(meta, sum.fold); why != "" {
		code := CodeNotPermitted
		if meta.Kind != nativeKind {
			code = CodeNotNative
		}
		return SessionResult{}, fail(rpcServerError, code, "%s", why)
	}
	current := sum.fold.model(meta)
	if current == "" && c.s.cfg.Settings != nil {
		current = c.s.cfg.Settings.Models().Default
	}
	if model == current {
		s, err := c.sessionByID(p.SessionID)
		return SessionResult{s}, err
	}
	if c.s.cfg.APIStyle != nil {
		style, ok := c.s.cfg.APIStyle(model)
		if !ok {
			return SessionResult{}, invalidParams("omni can't tell which API serves %s on the backend sessions use now", model)
		}
		if family := sum.fold.family; family != "" && style != family {
			return SessionResult{}, invalidParams("%v", loop.StyleChange(p.SessionID, family, style))
		}
	}
	if err := c.modelAllowed(meta.ProjectID, model); err != nil {
		return SessionResult{}, err
	}
	// A cap in dollars can't be kept to on a model with no price, and every call on it
	// would be refused: said here, before anything changes.
	budget, err := c.s.budget(meta.ProjectID)
	if err != nil {
		return SessionResult{}, err
	}
	if (budget.SessionDollars > 0 || budget.DayDollars > 0) && !ledger.DefaultPrices().Priced(model, c.s.now()) {
		if budget.SessionDollars > 0 {
			return SessionResult{}, unpricedModel(model, breaker.CapSessionDollars, budget.SessionDollars)
		}
		return SessionResult{}, unpricedModel(model, breaker.CapDayDollars, budget.DayDollars)
	}

	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return SessionResult{}, err
	}
	defer c.s.hub.done(l)
	text := fmt.Sprintf("model switched from %s to %s, from the next turn", orNone(current), model)
	item := event.Item{ID: itemIDFor(key), Body: event.Notice{Level: "info", Code: loop.NoticeModelSwitched, Text: text,
		Switch: &event.ModelSwitch{From: current, To: model}}}
	if _, err := l.w.once(c.ctx, item, guardNone); err != nil {
		return SessionResult{}, err
	}
	s, err := c.sessionByID(p.SessionID)
	return SessionResult{s}, err
}

func orNone(model string) string {
	if model == "" {
		return "none"
	}
	return model
}
