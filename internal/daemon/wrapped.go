package daemon

import (
	"errors"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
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

	projectID event.ProjectID
	folders   []event.Folder
	project   string // its name, for the address
}

// PlanWrapped places a session running in path. It always returns a plan: a session
// that has no project goes on without one and says why, because neither is a reason
// to stop an agent. Its folders are only as good as the agent's own controls, which
// Session.folderEnforcement tells a client.
func PlanWrapped(home, path string) WrappedPlan {
	s := NewProjects(home, nil)
	meta, ignored, err := s.PlanSession(event.SessionMeta{}, path)
	var p project.Project
	if err == nil {
		p, err = s.GetProject(meta.ProjectID)
	}
	if err != nil {
		w := WrappedPlan{Warning: noProject(err, path)}
		w.notice("no_project", w.Warning)
		return w
	}
	w := WrappedPlan{projectID: p.ID, folders: meta.Folders, project: p.Name}
	if ignored != "" {
		w.notice("repo_rule_ignored", ignored)
	}
	return w
}

func noProject(err error, path string) string {
	if errors.Is(err, project.ErrTooBroad) {
		return fmt.Sprintf("%s is too broad to be a project, so this session has none. "+
			"It is still listed; start it in a repo or a folder of its own to put it in one", path)
	}
	return fmt.Sprintf("this session has no project: %v", err)
}

// notice adds a notice. One that can't be given an ID isn't worth stopping for.
func (w *WrappedPlan) notice(code, text string) {
	if id, err := randomItemID(); err == nil {
		w.Notices = append(w.Notices, event.Item{ID: id, Body: event.Notice{Level: "warn", Code: code, Text: text}})
	}
}

// Fill puts the plan in a session's meta, whose ID is set. The address is what a
// peer will call the session: person-device/project/session, with this device's
// name for now, since a device has no person until pairing gives it one. A session
// with no project has no middle part to give, and so has two parts.
//
// It is copied at the start like the folders are, so renaming the project leaves a
// running session with the old name, which stays an alias of the project.
func (w WrappedPlan) Fill(meta *event.SessionMeta) {
	meta.ProjectID, meta.Folders = w.projectID, w.folders
	meta.Address = deviceName() + "/" + string(meta.ID)
	if w.project != "" {
		meta.Address = deviceName() + "/" + w.project + "/" + string(meta.ID)
	}
}
