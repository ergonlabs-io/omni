package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// worktreesDir is where children's worktrees go, under the top of the repository.
// That is a place the parent can already write, and a place its sandbox already
// understands, which outside the project isn't. What's in it ignores itself.
const worktreesDir = ".omni/worktrees"

// Worktree implements api.Native. Everything that touches the repository runs in
// the parent's sandbox: a repository can name programs in its config for git to run,
// and the daemon has no sandbox of its own. The child gets a checkout and the
// repository's git directory, and none of the folder it came from, so its isolation
// is the sandbox's and not a matter of where it chooses to write. Its rights are a
// subset of its parent's, which is checked, because what git says about a repository
// comes from files the session can change. That holds path by path: what the parent
// can't write in its checkout, the child can't write in its own.
func (n *Native) Worktree(ctx context.Context, s api.NativeSession, child event.SessionID) (api.Worktree, error) {
	workspace, err := loop.Workspace(s.Meta)
	if err != nil {
		return api.Worktree{}, err
	}
	workspace, err = project.Canonical(workspace)
	if err != nil {
		return api.Worktree{}, err
	}
	sb, err := n.confine(s)
	if err != nil {
		return api.Worktree{}, err
	}
	defer sb.Close()
	held, err := heldFolders(ctx, s)
	if err != nil {
		return api.Worktree{}, err
	}
	run := func(argv ...string) (string, error) { return confined(ctx, sb, workspace, argv...) }

	top, err := run("git", "rev-parse", "--show-toplevel")
	if err != nil {
		return api.Worktree{}, err
	}
	common, err := run("git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return api.Worktree{}, err
	}
	if top, err = project.Canonical(top); err != nil {
		return api.Worktree{}, err
	}
	if common, err = project.Canonical(common); err != nil {
		return api.Worktree{}, err
	}
	rel, err := filepath.Rel(top, workspace)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return api.Worktree{}, fmt.Errorf("%s is not inside the repository git found, %s", workspace, top)
	}
	target := filepath.Join(top, worktreesDir, string(child))
	for _, path := range []string{filepath.Join(common, "objects"), filepath.Join(top, worktreesDir)} {
		if err := sb.CheckWrite(path); err != nil {
			return api.Worktree{}, fmt.Errorf("this session can't write %s: %w", path, err)
		}
	}
	branch := "omni/" + strings.ToLower(string(child))
	ignore := filepath.Join(top, ".omni", ".gitignore")
	if _, err := run("sh", "-c", `mkdir -p "$1" && if ! test -e "$2"; then printf '*\n' > "$2"; fi`, "sh", filepath.Dir(target), ignore); err != nil {
		return api.Worktree{}, err
	}
	if _, err := run("git", "-c", "core.hooksPath=/dev/null", "worktree", "add", "--quiet", "-b", branch, target, "HEAD"); err != nil {
		return api.Worktree{}, err
	}

	folders := []event.Folder{{Path: target, Access: sameAs(held, top)}}
	if rel != "." {
		folders = []event.Folder{{Path: filepath.Join(target, rel), Access: sameAs(held, workspace)}, folders[0]}
	}
	folders = append(folders, event.Folder{Path: common, Access: event.AccessRW})
	for _, f := range held {
		// Nothing of the checkout it came from, read-only or not, and nothing around
		// it, which would hold it.
		if overlaps(f.Path, top) {
			continue
		}
		folders = append(folders, f)
	}
	if folders, err = project.KeepReadOnly(folders, held, top, target); err != nil {
		return api.Worktree{}, err
	}
	// The checkout has its own file too, which holds what was committed.
	folders, ignored, err := project.Narrow(folders)
	if err != nil {
		return api.Worktree{}, err
	}
	orgPolicy, err := n.orgPolicy()
	if err != nil {
		return api.Worktree{}, err
	}
	folders, more, err := project.NarrowOrg(folders, folders, orgPolicy)
	if err != nil {
		return api.Worktree{}, err
	}
	if ignored == "" {
		ignored = more
	} else if more != "" {
		ignored += "; " + more
	}
	return api.Worktree{Folders: folders, Path: target, Branch: branch, Ignored: ignored}, nil
}

// heldFolders is what a session has now, in canonical paths: its grants, and what
// the repos say today, which is what a session starting now would go by.
func heldFolders(ctx context.Context, s api.NativeSession) ([]event.Folder, error) {
	grants, err := loop.GrantsOf(ctx, s.Log)
	if err != nil {
		return nil, err
	}
	held, _, err := project.Narrow(project.WithGrants(s.Meta.Folders, grants))
	if err != nil {
		return nil, err
	}
	for i := range held {
		if held[i].Access == event.AccessName {
			continue // resolving it would lose the name
		}
		real, moved, err := project.Moved(held[i].Path)
		if err != nil {
			return nil, err
		}
		if moved {
			held[i].Access = event.AccessName // as the sandbox has it
			continue
		}
		held[i].Path = real
	}
	return held, nil
}

// sameAs gives a place in a child's checkout the access its parent has at that place.
func sameAs(held []event.Folder, path string) event.FolderAccess {
	if access, ok := project.Access(held, path); ok && access == event.AccessRW {
		return event.AccessRW
	}
	return event.AccessRO
}

// overlaps reports whether either path holds the other.
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+string(filepath.Separator)) || strings.HasPrefix(b, a+string(filepath.Separator))
}

// confined runs a command to the end in a sandbox, and returns what it printed.
func confined(ctx context.Context, sb tools.Sandbox, dir string, argv ...string) (string, error) {
	cmd, err := sb.Confine(tools.Command{Argv: argv, Env: os.Environ(), Dir: dir})
	if err != nil {
		return "", err
	}
	if cmd.Cleanup != nil {
		defer cmd.Cleanup()
	}
	c := exec.CommandContext(ctx, cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	var out, stderr bytes.Buffer
	c.Stdout, c.Stderr = &out, &stderr
	err = c.Run()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	if err != nil {
		why := strings.TrimSpace(stderr.String())
		if why == "" {
			why = err.Error()
		}
		return "", errors.New(strings.Join(argv[:min(3, len(argv))], " ") + ": " + why)
	}
	return strings.TrimSpace(out.String()), nil
}
