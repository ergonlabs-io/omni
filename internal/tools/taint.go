package tools

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// Origins is a Sandbox that can say where a file it lets a tool read comes from.
type Origins interface {
	// Outside reports whether path leads somewhere that isn't the session's own: not
	// one of the folders it started with, not its scratch, and not a file a person
	// attached, which taints by itself. The path may be a symlink: the answer is
	// about what it leads to.
	Outside(path string) (bool, error)
	// Dependency reports whether path leads into a toolchain's or a package manager's
	// cache (see Caches), or a dependency folder under a folder the session was given.
	// That is for reading and searching only: see MarkOutsideRead.
	Dependency(path string) (bool, error)
}

// Ways a session's own tools bring in outside content. None is a peer's in the usual
// sense, but nothing omni knows of wrote it either, and peer is the kind nothing
// relaxes. Each source is one way in, so the log says each once however often it is
// taken.
var (
	// TaintNetwork is a command that could reach the network. Omni can't tell what a
	// command fetched, so the grant is the trigger, not the command's text.
	TaintNetwork = event.Taint{Reason: "a command ran with network access", Source: "bash:network", By: event.TaintPeer}
)

// TaintOutside is a file from outside the project, by the tool that showed it.
func TaintOutside(tool string) event.Taint {
	return event.Taint{Reason: "a file from outside the project", Source: "file:" + tool, By: event.TaintPeer}
}

// MarkTaint puts a taint mark on the log before what brought it in reaches the model.
// A tool that can't mark must not show what it has: see TaintFailed.
func MarkTaint(env Env, t event.Taint) error {
	return env.Sink.Emit(event.Item{ID: event.ItemID("taint:" + t.Source), Version: event.Version, Body: t})
}

// TaintFailed is a call's failure when its taint can't be recorded. It holds none of
// what was read or run.
func TaintFailed(err error) (Result, error) {
	return failure("this session's taint could not be recorded, so nothing it brought in is shown: %v", err)
}

// Outside reports whether a path is from outside the session's project, as its
// sandbox has it. A sandbox that can't say has only the workspace to go by.
func Outside(env Env, path string) (bool, error) {
	if o, ok := env.Sandbox.(Origins); ok {
		return o.Outside(path)
	}
	if env.Workspace == "" {
		return true, nil
	}
	real, err := project.Canonical(path)
	if err != nil {
		return false, err
	}
	root, err := project.Canonical(env.Workspace)
	if err != nil {
		return false, err
	}
	return !within(root, real), nil
}

// MarkOutside marks the session for a file from outside the project, which a tool
// is about to show the model. It is quiet about a file in the project.
func MarkOutside(env Env, tool, path string) error {
	out, err := Outside(env, path)
	if err != nil {
		return fmt.Errorf("can't tell whether %s is in the project: %w", path, err)
	}
	if !out {
		return nil
	}
	return MarkTaint(env, TaintOutside(tool))
}

// MarkOutsideRead is MarkOutside for a tool that only reads, read and search, for which
// the toolchains' and dependencies' caches count as the project's. A path that can't be resolved
// isn't in one.
func MarkOutsideRead(env Env, tool, path string) error {
	out, err := Outside(env, path)
	if err != nil {
		return fmt.Errorf("can't tell whether %s is in the project: %w", path, err)
	}
	if !out {
		return nil
	}
	if dep, err := Dependency(env, path); err == nil && dep {
		return nil
	}
	return MarkTaint(env, TaintOutside(tool))
}

// Dependency reports whether a path is in a toolchain's or a dependency's cache, as
// the session's sandbox has it. A sandbox that can't say has the caches and the
// workspace's own dependency folders to go by.
func Dependency(env Env, path string) (bool, error) {
	if o, ok := env.Sandbox.(Origins); ok {
		return o.Dependency(path)
	}
	real, err := project.Canonical(path)
	if err != nil {
		return false, err
	}
	if InCache(Caches(), real) {
		return true, nil
	}
	if env.Workspace == "" {
		return false, nil
	}
	root, err := project.Canonical(env.Workspace)
	if err != nil {
		return false, err
	}
	return InDependencies([]string{root}, real), nil
}

func within(folder, path string) bool {
	if path == folder || folder == string(filepath.Separator) {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(folder, string(filepath.Separator))+string(filepath.Separator))
}
