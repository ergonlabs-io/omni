package profile

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Reach is what one launch of an agent should reach. A wrapped agent is only as
// strong as its own controls, so Limit tells it as much of this as it can be told and
// says what's left.
type Reach struct {
	// Dir is where the agent starts, which it treats as its own.
	Dir string
	// Folders are the session's, as it starts with them. Anything but rw is read-only
	// at most, and a held name reaches nothing.
	Folders []event.Folder
	// Deny is kept from the agent's tools altogether.
	Deny []string
	// Args are the agent's own arguments for this launch, read and never changed.
	Args []string
	// Env is the user's [env] config, which the agent is launched with.
	Env map[string]string
}

// Limits is what a launch was told.
type Limits struct {
	// Args go before anything the user typed, which can still override them.
	Args []string
	// Gaps say, in plain words, which read-only folders the agent can't keep
	// read-only and why. They are for the person, at the start of the session.
	Gaps []string
	// Reachable says, in plain words, what of Deny the agent's tools can still reach
	// and why. It is for the person, at the start of the session.
	Reachable []string
	// Notes say what omni chose for the agent where the person's own settings didn't
	// say. They are for the person too, at the start of the session.
	Notes []string
}

// writes says whether a folder is one the session may change.
func writes(f event.Folder) bool { return f.Access == event.AccessRW }

// isDir says whether a folder is there to be given. One that has gone is no reason to
// stop an agent, which may refuse a flag naming it.
func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// overlaps says whether either path holds the other.
func overlaps(a, b string) bool { return within(a, b) || within(b, a) }

// within says whether path is dir or under it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// listed names paths for a sentence.
func listed(paths []string) string {
	switch len(paths) {
	case 0:
		return ""
	case 1:
		return paths[0]
	}
	return strings.Join(paths[:len(paths)-1], ", ") + " and " + paths[len(paths)-1]
}
