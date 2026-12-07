package api

import (
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// Project settings over the protocol. A project's settings are its own layer of
// configuration, in omni.conf's names, applied to every session in the project: see
// config.ProjectLayer. These calls read and change them, and say for every value what
// set it, so a client can build a settings screen without knowing the layers.

// CodeConfirmationRequired is a change to project settings that loosens something a
// person has to agree to: the bridge or the network on, a folder more to write, a
// bigger cap or none, a more permissive rule. data.loosened says what. Sending the
// same call again with confirm makes the change, and logs it.
const CodeConfirmationRequired = "confirmation_required"

// CodeSettingsChanged is a write made against a settingsRev that is no longer the
// latest: read the settings again and redo the change on what is there now.
const CodeSettingsChanged = "settings_changed"

// ConfirmationRequired is the error for a loosening sent without confirm.
func ConfirmationRequired(loosened []config.Loosening) *Error {
	e := fail(rpcServerError, CodeConfirmationRequired, "this change loosens what sessions in the project may do, and needs confirming: %s", describeLoosened(loosened))
	e.Data.Loosened = loosened
	return e
}

func describeLoosened(loosened []config.Loosening) string {
	out := ""
	for i, l := range loosened {
		if i > 0 {
			out += "; "
		}
		out += l.String()
	}
	return out
}

// AppliesNote is what every write says about when it takes effect.
const AppliesNote = "Changes apply when a session next starts. A running native session picks up a new model and budget at its next turn, and logs that it did. " +
	"A running Claude Code or Codex session keeps the flags it was launched with until it is relaunched. Sharing changes apply immediately and close named-client connections; reconnect to refresh access."

type (
	// ProjectConfigRef names a project, by ID or by an absolute path it holds.
	ProjectConfigRef struct {
		ProjectID event.ProjectID `json:"projectId,omitempty"`
		Path      string          `json:"path,omitempty"`
	}
	// ProjectConfigEntry is one effective value for a session in the project, and
	// what set it. layer is one of builtin, global, repo, project, env, command and org,
	// and source names the file, variable or project.
	ProjectConfigEntry struct {
		Key    string `json:"key"`
		Value  string `json:"value"`
		Layer  string `json:"layer"`
		Source string `json:"source"`
		// Experimental is a key outside the 1.0 promise, which may be renamed or go.
		Experimental bool `json:"experimental,omitempty"`
	}
	// ProjectTightening is a project value a tighter lower layer kept from applying.
	ProjectTightening struct {
		Key    string `json:"key"`
		Wanted string `json:"wanted"`
		Kept   string `json:"kept"`
		By     string `json:"by"`
	}
	// ProjectConfigResult is a project's settings: the text as stored, with the
	// revision to send back with a change, and every effective value of a native
	// session in it with its layer. keys are what settings may hold.
	ProjectConfigResult struct {
		Project   project.Project      `json:"project"`
		Settings  string               `json:"settings"`
		Rev       int64                `json:"rev"`
		Entries   []ProjectConfigEntry `json:"entries"`
		Tightened []ProjectTightening  `json:"tightened"`
		Keys      []string             `json:"keys"`
		Note      string               `json:"note"`
		// SharingNotes are the project's sharing entries that reach nobody now:
		// unkeyed or stale peer: entries, devices not marked as the person's own,
		// revoked clients and devices.
		SharingNotes []SharingNote `json:"sharingNotes,omitempty"`
	}
	// ProjectConfigSetParams sets one key. value is TOML, as written after `key = `,
	// and a bare word is a string. ifRev, when given, has to be the settings' current
	// rev. confirm agrees to whatever the change loosens.
	ProjectConfigSetParams struct {
		ProjectConfigRef
		Key     string `json:"key"`
		Value   string `json:"value"`
		IfRev   *int64 `json:"ifRev,omitempty"`
		Confirm bool   `json:"confirm,omitempty"`
	}
	// ProjectConfigUnsetParams takes one key out.
	ProjectConfigUnsetParams struct {
		ProjectConfigRef
		Key     string `json:"key"`
		IfRev   *int64 `json:"ifRev,omitempty"`
		Confirm bool   `json:"confirm,omitempty"`
	}
	// ProjectConfigReplaceParams replaces the whole of a project's settings, as edit
	// and import do. Empty settings clear them.
	ProjectConfigReplaceParams struct {
		ProjectConfigRef
		Settings string `json:"settings"`
		IfRev    *int64 `json:"ifRev,omitempty"`
		Confirm  bool   `json:"confirm,omitempty"`
	}
	// ProjectConfigWriteResult is a project after a change, what it loosened, and
	// when it applies.
	ProjectConfigWriteResult struct {
		Project  project.Project    `json:"project"`
		Loosened []config.Loosening `json:"loosened"`
		Note     string             `json:"note"`
	}
	// ProjectConfigHistoryResult is a project's settings log, oldest first.
	ProjectConfigHistoryResult struct {
		Changes []project.Change `json:"changes"`
	}
)

// ProjectConfig is the part of Projects that keeps project settings.
type ProjectConfig interface {
	ProjectConfig(ref ProjectConfigRef) (ProjectConfigResult, error)
	// WriteProjectConfig changes a project's settings with change, which gets the text
	// as it is and returns the new text. by names who asked and method what for, both
	// for the log.
	WriteProjectConfig(ref ProjectConfigRef, by, method string, ifRev *int64, confirm bool, change func(string) (string, error)) (ProjectConfigWriteResult, error)
	ProjectConfigHistory(ref ProjectConfigRef) (ProjectConfigHistoryResult, error)
}

func (c *call) projectConfigs() (ProjectConfig, error) {
	pc, ok := c.s.cfg.Projects.(ProjectConfig)
	if !ok {
		return nil, fail(rpcServerError, CodeInternal, "this daemon keeps no project settings")
	}
	return pc, nil
}

func checkRef(ref ProjectConfigRef) error {
	switch {
	case ref.ProjectID == "" && ref.Path == "":
		return invalidParams("projectId or path is required")
	case ref.Path != "" && !filepath.IsAbs(ref.Path):
		return invalidParams("path %q is not absolute", ref.Path)
	}
	return nil
}

func (c *call) projectConfigGet(p ProjectConfigRef) (ProjectConfigResult, error) {
	if err := checkRef(p); err != nil {
		return ProjectConfigResult{}, err
	}
	pc, err := c.projectConfigs()
	if err != nil {
		return ProjectConfigResult{}, err
	}
	out, err := pc.ProjectConfig(p)
	if err != nil {
		return out, err
	}
	if ps, perr := config.ParseProjectSettings(out.Settings); perr == nil {
		out.SharingNotes = c.s.sharingNotes(ps.Sharing())
		for i := range out.SharingNotes {
			out.SharingNotes[i].ProjectID = out.Project.ID
		}
	}
	return out, nil
}

func (c *call) projectConfigSet(p ProjectConfigSetParams) (ProjectConfigWriteResult, error) {
	if err := checkRef(p.ProjectConfigRef); err != nil {
		return ProjectConfigWriteResult{}, err
	}
	if p.Key == "" {
		return ProjectConfigWriteResult{}, invalidParams("key is required")
	}
	pc, err := c.projectConfigs()
	if err != nil {
		return ProjectConfigWriteResult{}, err
	}
	return c.changeProjectSettings(pc, p.ProjectConfigRef, "project.config.set", p.IfRev, p.Confirm, func(text string) (string, error) {
		return config.SetProjectSetting(text, p.Key, p.Value)
	})
}

func (c *call) projectConfigUnset(p ProjectConfigUnsetParams) (ProjectConfigWriteResult, error) {
	if err := checkRef(p.ProjectConfigRef); err != nil {
		return ProjectConfigWriteResult{}, err
	}
	if p.Key == "" {
		return ProjectConfigWriteResult{}, invalidParams("key is required")
	}
	pc, err := c.projectConfigs()
	if err != nil {
		return ProjectConfigWriteResult{}, err
	}
	return c.changeProjectSettings(pc, p.ProjectConfigRef, "project.config.unset", p.IfRev, p.Confirm, func(text string) (string, error) {
		return config.UnsetProjectSetting(text, p.Key)
	})
}

func (c *call) projectConfigReplace(p ProjectConfigReplaceParams) (ProjectConfigWriteResult, error) {
	if err := checkRef(p.ProjectConfigRef); err != nil {
		return ProjectConfigWriteResult{}, err
	}
	pc, err := c.projectConfigs()
	if err != nil {
		return ProjectConfigWriteResult{}, err
	}
	return c.changeProjectSettings(pc, p.ProjectConfigRef, "project.config.replace", p.IfRev, p.Confirm, func(string) (string, error) {
		return p.Settings, nil
	})
}

func (c *call) projectConfigHistory(p ProjectConfigRef) (ProjectConfigHistoryResult, error) {
	if err := checkRef(p); err != nil {
		return ProjectConfigHistoryResult{}, err
	}
	pc, err := c.projectConfigs()
	if err != nil {
		return ProjectConfigHistoryResult{}, err
	}
	return pc.ProjectConfigHistory(p)
}
