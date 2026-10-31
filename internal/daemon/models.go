package daemon

import (
	"errors"

	"github.com/ergonlabs-io/omni/internal/config"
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

// Provider builds the API a session calls. What it returns as an error is what the
// person sees in the session's log, so it says what to do.
func (m Models) Provider(meta event.SessionMeta) (provider.Provider, error) {
	eff, err := config.LoadFrom(m.Home, nativeAgent)
	if err != nil {
		return nil, err
	}
	if meta.Model == "" {
		return nil, errors.New("this session has no model: set native.model in omni.conf, or name one when you create it")
	}
	return provider.ForModel(eff, meta.Model)
}
