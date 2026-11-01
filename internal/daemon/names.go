package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Names is what the daemon calls things: this device, and each session by address.
// It puts an address together when one is asked for, so a project rename shows at
// once in every session, running or not, and the logs only ever hold IDs (D35).
type Names struct {
	home     string
	names    *address.Store
	projects *project.Store
	sessions sessionlog.Store
	device   atomic.Pointer[string] // a name that has been set can't change, so it's kept
}

// NewNames returns the names under an omni home.
func NewNames(home string, sessions sessionlog.Store) *Names {
	return &Names{home: home, names: address.NewStore(home), projects: project.NewStore(home), sessions: sessions}
}

// Device is this device's name. Until one is set it is looked for each time, since
// `omni device` sets it without a daemon's help, and until then it's the host's.
func (n *Names) Device() string {
	if name := n.device.Load(); name != nil {
		return *name
	}
	name, ok, err := identity.DeviceName(n.home)
	if err != nil || !ok {
		return identity.DefaultDeviceName()
	}
	n.device.Store(&name)
	return name
}

// Of is what to call a session now: the name it was given, which is empty if it has
// none in the store, and its address.
func (n *Names) Of(id event.SessionID, projectID event.ProjectID) (string, string) {
	name := n.names.Name(id)
	a := address.Address{Device: n.Device(), Session: address.Segment(string(id), name)}
	if projectID != "" {
		a.Project = n.projects.NameOf(projectID)
	}
	return name, a.String()
}

// Check reports whether a session with this ID could start with this name.
func (n *Names) Check(id event.SessionID, name string) error { return n.names.Check(id, name) }

// Name gives a session a name, or a new one. Its address until now keeps working.
func (n *Names) Name(id event.SessionID, name string) error { return n.names.SetName(id, name) }

// Bury tombstones sessions' addresses.
func (n *Names) Bury(sessions map[event.SessionID]event.ProjectID) error {
	return n.names.Bury(sessions)
}

// Resolve finds the session an address means: by its name, by a name it used to have
// or by its ID, under its project's name or a name the project used to have. A bare
// name means this device. A session's name is unique on the daemon, but the rest of
// the address has to be right too, or an address nobody was given would work.
//
// An address that means nothing is sessionlog.ErrNotFound, one that was deleted is
// address.ErrGone, and one on another device is address.ErrElsewhere.
func (n *Names) Resolve(ctx context.Context, s string) (event.SessionID, error) {
	a, err := address.Parse(s)
	if err != nil {
		return "", err
	}
	if a.Device != "" && a.Device != n.Device() {
		return "", fmt.Errorf("%w: %s", address.ErrElsewhere, a.Device)
	}
	id, stone, err := n.names.Lookup(a.Session)
	if err != nil {
		return "", err
	}
	if stone != nil {
		if !n.inProject(a, stone.Project) {
			return "", sessionlog.ErrNotFound
		}
		return "", fmt.Errorf("%w: %s", address.ErrGone, s)
	}
	if id == "" {
		id = event.SessionID(a.Session)
	}
	meta, err := n.sessions.Get(ctx, id)
	if errors.Is(err, sessionlog.ErrInvalidID) {
		return "", sessionlog.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if !n.inProject(a, meta.ProjectID) {
		return "", sessionlog.ErrNotFound
	}
	return meta.ID, nil
}

// inProject says whether an address's middle part is this project. A bare name has
// no opinion.
func (n *Names) inProject(a address.Address, id event.ProjectID) bool {
	switch {
	case a.Device == "":
		return true
	case a.Project == "":
		return id == ""
	}
	p, err := n.projects.Named(a.Project)
	return err == nil && p.ID == id
}
