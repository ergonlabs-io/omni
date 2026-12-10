package daemon

import (
	"errors"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
)

// WrappedPlan is where a launch process's session sits among the others. It is
// worked out in the launch process, with or without a daemon, from the same project
// records and repo rules as a session the daemon starts.
type WrappedPlan struct {
	// Warning is what the user should hear, if anything. It is about the session,
	// not about the agent, which runs the same.
	Warning string
	// Notices go first in the session's log.
	Notices []event.Item
	// Bridge says this project's sessions have the bridge: the organization's policy
	// or the project's record turns it on, or nothing turns it off. It has no say
	// without the gate.
	Bridge bool
	// BridgeDefault says Bridge is on only because nothing said otherwise.
	BridgeDefault bool
	// BridgeOrg says the organization's policy decides Bridge, which a person's
	// flag can't change.
	BridgeOrg bool
	// Nudge says a person has turned nudging on for this project.
	Nudge bool
	// BridgeOff says the organization's policy keeps the bridge off, or that there is
	// no policy this enrolled device can trust: then nothing turns it on, --bridge
	// included.
	BridgeOff bool

	projectID event.ProjectID
	folders   []event.Folder
}

// PlanWrapped places a session running in path. It always returns a plan: a session
// that has no project goes on without one and says why, because neither is a reason
// to stop an agent. Its folders are only as good as the agent's own controls, which
// Session.folderEnforcement tells a client.
func PlanWrapped(home, path string) WrappedPlan { return planWrapped(home, path, nil) }

// planWrapped is PlanWrapped under an org's policy: nil is this device's.
func planWrapped(home, path string, orgStatus func() org.Status) WrappedPlan {
	s := NewProjects(home, nil)
	s.Org = orgStatus
	return s.planWrapped(event.SessionMeta{}, path)
}

// PreviewWrapped is PlanWrapped for a dry run, and makes nothing: a folder with no
// project yet is planned as the new project a launch would make, which has nothing
// set.
func PreviewWrapped(home, path string) WrappedPlan { return previewWrapped(home, path, nil) }

func previewWrapped(home, path string, orgStatus func() org.Status) WrappedPlan {
	s := NewProjects(home, nil)
	s.Org = orgStatus
	p, found, err := s.projects.Resolve(path)
	if err == nil && found {
		return s.planWrapped(event.SessionMeta{ProjectID: p.ID}, path)
	}
	if err == nil {
		err = s.projects.CheckNew(path)
	}
	if err == nil {
		_, err = s.orgPolicy() // as PlanSession reads it for a new project too
	}
	if err != nil {
		return s.noProjectPlan(err, path)
	}
	w := WrappedPlan{BridgeOff: s.bridgeForbidden(), BridgeOrg: s.bridgeOrgSet()}
	w.Bridge, w.BridgeDefault = s.bridgeOn("")
	return w
}

func (s *Projects) noProjectPlan(err error, path string) WrappedPlan {
	w := WrappedPlan{Warning: noProject(err, path), BridgeOff: s.bridgeForbidden()}
	w.BridgeOrg = s.bridgeOrgSet()
	w.Bridge, w.BridgeDefault = !w.BridgeOff, !w.BridgeOff && !w.BridgeOrg
	w.Notice("no_project", w.Warning)
	return w
}

func (s *Projects) planWrapped(in event.SessionMeta, path string) WrappedPlan {
	meta, ignored, err := s.PlanSession(in, path)
	if err != nil {
		return s.noProjectPlan(err, path)
	}
	w := WrappedPlan{projectID: meta.ProjectID, folders: meta.Folders, Nudge: s.nudgeOn(meta.ProjectID), BridgeOff: s.bridgeForbidden()}
	w.Bridge, w.BridgeDefault = s.bridgeOn(meta.ProjectID)
	w.BridgeOrg = s.bridgeOrgSet()
	if ignored != "" {
		w.Notice("repo_rule_ignored", ignored)
	}
	return w
}

// bridgeOn says whether a project's sessions have the bridge, and whether that is only
// the default. The organization's bridge setting is the answer wherever it has one,
// then the project's record. With neither, it is on: a record that can't be read says
// nothing, so it is on as well. An enrolled device with no policy it can trust has it
// off, as nothing may turn it on there.
func (s *Projects) bridgeOn(id event.ProjectID) (on, byDefault bool) {
	pol, err := s.orgPolicy()
	if err != nil {
		return false, false
	}
	if on, set := pol.SetValue("bridge"); set {
		return on, false
	}
	ps, _, err := s.projects.Settings(id)
	if err == nil {
		if on, set := ps.BridgeSet(); set {
			return on, false
		}
	}
	return true, true
}

// bridgeOrgSet says the organization's policy has a bridge setting.
func (s *Projects) bridgeOrgSet() bool {
	pol, err := s.orgPolicy()
	if err != nil {
		return false
	}
	_, set := pol.SetValue("bridge")
	return set
}

// bridgeForbidden says nothing may turn the bridge on: the org keeps it off, or this
// enrolled device has no org policy it can trust.
func (s *Projects) bridgeForbidden() bool {
	pol, err := s.orgPolicy()
	if err != nil {
		return true
	}
	on, set := pol.SetValue("bridge")
	return set && !on
}

// nudgeOn says whether a project has nudging turned on. One that can't be read
// doesn't.
func (s *Projects) nudgeOn(id event.ProjectID) bool {
	ps, _, err := s.projects.Settings(id)
	return err == nil && ps.Nudge()
}

func noProject(err error, path string) string {
	if errors.Is(err, project.ErrTooBroad) {
		return fmt.Sprintf("%s is too broad to be a project, so this session has none. "+
			"It is still listed; start it in a repo or a folder of its own to put it in one", path)
	}
	return fmt.Sprintf("this session has no project: %v", err)
}

// Notice adds a warning to go first in the session's log. One that can't be given an
// ID isn't worth stopping for.
func (w *WrappedPlan) Notice(code, text string) {
	if id, err := randomItemID(); err == nil {
		w.Notices = append(w.Notices, event.Item{ID: id, Body: event.Notice{Level: "warn", Code: code, Text: text}})
	}
}

// Info adds a note to go first in the session's log, for something a person should
// be able to find later rather than something to warn about.
func (w *WrappedPlan) Info(code, text string) {
	if id, err := randomItemID(); err == nil {
		w.Notices = append(w.Notices, event.Item{ID: id, Body: event.Notice{Level: "info", Code: code, Text: text}})
	}
}

// Fill puts the plan in a session's meta, whose ID is set.
func (w WrappedPlan) Fill(meta *event.SessionMeta) {
	meta.ProjectID, meta.Folders = w.projectID, w.folders
}

// Folders are the session's, as it starts with them.
func (w WrappedPlan) Folders() []event.Folder { return w.folders }
