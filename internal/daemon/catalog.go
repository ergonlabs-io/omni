package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/provider"
)

var _ api.ModelRefresher = (*Settings)(nil)

const (
	// modelListWait bounds one provider's list. Providers are asked together, so a
	// slow one holds up only itself.
	modelListWait = 10 * time.Second
	// modelsStaleAfter is how long a list reads as the provider's own. After that it's
	// still offered, and a picker says it's old.
	modelsStaleAfter = 24 * time.Hour
)

// catalog keeps what each provider last listed. model.list reads only this and
// config, so opening a picker never reaches a provider: only a refresh a person asked
// for does. A gateway's list is also saved in its file, so it outlives the daemon;
// the rest is kept for as long as the daemon runs.
type catalog struct {
	mu   sync.Mutex
	seen map[string]listing
	// base moves a family's API, for a test. Config has no way to.
	base map[string]string
	// wait is modelListWait, unless a test shortens it.
	wait time.Duration
}

// listing is one provider's last refresh.
type listing struct {
	// origin is where the list came from. A list from anywhere else isn't this
	// provider's any more.
	origin string
	models []string
	prices map[string]provider.ModelPrice // of those models, if the list said
	images map[string]bool                // which take pictures, if the list said
	at     time.Time                      // when it last listed, if it has
	when   time.Time                      // when it was last asked
	// failed says the last refresh didn't list, and code and problem say why. A list
	// from before is kept.
	failed        bool
	code, problem string
}

func (c *catalog) get(name, origin string) (listing, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.seen[name]
	if !ok || l.origin != origin {
		return listing{}, false
	}
	return l, true
}

// note records a refresh. One that failed keeps the list from before, if it came from
// the same place.
func (c *catalog) note(name string, l listing) listing {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]listing{}
	}
	l.when = time.Now()
	if old, ok := c.seen[name]; ok && l.failed && old.origin == l.origin {
		l.models, l.prices, l.images, l.at = old.models, old.prices, old.images, old.at
	}
	c.seen[name] = l
	return l
}

func (c *catalog) baseOf(family string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base[family]
}

// familyOrigin and backendOrigin say where a list came from. A backend's style is
// part of it: a gateway can answer differently in each.
func familyOrigin(family, base string) string { return "family\x00" + family + "\x00" + base }

func backendOrigin(b config.Backend) string {
	return "backend\x00" + b.BaseURL + "\x00" + b.APIStyle
}

func familyLabel(family string) string {
	if family == provider.FamilyOpenAI {
		return "OpenAI"
	}
	return "Anthropic"
}

// RefreshModels asks providers for their models, one GET /v1/models each, with no
// model call. Each has modelListWait, and they're asked together. A provider that would
// need a real credential while they're held isn't asked, and no key is read for it.
func (s *Settings) RefreshModels(ctx context.Context, p api.ModelRefreshParams, gateways bool) (api.ModelListResult, error) {
	gatewayMoving.RLock()
	eff, err := s.Readiness.Models.load()
	gatewayMoving.RUnlock()
	if err != nil {
		return api.ModelListResult{}, err
	}
	var jobs []func()
	found := p.Provider == ""
	for _, family := range []string{provider.FamilyAnthropic, provider.FamilyOpenAI} {
		if p.Provider == "" || p.Provider == family {
			found = true
			jobs = append(jobs, func() { s.listFamily(ctx, eff, family) })
		}
	}
	for _, name := range slices.Sorted(maps.Keys(eff.Backends.V)) {
		b := eff.Backends.V[name]
		if p.Provider != "" && p.Provider != name {
			continue
		}
		found = true
		if b.Gateway && !gateways {
			continue
		}
		jobs = append(jobs, func() { s.listBackend(ctx, eff, b) })
	}
	if !found {
		return api.ModelListResult{}, fmt.Errorf("%w: there's no provider called %s", api.ErrBadSetting, p.Provider)
	}
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Go(job)
	}
	wg.Wait()
	return s.Models(), nil
}

// RefreshGateway lists one gateway's models and saves them, with no model call. It's
// gateway.test without the call, so the hold applies as it does there.
func (s *Settings) RefreshGateway(ctx context.Context, p api.GatewayRef) (api.GatewayRefreshResult, error) {
	got := api.GatewayRefreshResult{Models: []string{}}
	gatewayMoving.RLock()
	eff, err := s.Readiness.Models.load()
	gatewayMoving.RUnlock()
	if err != nil {
		return got, err
	}
	b, ok := eff.Backends.V[p.Name]
	if !ok || !b.Gateway {
		return got, fmt.Errorf("%w: there's no gateway called %s", api.ErrBadSetting, p.Name)
	}
	l, ran := s.listBackend(ctx, eff, b)
	got.Ran = ran
	got.Listed = ran && !l.failed && l.code == ""
	if !l.at.IsZero() {
		got.ListedAt = l.at.UTC().Format(time.RFC3339)
	}
	if got.Listed {
		got.Models = append(got.Models, l.models...)
	} else if st, err := config.LoadGateways(s.Home); err == nil {
		got.Models = append(got.Models, st[p.Name].Listed...)
	}
	got.ReasonCode, got.Problem = l.code, l.problem
	return got, nil
}

// listHold is why a provider wasn't asked for its models while the hold is on.
func listHold(name string) string {
	return fmt.Sprintf("omni didn't ask %s for its models, because that sends a real credential, and omni isn't using real "+
		"provider keys yet: native sessions can't reach anything that takes one until their sandbox has had an independent "+
		"review. It offers the models config names meanwhile. Listing works once you set native.allow_real_credentials in "+
		"omni.conf yourself.", name)
}

// familyListHold is why a provider's own API wasn't asked for its models: no key
// was added for it.
func familyListHold(family string) string {
	return fmt.Sprintf("omni didn't ask %s for its models, because no key was added for it. It offers the models config names "+
		"meanwhile. Add a key with: omni key add %s, or in the app's settings.", familyLabel(family), family)
}

// addedKey is the key a person added for family, if any, for listing its models.
func (s *Settings) addedKey(family string) (string, bool, error) {
	if s.Readiness == nil || s.Readiness.Models.Keys == nil {
		return "", false, nil
	}
	key, ok, err := s.Readiness.Models.Keys.Any(family)
	if ok && s.Readiness.Models.Secrets != nil {
		s.Readiness.Models.Secrets.Add(key)
	}
	return key, ok, err
}

// listFamily lists a provider's own API. Every one takes a key: the one a person
// added, or under native.allow_real_credentials one from the environment. With
// neither it isn't asked.
func (s *Settings) listFamily(ctx context.Context, eff *config.Effective, family string) {
	base := s.catalog.baseOf(family)
	origin := familyOrigin(family, base)
	// The org's no is checked before a key is read: listing sends one, an added key
	// as much as any other, to the provider's host.
	if orgHoldsCredentials(eff) {
		s.catalog.note(family, listing{origin: origin, failed: true, code: api.ListHeld,
			problem: fmt.Sprintf("omni didn't ask %s for its models: the organization's policy doesn't let omni use real provider credentials.", familyLabel(family))})
		return
	}
	if p := eff.OrgPolicy().Policy; p.Restricts("hosts") || p.Restricts("providers") {
		to := base
		if to == "" {
			to = provider.DefaultBase(family)
		}
		if host := config.HostOf(to); !p.Allowed("hosts", host) {
			s.catalog.note(family, listing{origin: origin, failed: true, code: api.ListHeld,
				problem: fmt.Sprintf("omni didn't ask %s for its models: the organization's policy doesn't allow %s.", familyLabel(family), host)})
			return
		}
		if why := p.ProviderRefusal(to); why != "" {
			s.catalog.note(family, listing{origin: origin, failed: true, code: api.ListHeld,
				problem: fmt.Sprintf("omni didn't ask %s for its models: %s.", familyLabel(family), why)})
			return
		}
	}
	var prov provider.Provider
	var err error
	switch key, added, keyErr := s.addedKey(family); {
	case keyErr != nil:
		s.catalog.note(family, listing{origin: origin, failed: true, code: api.ListNoCredential, problem: keyErr.Error()})
		return
	case added:
		// Listing models sends the key to its own provider and runs no session, so any
		// key a person added will do, whichever projects it covers.
		prov, err = provider.WithKey(family, key, base)
	case !eff.NativeRealCredentials.V:
		s.catalog.note(family, listing{origin: origin, failed: true, code: api.ListNoCredential, problem: familyListHold(family)})
		return
	default:
		prov, err = provider.NewAt(eff, family, base)
		if err == nil && s.Logf != nil {
			s.Logf("%s: listing models with a real credential, under native.allow_real_credentials", family)
		}
	}
	if err != nil {
		s.catalog.note(family, listing{origin: origin, failed: true, code: api.ListNoCredential, problem: err.Error()})
		return
	}
	s.list(ctx, family, origin, prov, config.Backend{Name: familyLabel(family), BaseURL: base}, func(model string) bool {
		// A provider's own list has embeddings, images and speech in it too. Only what
		// omni can tell the API of can run without a backend.
		f, ok := provider.FamilyOf(model)
		return ok && f == family
	})
}

// listBackend lists a backend or gateway, and says if anything was sent.
func (s *Settings) listBackend(ctx context.Context, eff *config.Effective, b config.Backend) (listing, bool) {
	origin := backendOrigin(b)
	if heldBackend(eff, b) != nil {
		return s.catalog.note(b.Name, listing{origin: origin, failed: true, code: api.ListHeld, problem: listHold(b.Name)}), false
	}
	prov, err := provider.NewBackend(eff, b, s.Readiness.Models.Helpers)
	if err != nil {
		code := api.ListUnusable
		if needsCredential(eff, b.Name) {
			code = api.ListNoCredential
		}
		return s.catalog.note(b.Name, listing{origin: origin, failed: true, code: code, problem: err.Error()}), false
	}
	if backendHold(b) != nil && !onGivenKey(eff, b) && s.Logf != nil {
		s.Logf("backend %s: listing models with a real credential, under native.allow_real_credentials", b.Name)
	}
	return s.list(ctx, b.Name, origin, prov, b, nil), true
}

// list asks, and keeps what came back. keep, if set, says which names to offer.
func (s *Settings) list(ctx context.Context, name, origin string, prov provider.Provider, b config.Backend, keep func(string) bool) listing {
	wait := s.catalog.wait
	if wait == 0 {
		wait = modelListWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	r := provider.List(ctx, prov)
	switch {
	case r.Outcome != provider.ProbeOK:
		return s.catalog.note(name, listing{
			origin: origin, failed: true, code: string(r.Outcome),
			problem: probeWords(b, prov.Family(), provider.ProbeResult{Outcome: r.Outcome, Status: r.Status, Detail: r.Detail}),
		})
	case !r.Listed:
		return s.catalog.note(name, listing{
			origin: origin, code: api.ListNoList,
			problem: fmt.Sprintf("%s doesn't list its models, so omni offers the ones config names.", b.Name),
		})
	}
	models := []string{}
	for _, m := range r.Models {
		if keep == nil || keep(m) {
			models = append(models, m)
		}
	}
	models = models[:min(len(models), maxListedModels)]
	l := s.catalog.note(name, listing{origin: origin, models: models, prices: r.Prices, images: r.Images, at: time.Now()})
	if b.Gateway {
		s.noteListed(name, b.BaseURL, models, r.Prices, r.Images)
	}
	return l
}

// shown is how a provider's list reads in model.list. A gateway's list is the one in
// its file, which a refresh or gateway.test saved, and outlives the daemon. The rest
// are from refreshes this daemon made.
func (s *Settings) shown(name, origin string, saved *config.Gateway) (api.ModelProvider, []string) {
	got := api.ModelProvider{Name: name, List: api.ModelsConfig}
	l, ok := s.catalog.get(name, origin)
	models, at := l.models, l.at
	if saved != nil {
		models, at = saved.Listed, saved.ListedAt
	}
	has := !at.IsZero() || len(models) > 0
	// What went wrong is news only if it's since the list.
	trouble := ok && (l.failed || l.code != "") && (saved == nil || !l.when.Before(saved.ListedAt))
	if !at.IsZero() {
		got.ListedAt = at.UTC().Format(time.RFC3339)
	}
	switch {
	case has && trouble:
		got.List = api.ModelsStale
	case has && !at.IsZero() && time.Since(at) > modelsStaleAfter:
		got.List = api.ModelsStale
		got.Problem = fmt.Sprintf("This list is from %s. Refresh it to see what's offered now.", at.Local().Format("2 Jan 2006"))
	case has:
		got.List = api.ModelsListed
	case !ok:
		got.ReasonCode = api.ListNotRefreshed
	}
	if trouble {
		got.ReasonCode, got.Problem = l.code, l.problem
	}
	return got, models
}
