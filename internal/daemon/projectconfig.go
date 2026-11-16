package daemon

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/project"
)

var _ api.ProjectConfig = (*Projects)(nil)

// find returns the project a reference names: by ID, or the project holding a path.
// A path no project holds is not found, as reading settings never creates a project.
func (s *Projects) find(ref api.ProjectConfigRef) (project.Project, error) {
	if ref.ProjectID != "" {
		return s.projects.Get(ref.ProjectID)
	}
	p, ok, err := s.projects.Resolve(ref.Path)
	if err != nil {
		return project.Project{}, err
	}
	if !ok {
		return project.Project{}, fmt.Errorf("%w: no project holds %s", project.ErrNotFound, ref.Path)
	}
	return p, nil
}

// ProjectConfig implements api.ProjectConfig. Its entries are what a native session
// in the project would run with, each with the layer that set it.
func (s *Projects) ProjectConfig(ref api.ProjectConfigRef) (api.ProjectConfigResult, error) {
	p, err := s.find(ref)
	if err != nil {
		return api.ProjectConfigResult{}, err
	}
	out := api.ProjectConfigResult{
		Project: p, Settings: p.Settings, Rev: p.SettingsRev,
		Entries: []api.ProjectConfigEntry{}, Tightened: []api.ProjectTightening{},
		Keys: config.ProjectSettingKeys(), Note: api.AppliesNote,
	}
	eff, err := s.effective(p)
	if err != nil {
		// The text is still worth showing, so it can be mended: say why it doesn't
		// apply instead of what it would do.
		out.Note = fmt.Sprintf("these settings can't be applied, so sessions in this project won't start until they're mended: %v", err)
		return out, nil
	}
	for _, r := range eff.Rows() {
		out.Entries = append(out.Entries, api.ProjectConfigEntry{Key: r.Path, Value: r.Value, Source: r.Source, Layer: LayerOf(r.Source)})
	}
	for _, t := range eff.Tightened {
		out.Tightened = append(out.Tightened, api.ProjectTightening{Key: t.Path, Wanted: t.Wanted, Kept: t.Kept, By: t.By})
	}
	return out, nil
}

// effective is config for a native session in p, as the daemon would load it.
func (s *Projects) effective(p project.Project) (*config.Effective, error) {
	if s.Config != nil {
		return s.Config(p.ID)
	}
	return config.LoadFromWith(s.home, NativeAgent, config.AgentDefaults{}, config.LoadOptions{Project: p.Layer()})
}

// WriteProjectConfig implements api.ProjectConfig. A change that loosens anything is
// refused unless confirm says a person agreed, and every change is logged before it
// is written, so a loosening is never in effect without a line saying who made it.
func (s *Projects) WriteProjectConfig(ref api.ProjectConfigRef, by, method string, ifRev *int64, confirm bool, change func(string) (string, error)) (api.ProjectConfigWriteResult, error) {
	p, err := s.find(ref)
	if err != nil {
		return api.ProjectConfigWriteResult{}, err
	}
	if ifRev != nil && *ifRev != p.SettingsRev {
		return api.ProjectConfigWriteResult{}, fmt.Errorf("%w: at revision %d, not %d", project.ErrSettingsChanged, p.SettingsRev, *ifRev)
	}
	text, err := change(p.Settings)
	if err != nil {
		return api.ProjectConfigWriteResult{}, err
	}
	loosened, err := s.checkSettings(p.Settings, text)
	if err != nil {
		return api.ProjectConfigWriteResult{}, err
	}
	if len(loosened) > 0 && !confirm {
		return api.ProjectConfigWriteResult{}, api.ConfirmationRequired(loosened)
	}
	if loosened == nil {
		loosened = []config.Loosening{}
	}
	if text == p.Settings {
		return api.ProjectConfigWriteResult{Project: p, Loosened: loosened, Note: api.AppliesNote}, nil
	}
	if err := s.projects.LogChange(p.ID, project.Change{SharingBefore: sharingOf(p.Settings), SharingAfter: sharingOf(text), By: by, Method: method, Rev: p.SettingsRev + 1, Loosened: loosened, Confirmed: len(loosened) > 0}); err != nil {
		return api.ProjectConfigWriteResult{}, fmt.Errorf("project settings: the change wasn't made, as it couldn't be logged: %w", err)
	}
	updated, err := s.projects.SetSettings(p.ID, text, p.SettingsRev)
	if err != nil {
		return api.ProjectConfigWriteResult{}, err
	}
	return api.ProjectConfigWriteResult{Project: updated, Loosened: loosened, Note: api.AppliesNote}, nil
}

// checkSettings checks new settings the way a session would take them, and says what
// they loosen compared with old.
func (s *Projects) checkSettings(old, text string) ([]config.Loosening, error) {
	if err := s.projects.CheckSettings(text); err != nil {
		return nil, err
	}
	ps, err := config.ParseProjectSettings(text)
	if err != nil {
		return nil, err
	}
	if s.validateSharing != nil {
		// Only entries this write adds or raises are resolved: an entry for a client
		// revoked since it was written is stale, not a reason to refuse an unrelated
		// change, and the owner can still remove it. The whole list is checked for shape.
		if err := config.CheckSharing(ps.Sharing()); err != nil {
			return nil, err
		}
		was := sharingOf(old)
		var fresh []event.SharingEntry
		for _, e := range ps.Sharing() {
			if !slices.Contains(was, e) {
				fresh = append(fresh, e)
			}
		}
		if err := s.validateSharing(fresh); err != nil {
			return nil, err
		}
	} else if len(ps.Sharing()) > 0 {
		return nil, fmt.Errorf("%w: sharing requires the daemon's audience registry", project.ErrSettings)
	}
	if _, err := policy.ParseList("project settings policy", ps.Policy()); err != nil {
		return nil, fmt.Errorf("%w: policy: %w", project.ErrSettings, err)
	}
	return config.ProjectLoosenings(s.home, old, text)
}

// ProjectConfigHistory implements api.ProjectConfig.
func (s *Projects) ProjectConfigHistory(ref api.ProjectConfigRef) (api.ProjectConfigHistoryResult, error) {
	p, err := s.find(ref)
	if err != nil {
		return api.ProjectConfigHistoryResult{}, err
	}
	changes, err := s.projects.History(p.ID)
	return api.ProjectConfigHistoryResult{Changes: changes}, err
}

// UpdateProject changes a project. Running sessions are unaffected, because each
// has its own copy of the folders. Defaults are the first shape of project settings,
// and a change through them that loosens anything needs confirming and is logged, as
// it would be through project.config.
func (s *Projects) UpdateProject(id event.ProjectID, u project.Update) (project.Project, error) {
	if u.Defaults == nil {
		return s.projects.Update(id, u)
	}
	p, err := s.projects.Get(id)
	if err != nil {
		return project.Project{}, err
	}
	next := p.Defaults
	next.Model, next.Bridge, next.Nudge = u.Defaults.Model, u.Defaults.Bridge, u.Defaults.Nudge
	text := p.Settings
	for _, kv := range []struct {
		key, value string
		on         bool
	}{{"native.model", tomlString(next.Model), next.Model != ""}, {"bridge", "true", next.Bridge}, {"nudge", "true", next.Nudge}} {
		if kv.on {
			text, err = config.SetProjectSetting(text, kv.key, kv.value)
		} else {
			text, err = config.UnsetProjectSetting(text, kv.key)
		}
		if err != nil {
			return project.Project{}, err
		}
	}
	loosened, err := s.checkSettings(p.Settings, text)
	if err != nil {
		return project.Project{}, err
	}
	if len(loosened) > 0 && !u.Confirmed {
		return project.Project{}, api.ConfirmationRequired(loosened)
	}
	if text != p.Settings {
		if err := s.projects.LogChange(id, project.Change{By: u.By, Method: "project.update", Rev: p.SettingsRev + 1, Loosened: loosened, Confirmed: len(loosened) > 0}); err != nil {
			return project.Project{}, fmt.Errorf("project settings: the change wasn't made, as it couldn't be logged: %w", err)
		}
	}
	return s.projects.Update(id, u)
}

// tomlString quotes s as a TOML basic string, which a JSON string is.
func tomlString(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

// LayerOf names the layer a source label stands for: builtin, global, repo, project,
// env or command.
func LayerOf(source string) string {
	file, _, _ := strings.Cut(source, ":")
	switch {
	case source == "(built-in default)":
		return "builtin"
	case config.IsProjectSource(source):
		return "project"
	case source == config.OverrideSource, source == "command line", strings.HasPrefix(source, "(cli"):
		return "command"
	case strings.HasPrefix(source, "$"), strings.HasPrefix(source, "(env"):
		return "env"
	case filepath.Base(file) == ".omni.conf":
		return "repo"
	}
	return "global"
}

func sharingOf(text string) []event.SharingEntry {
	ps, err := config.ParseProjectSettings(text)
	if err != nil {
		return nil
	}
	return ps.Sharing()
}
