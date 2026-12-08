package daemon

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

var _ api.Keys = (*Settings)(nil)

// keptText says where a key goes, for a person.
func keptText() string {
	where := "the Secret Service (GNOME Keyring, KWallet or similar), through secret-tool"
	if runtime.GOOS == "darwin" {
		where = "your macOS login keychain"
	}
	return "Keys are kept in " + where + ", under \"" + apikeys.Service.Label + "\". " +
		"omni sends one to its own provider for native sessions in the projects it covers, and nowhere else: " +
		"not to the log, config, recordings, or any command a session runs."
}

// fileWarning is what a person is told while a key is in a file.
func fileWarning(home string) string {
	return "this machine has no keyring, so " + filepath.Join(home, apikeys.SecretsFileName) + " holds your API key unencrypted, " +
		"readable by you alone (0600). Any program running as you outside a session's sandbox can read it"
}

func (s *Settings) keyStore() *apikeys.Store {
	if s.Readiness == nil {
		return nil
	}
	return s.Readiness.Models.Keys
}

// ListKeys is every provider's key, without the keys, and [budget].
func (s *Settings) ListKeys() api.KeyListResult {
	out := api.KeyListResult{Keys: []api.ProviderKey{}, Kept: keptText(), Budget: s.budgetCaps()}
	entries := map[string]apikeys.Entry{}
	if store := s.keyStore(); store != nil {
		list, err := store.List()
		if err != nil {
			out.Problem = err.Error()
		}
		for _, e := range list {
			entries[e.Family] = e
			if e.InFile && out.Problem == "" {
				out.Problem = "warning: " + fileWarning(store.Home)
			}
		}
	}
	for _, family := range apikeys.Families {
		if e, ok := entries[family]; ok {
			out.Keys = append(out.Keys, s.providerKey(e))
		} else {
			out.Keys = append(out.Keys, api.ProviderKey{Provider: family, Projects: []api.KeyProject{}})
		}
	}
	return out
}

func (s *Settings) providerKey(e apikeys.Entry) api.ProviderKey {
	k := api.ProviderKey{Provider: e.Family, Added: true, AllProjects: e.Scope.All, Projects: []api.KeyProject{}}
	if !e.AddedAt.IsZero() {
		k.AddedAt = e.AddedAt.Format(time.RFC3339)
	}
	for _, id := range e.Scope.Projects {
		p := api.KeyProject{ID: id}
		if s.Projects != nil {
			p.Name = s.Projects.NameOf(id)
		}
		k.Projects = append(k.Projects, p)
	}
	return k
}

// scope checks a client's projects: each has to be one omni knows. here, if set, is
// a folder whose project is added, made if there isn't one, as a session would.
func (s *Settings) scope(all bool, ids []event.ProjectID, here string) (apikeys.Scope, error) {
	if all {
		return apikeys.Scope{All: true}, nil
	}
	ids = slices.Clone(ids)
	if here != "" {
		if !filepath.IsAbs(here) {
			return apikeys.Scope{}, fmt.Errorf("%w: here has to be an absolute path", api.ErrBadSetting)
		}
		if s.Projects == nil {
			return apikeys.Scope{}, fmt.Errorf("%w: this daemon can't look up projects", api.ErrBadSetting)
		}
		p, err := s.Projects.ResolveOrCreate(here)
		if err != nil {
			return apikeys.Scope{}, fmt.Errorf("%w: %v", api.ErrBadSetting, err)
		}
		ids = append(ids, p.ID)
	}
	for _, id := range ids {
		if s.Projects == nil {
			return apikeys.Scope{}, fmt.Errorf("%w: this daemon can't look up projects", api.ErrBadSetting)
		}
		if _, err := s.Projects.Get(id); err != nil {
			if errors.Is(err, project.ErrNotFound) {
				return apikeys.Scope{}, fmt.Errorf("%w: there's no project %s", api.ErrBadSetting, id)
			}
			return apikeys.Scope{}, err
		}
	}
	return apikeys.Scope{Projects: ids}, nil
}

// AddKey keeps a provider's key in the keychain, or the file where there is no keyring. What it says when something is wrong
// never quotes the key.
func (s *Settings) AddKey(p api.KeyAddParams) (api.KeyAddResult, error) {
	store := s.keyStore()
	if store == nil {
		return api.KeyAddResult{}, fmt.Errorf("%w: this daemon doesn't keep provider keys", api.ErrBadSetting)
	}
	if err := apikeys.Check(p.Provider, p.Key); err != nil {
		return api.KeyAddResult{}, fmt.Errorf("%w: %v", api.ErrBadSetting, err)
	}
	scope, err := s.scope(p.AllProjects, p.Projects, p.Here)
	if err != nil {
		return api.KeyAddResult{}, err
	}
	e, first, err := store.Add(p.Provider, p.Key, scope)
	if err != nil {
		return api.KeyAddResult{}, err
	}
	if s.Logf != nil {
		s.Logf("provider key: a key was added for %s, covering %s", e.Family, scopeWords(e.Scope))
	}
	return api.KeyAddResult{Key: s.providerKey(e), First: first, Budget: s.budgetCaps()}, nil
}

// ScopeKey changes which projects a key covers.
func (s *Settings) ScopeKey(p api.KeyScopeParams) (api.ProviderKey, error) {
	store := s.keyStore()
	if store == nil {
		return api.ProviderKey{}, fmt.Errorf("%w: this daemon doesn't keep provider keys", api.ErrBadSetting)
	}
	if !apikeys.Known(p.Provider) {
		return api.ProviderKey{}, fmt.Errorf("%w: omni keeps keys for anthropic and openai only", api.ErrBadSetting)
	}
	scope, err := s.scope(p.AllProjects, p.Projects, p.Here)
	if err != nil {
		return api.ProviderKey{}, err
	}
	e, err := store.SetScope(p.Provider, scope)
	if err != nil {
		return api.ProviderKey{}, fmt.Errorf("%w: %v", api.ErrBadSetting, err)
	}
	if s.Logf != nil {
		s.Logf("provider key: the %s key now covers %s", e.Family, scopeWords(e.Scope))
	}
	return s.providerKey(e), nil
}

// RemoveKey takes a provider's key out of the keychain. A session that has started a
// turn keeps the API it built until that turn ends; its next turn finds no key.
func (s *Settings) RemoveKey(p api.KeyRef) (api.KeyListResult, error) {
	store := s.keyStore()
	if store == nil {
		return api.KeyListResult{}, fmt.Errorf("%w: this daemon doesn't keep provider keys", api.ErrBadSetting)
	}
	if !apikeys.Known(p.Provider) {
		return api.KeyListResult{}, fmt.Errorf("%w: omni keeps keys for anthropic and openai only", api.ErrBadSetting)
	}
	if err := store.Remove(p.Provider); err != nil {
		return api.KeyListResult{}, err
	}
	if s.Logf != nil {
		s.Logf("provider key: the %s key was removed", p.Provider)
	}
	return s.ListKeys(), nil
}

// SetDayCap sets budget.day_max_dollars in omni's own settings. omni.conf wins, so
// while it sets one this is refused, and says where to change it.
func (s *Settings) SetDayCap(p api.BudgetDayCapParams) (api.BudgetCaps, error) {
	if p.DayMaxDollars < 0 || (p.DayMaxDollars != 0 && p.DayMaxDollars != p.DayMaxDollars) {
		return api.BudgetCaps{}, fmt.Errorf("%w: a spend cap is a number of dollars more than 0, or 0 for none", api.ErrBadSetting)
	}
	if locked := s.budgetCaps().Locked; locked != "" {
		return api.BudgetCaps{}, fmt.Errorf("%w: %s", api.ErrSettingLocked, locked)
	}
	s.mu.Lock()
	app, err := config.LoadApp(s.Home)
	if err == nil {
		app.DayMaxDollars = p.DayMaxDollars
		err = config.SaveApp(s.Home, app)
	}
	s.mu.Unlock()
	if err != nil {
		return api.BudgetCaps{}, fmt.Errorf("%w: %v", api.ErrBadSetting, err)
	}
	return s.budgetCaps(), nil
}

// budgetCaps is [budget] as it is now, with a line for each cap a person would want
// to know of before a session spends anything.
func (s *Settings) budgetCaps() api.BudgetCaps {
	out := api.BudgetCaps{Lines: []string{}}
	var eff *config.Effective
	var err error
	if s.Readiness != nil {
		eff, err = s.Readiness.Models.load()
	} else {
		eff, err = config.LoadFrom(s.Home, NativeAgent, config.AgentDefaults{})
	}
	if err != nil {
		out.Lines = append(out.Lines, "omni can't read its config, so it can't say what [budget] allows: "+err.Error())
		return out
	}
	b := eff.Budget()
	out.Limits = api.BudgetLimits(b.ModelSpend())
	if src := eff.BudgetDayDollars.Source; src != "" && src != config.AppConfigPath(s.Home) {
		out.Locked = "budget.day_max_dollars is set in " + src + ", which wins over omni's own settings: change it there"
	}
	out.Lines = b.Lines()
	return out
}

func scopeWords(s apikeys.Scope) string {
	if s.All {
		return "every project"
	}
	return projectCount(len(s.Projects))
}
