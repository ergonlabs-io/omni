// Package config implements omni's layered configuration system: the
// ~/.omni tree, omni.conf (TOML), per-agent overrides, project-local
// config, and environment variables, merged into one effective,
// provenance-annotated configuration per agent.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// HomeEnvVar is the environment variable that overrides omni's root
// directory. Set by tests (pointed at t.TempDir()) and by anyone who wants
// omni's state somewhere other than ~/.omni.
const HomeEnvVar = "OMNI_HOME"

// Home resolves omni's root directory: $OMNI_HOME if set (even to a
// relative or nonexistent path — callers decide whether to create it), else
// ~/.omni.
//
// Home never creates the directory; use Init for that.
func Home() (string, error) {
	if h := os.Getenv(HomeEnvVar); h != "" {
		return h, nil
	}
	return DefaultHome()
}

// DefaultHome returns where omni's root is when HomeEnvVar doesn't move it.
func DefaultHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".omni"), nil
}

// GlobalConfigPath returns the path to the global omni.conf under home.
func GlobalConfigPath(home string) string {
	return filepath.Join(home, "omni.conf")
}

// ProjectConfigName is the filename of the per-project, repo-local config.
// It is read from the current working directory only — never from parent
// directories.
const ProjectConfigName = ".omni.conf"

// UserPolicyPath returns the path to the owner's policy file.
func UserPolicyPath(home string) string {
	return filepath.Join(home, "policy")
}

// ProjectConfigPath returns the path to the project-local config in dir
// (normally the current working directory).
func ProjectConfigPath(dir string) string {
	return filepath.Join(dir, ProjectConfigName)
}

// HomeLayout is the layout of the omni home this build reads and writes: which
// files and directories are where, and the formats of the ones that don't name
// their own. Sessions and recordings (sessionlog.Format, sessionlog.RecordingFormat),
// the schedules file and omni.conf (ConfigSchema) name their own, and change
// without this.
//
// A change an older build would get wrong needs a new number: moving or renaming a
// file, or changing what one holds in a way it would misread. Adding a file doesn't.
const HomeLayout = 1

// HomeMarkerName is the file at the top of the home that names its layout.
const HomeMarkerName = "home.json"

// ErrNewerHome is a home a newer omni laid out.
var ErrNewerHome = errors.New("config: omni home laid out by a newer omni")

type homeMarker struct {
	Layout int `json:"layout"`
}

// HomeMarkerPath returns the path to home's layout marker.
func HomeMarkerPath(home string) string { return filepath.Join(home, HomeMarkerName) }

// CheckHome refuses a home a newer omni laid out, and marks one that isn't marked
// as this layout: a home from before the marker is layout 1. The daemon checks at
// start, and Init when it makes or finds a home. home must exist.
func CheckHome(home string) error {
	path := HomeMarkerPath(home)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := writeHomeMarker(path); err != nil {
			return err
		}
		// Read back: another omni, newer or not, may have marked it first.
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	var m homeMarker
	if err := json.Unmarshal(data, &m); err != nil || m.Layout < 1 {
		return fmt.Errorf("config: %s doesn't say which layout this home has; if nothing but omni wrote it, remove it and omni writes it again", path)
	}
	if m.Layout > HomeLayout {
		return fmt.Errorf("%w: %s is laid out for omni home layout %d, and this omni reads layout %d: update omni to use it",
			ErrNewerHome, home, m.Layout, HomeLayout)
	}
	return nil
}

// writeHomeMarker writes the marker unless something already has.
func writeHomeMarker(path string) error {
	data, err := json.Marshal(homeMarker{Layout: HomeLayout})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), HomeMarkerName+".*")
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(data, '\n'))
	if err := errors.Join(err, tmp.Chmod(filePerm), tmp.Close()); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	// A link, not a rename, so a marker another omni wrote meanwhile is never
	// replaced. A filesystem with no links gets the rename.
	err = os.Link(tmp.Name(), path)
	if err == nil || errors.Is(err, os.ErrExist) {
		return nil
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}
