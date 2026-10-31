package daemon

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// nativeAgent is what config is loaded for: no agent, so nothing per-agent applies.
const nativeAgent = "native"

// Models picks native sessions' models and APIs from config. It reads config every
// time, because the daemon outlives a change to it, and a person who has just added
// a key expects that to be the end of the problem.
type Models struct {
	Home string
}

// Default is the model of a session that names none, or nothing if config has none.
// A config that can't be read has none: Provider is what reports that.
func (m Models) Default() string {
	eff, err := config.LoadFrom(m.Home, nativeAgent)
	if err != nil {
		return ""
	}
	if eff.NativeModel.V != "" {
		return eff.NativeModel.V
	}
	return eff.Backends.V[eff.NativeBackend.V].Model
}

// Provider builds the API a session calls, and says if that took
// native.allow_real_credentials. What it returns as an error is what the person
// sees in the session's log, so it says what to do.
func (m Models) Provider(meta event.SessionMeta) (provider.Provider, bool, error) {
	eff, err := config.LoadFrom(m.Home, nativeAgent)
	if err != nil {
		return nil, false, err
	}
	if meta.Model == "" {
		return nil, false, errors.New("this session has no model: set native.model in omni.conf, or name one when you create it")
	}
	hold := credentialHold(eff, meta.Model)
	if hold != nil && !eff.NativeRealCredentials.V {
		return nil, false, hold
	}
	p, err := provider.ForModel(eff, meta.Model)
	return p, hold != nil, err
}

// Account names the provider account a family's requests count against, and gives
// its limit. A backend is an account of its own, and otherwise the family is: there is
// one key per family. It reads config every time, so a new limit applies from a
// session's next run. A config that can't be read has no limit to give, and Provider
// is what reports that.
func (m Models) Account(family string) (string, int) {
	eff, err := config.LoadFrom(m.Home, nativeAgent)
	if err != nil {
		return family, 0
	}
	name := family
	if eff.NativeBackend.V != "" {
		name = eff.NativeBackend.V
	}
	if n, ok := eff.NativeProviderMaxInflight.V[name]; ok {
		return name, n
	}
	return name, eff.NativeMaxInflight.V
}

// TreeLimits says how far a tree of nested sessions can go. A config that can't be
// read has nothing to say, and the defaults hold.
func (m Models) TreeLimits() api.TreeLimits {
	eff, err := config.LoadFrom(m.Home, nativeAgent)
	if err != nil {
		return api.DefaultTreeLimits()
	}
	return api.TreeLimits{
		MaxDepth:  eff.NativeMaxDepth.V,
		MaxTokens: eff.NativeTreeMaxTokens.V,
		MaxWall:   time.Duration(eff.NativeTreeMaxMinutes.V) * time.Minute,
	}
}

// holdFix is how to run a native session while the hold is on.
const holdFix = "omni keeps real provider credentials from native sessions until their sandbox has had an independent review. " +
	"Set native.backend in omni.conf to a [backends] entry at a loopback address, such as http://127.0.0.1:11434, with no api_key_env"

// credentialHold says why config would hand a native session a real credential, or
// nil if it wouldn't. It runs before anything reads one, so it is the same whether
// the key is in the environment, in ~/.omni/credentials, or not there at all.
//
// A server on this machine stays allowed, because no key goes to it. A key does, if
// the backend names one: nothing says that variable isn't a real key, or that what's
// listening doesn't pass it on. Config ForModel refuses gets past here, and reads no
// credential.
func credentialHold(eff *config.Effective, model string) error {
	name := eff.NativeBackend.V
	if name == "" {
		family, ok := provider.FamilyOf(model)
		if !ok {
			return nil
		}
		return familyHold(family)
	}
	b, ok := eff.Backends.V[name]
	if !ok {
		return nil
	}
	return backendHold(b)
}

func familyHold(family string) error {
	return fmt.Errorf("native sessions can't call the %s API: %s", family, holdFix)
}

func backendHold(b config.Backend) error {
	if !onLoopback(b.BaseURL) {
		return fmt.Errorf("native.backend %q isn't at a loopback address: %s", b.Name, holdFix)
	}
	if b.APIKeyEnv != "" {
		return fmt.Errorf("native.backend %q names api_key_env: %s", b.Name, holdFix)
	}
	return nil
}

// onLoopback reports whether a URL's host is a loopback address. Only an address
// counts. A name, even localhost, is whatever the resolver says it is.
func onLoopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}
