package tools

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/project"
)

// ProjectReader narrows a sandbox to reading one project. It is the extra
// boundary for wake forks: even system files, caches, scratch and later folder
// grants stay out of reach. Canonical paths also close symlink escapes.
type ProjectReader struct {
	Sandbox
	Root string
}

func (s ProjectReader) CheckRead(path string) error {
	root, err := project.Canonical(s.Root)
	if err != nil {
		return err
	}
	real, err := project.Canonical(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("wake reads are limited to the target's project folder")
	}
	return s.Sandbox.CheckRead(path)
}
func (s ProjectReader) CheckWrite(string) error { return fmt.Errorf("a wake fork cannot write") }
func (s ProjectReader) Confine(cmd Command) (Command, error) {
	// The role permits only read and search. Search supplies exactly two data
	// arguments after --: its pattern and path; no peer string becomes a flag.
	i := 0
	for i < len(cmd.Argv) && cmd.Argv[i] != "--" {
		i++
	}
	if i+3 != len(cmd.Argv) {
		return Command{}, fmt.Errorf("wake search needs pattern and path after --")
	}
	path, err := resolve(cmd.Dir, cmd.Argv[i+2])
	if err != nil {
		return Command{}, err
	}
	if err = s.CheckRead(path); err != nil {
		return Command{}, err
	}
	return s.Sandbox.Confine(cmd)
}
