package acp

import (
	"crypto/rand"
	"encoding/json"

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

// modelOption is the model select: grouped by provider when there is more than one,
// with the session's model always among them, so currentValue is one of its values.
func modelOption(menu api.SessionModelsResult) ConfigOption {
	o := ConfigOption{ID: modelConfigID, Name: "Model", Category: "model", Type: "select", CurrentValue: menu.Current,
		Description: "Applies from the next turn. The prompt cache starts over on the new model."}
	byProvider := map[string][]SelectOption{}
	have := false
	for _, m := range menu.Models {
		byProvider[m.Provider] = append(byProvider[m.Provider], SelectOption{Value: m.Model, Name: m.Model})
		have = have || m.Model == menu.Current
	}
	var groups []SelectGroup
	for _, p := range menu.Providers {
		if opts := byProvider[p.Name]; len(opts) > 0 {
			name := p.Label
			if name == "" {
				name = p.Name
			}
			groups = append(groups, SelectGroup{Group: p.Name, Name: name, Options: opts})
			delete(byProvider, p.Name)
		}
	}
	for name, opts := range byProvider { // a model whose provider isn't listed
		groups = append(groups, SelectGroup{Group: name, Name: name, Options: opts})
	}
	if !have {
		current := SelectOption{Value: menu.Current, Name: menu.Current}
		if len(groups) == 0 {
			groups = []SelectGroup{{Group: "current", Name: "Current", Options: nil}}
		}
		groups[0].Options = append([]SelectOption{current}, groups[0].Options...)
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
// another client does.
func (s *Server) notifyConfig(id event.SessionID) error {
	opts, err := s.configOptions(id)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]any{"sessionId": id, "update": map[string]any{"sessionUpdate": "config_option_update", "configOptions": opts}})
	return s.send(message{Method: "session/update", Params: raw})
}
