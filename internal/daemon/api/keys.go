package api

import "github.com/ergonlabs-io/omni/internal/event"

// ProviderKey is one provider's API key for native sessions, without the key. A key
// only ever travels in, in key.add, and no answer holds one.
type ProviderKey struct {
	// Provider is "anthropic" or "openai". The set is open.
	Provider string `json:"provider"`
	Added    bool   `json:"added"`
	// AddedAt is when, in RFC 3339.
	AddedAt string `json:"addedAt,omitempty"`
	// AllProjects says the key covers every project. Otherwise it covers Projects
	// alone, which is how a key starts until a person says otherwise.
	AllProjects bool         `json:"allProjects"`
	Projects    []KeyProject `json:"projects"`
}

// KeyProject is a project a key covers.
type KeyProject struct {
	ID   event.ProjectID `json:"id"`
	Name string          `json:"name,omitempty"`
}

// KeyListResult is everything a settings page draws about keys.
type KeyListResult struct {
	// Keys has one entry for each provider omni keeps keys for, added or not.
	Keys []ProviderKey `json:"keys"`
	// Kept says where keys are kept, in words to show.
	Kept   string     `json:"kept"`
	Budget BudgetCaps `json:"budget"`
	// Problem says why this can't be everything, in words to show.
	Problem string `json:"problem,omitempty"`
}

// KeyAddParams adds a provider's key, replacing any it had. It goes to the OS
// keychain. This is the one call a provider key travels in. With none of AllProjects,
// Projects and Here, the key covers no project until key.scope gives it some.
type KeyAddParams struct {
	Provider    string            `json:"provider"`
	Key         string            `json:"key"`
	AllProjects bool              `json:"allProjects,omitempty"`
	Projects    []event.ProjectID `json:"projects,omitempty"`
	// Here is an absolute folder: the key covers the project it belongs to too, made
	// as starting a session there would make it if there isn't one yet.
	Here string `json:"here,omitempty"`
}

// KeyAddResult is the key as added. First says no provider had a key before, which
// is when a client shows Budget and offers to set a spend cap with budget.setDayCap.
type KeyAddResult struct {
	Key    ProviderKey `json:"key"`
	First  bool        `json:"first"`
	Budget BudgetCaps  `json:"budget"`
}

// KeyScopeParams says which projects a provider's key covers, replacing what it did.
type KeyScopeParams struct {
	Provider    string            `json:"provider"`
	AllProjects bool              `json:"allProjects,omitempty"`
	Projects    []event.ProjectID `json:"projects,omitempty"`
	// Here is as in KeyAddParams.
	Here string `json:"here,omitempty"`
}

// KeyRef names a provider's key.
type KeyRef struct {
	Provider string `json:"provider"`
}

// BudgetCaps is [budget]: what native sessions, and wrapped agents' sessions where
// it says so, may spend before a circuit breaker stops them.
type BudgetCaps struct {
	Limits BudgetLimits `json:"limits"`
	// Locked says why budget.setDayCap would be refused, if it would be: omni.conf
	// sets the day's dollar cap, and a person's own file wins.
	Locked string `json:"locked,omitempty"`
	// Lines say what each cap does, in words to show as they are.
	Lines []string `json:"lines"`
}

// BudgetLimits are the caps, each as [budget] names it. A zero is no cap. It has
// config.Budget's fields, so one converts to the other.
type BudgetLimits struct {
	SessionTokens  int64   `json:"sessionMaxTokens,omitempty"`
	SessionDollars float64 `json:"sessionMaxDollars,omitempty"`
	DayTokens      int64   `json:"dayMaxTokens,omitempty"`
	DayDollars     float64 `json:"dayMaxDollars,omitempty"`
	SessionMinutes int64   `json:"sessionMaxMinutes,omitempty"`
	// Broken names a key that can't be read as a cap. Nothing runs until it's fixed.
	Broken string `json:"broken,omitempty"`
}

// BudgetDayCapParams sets the most native sessions may spend in a day, in US dollars
// at list price, in omni's own settings. Zero takes that cap away. omni.conf wins.
type BudgetDayCapParams struct {
	DayMaxDollars float64 `json:"dayMaxDollars"`
}

// Keys is what a person can do with provider keys. An interface because the daemon
// owns the keychain, and imports this package.
type Keys interface {
	ListKeys() KeyListResult
	AddKey(KeyAddParams) (KeyAddResult, error)
	ScopeKey(KeyScopeParams) (ProviderKey, error)
	RemoveKey(KeyRef) (KeyListResult, error)
	SetDayCap(BudgetDayCapParams) (BudgetCaps, error)
}

func (c *call) keys() (Keys, error) {
	if k, ok := c.s.cfg.Settings.(Keys); ok {
		return k, nil
	}
	return nil, fail(rpcServerError, CodeInternal, "this daemon doesn't keep provider keys")
}

func (c *call) keyList(Empty) (KeyListResult, error) {
	k, err := c.keys()
	if err != nil {
		return KeyListResult{}, err
	}
	return k.ListKeys(), nil
}

func (c *call) keyAdd(p KeyAddParams) (KeyAddResult, error) {
	k, err := c.keys()
	if err != nil {
		return KeyAddResult{}, err
	}
	return k.AddKey(p)
}

func (c *call) keyScope(p KeyScopeParams) (ProviderKey, error) {
	k, err := c.keys()
	if err != nil {
		return ProviderKey{}, err
	}
	return k.ScopeKey(p)
}

func (c *call) keyRemove(p KeyRef) (KeyListResult, error) {
	k, err := c.keys()
	if err != nil {
		return KeyListResult{}, err
	}
	return k.RemoveKey(p)
}

func (c *call) budgetSetDayCap(p BudgetDayCapParams) (BudgetCaps, error) {
	k, err := c.keys()
	if err != nil {
		return BudgetCaps{}, err
	}
	return k.SetDayCap(p)
}
