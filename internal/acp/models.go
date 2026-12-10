package acp

import (
	"crypto/rand"
	"encoding/json"
	"slices"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// modelConfigID is the id of the one session config option omni offers: the
// session's model, as ACP's "model" category.
const modelConfigID = "model"

// ConfigOption is an ACP session config option of type select. Options holds either
// []SelectOption or []SelectGroup, never both.
type ConfigOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	Category     string `json:"category,omitempty"`
	Type         string `json:"type"`
	CurrentValue string `json:"currentValue"`
	Options      any    `json:"options"`
}

type SelectOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type SelectGroup struct {
	Group   string         `json:"group"`
	Name    string         `json:"name"`
	Options []SelectOption `json:"options"`
}

// configOptions is what a session offers an editor to set: its model, if it can go
// on with another. A wrapped agent picks its own, so it offers nothing.
func (s *Server) configOptions(id event.SessionID) ([]ConfigOption, error) {
	var menu api.SessionModelsResult
	if err := s.Backend.Call(s.ctx, "session.models", api.SessionRef{SessionID: id}, &menu); err != nil {
		return nil, err
	}
	if !menu.Switchable || menu.Current == "" {
		return []ConfigOption{}, nil
	}
	return []ConfigOption{modelOption(menu)}, nil
}

// modelOption is the model select: grouped by provider, in the daemon's order, when
// there is more than one group. The session's model is always among the options, so
// currentValue is one of them: one the list doesn't have is a group of its own.
func modelOption(menu api.SessionModelsResult) ConfigOption {
	o := ConfigOption{ID: modelConfigID, Name: "Model", Category: "model", Type: "select", CurrentValue: menu.Current,
		Description: "Applies from the next turn. The prompt cache starts over on the new model."}
	byProvider := map[string][]SelectOption{}
	var order []string // providers in the order the daemon lists them, then any it doesn't
	for _, p := range menu.Providers {
		order = append(order, p.Name)
	}
	have := false
	for _, m := range menu.Models {
		if _, seen := byProvider[m.Provider]; !seen && !slices.Contains(order, m.Provider) {
			order = append(order, m.Provider)
		}
		byProvider[m.Provider] = append(byProvider[m.Provider], SelectOption{Value: m.Model, Name: m.Model})
		have = have || m.Model == menu.Current
	}
	var groups []SelectGroup
	if !have {
		groups = append(groups, SelectGroup{Group: "current", Name: "This session's model", Options: []SelectOption{{Value: menu.Current, Name: menu.Current}}})
	}
	for _, name := range order {
		opts := byProvider[name]
		if len(opts) == 0 {
			continue
		}
		label := name
		if i := slices.IndexFunc(menu.Providers, func(p api.ModelProvider) bool { return p.Name == name }); i >= 0 && menu.Providers[i].Label != "" {
			label = menu.Providers[i].Label
		}
		groups = append(groups, SelectGroup{Group: name, Name: label, Options: opts})
	}
	if len(groups) == 1 {
		o.Options = groups[0].Options
	} else {
		o.Options = groups
	}
	return o
}

// setConfigOption handles session/set_config_option: the model, from the next turn.
func (s *Server) setConfigOption(raw json.RawMessage) (any, error) {
	p, err := params[struct {
		SessionID event.SessionID `json:"sessionId"`
		ConfigID  string          `json:"configId"`
		Value     json.RawMessage `json:"value"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.native(p.SessionID); err != nil {
		return nil, err
	}
	if p.ConfigID != modelConfigID {
		return nil, invalid("unknown config option: " + p.ConfigID)
	}
	var model string
	if json.Unmarshal(p.Value, &model) != nil || model == "" {
		return nil, invalid("the model option takes a model's name")
	}
	var result api.SessionResult
	if err := s.Backend.Call(s.ctx, "session.setModel", api.SetSessionModelParams{SessionID: p.SessionID, Model: model, ClientMsgID: rand.Text()}, &result); err != nil {
		return nil, err
	}
	opts, err := s.configOptions(p.SessionID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"configOptions": opts}, nil
}

// notifyConfig tells the editor a session's options changed, as a switch from
// another client does. Its error is only the editor's connection: options the
// daemon can't list now are logged and skipped, as the next switch says them again.
func (s *Server) notifyConfig(id event.SessionID) error {
	opts, err := s.configOptions(id)
	if err != nil {
		s.logf("session %s: the model menu after a switch: %v", id, err)
		return nil
	}
	raw, _ := json.Marshal(map[string]any{"sessionId": id, "update": map[string]any{"sessionUpdate": "config_option_update", "configOptions": opts}})
	return s.send(message{Method: "session/update", Params: raw})
}

// optionsOrNone is configOptions for a session already loaded: one the daemon can't
// list models for now offers none, rather than fail a load that worked and leave
// the editor told it didn't.
func (s *Server) optionsOrNone(id event.SessionID) []ConfigOption {
	opts, err := s.configOptions(id)
	if err != nil {
		s.logf("session %s: its model menu: %v", id, err)
		return []ConfigOption{}
	}
	return opts
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}
