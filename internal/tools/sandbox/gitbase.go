package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ergonlabs-io/omni/internal/tools/gitconfig"
)

// GitBaselines keeps each git config file a git_write_grant opens as a session's
// tree first saw it. Where git fetches and pushes is judged against that, not
// against the file as the last command left it, so that what one command can't do,
// two can't either: one adding a remote, the next sending the person's pushes to it.
// A command that runs in the background while another starts can't make what it
// set the other's starting point either. Kept in a file, a daemon that restarts
// still has them.
//
// A file is kept as first seen, so a remote the person adds while the session runs
// is new to it too: a command can't route a push to it, and one that changes the
// file puts back where the person's remotes went when the session began.
type GitBaselines struct {
	mu    sync.Mutex
	path  string // "" keeps them in memory
	files map[string]gitBaseline
}

type gitBaseline struct {
	Data   []byte `json:"data"`
	Exists bool   `json:"exists"`
}

// NewGitBaselines keeps baselines in the file at path, reading what it holds; ""
// keeps them in memory. A file that can't be read starts over: what it held is
// as the files are now.
func NewGitBaselines(path string) *GitBaselines {
	g := &GitBaselines{path: path, files: map[string]gitBaseline{}}
	if path == "" {
		return g
	}
	data, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(data, &g.files)
	}
	if g.files == nil {
		g.files = map[string]gitBaseline{}
	}
	return g
}

// note keeps a file as it is now, unless it is kept already. Unknown content, from
// a file that isn't regular or is too big, isn't kept: there's nothing to judge by.
func (g *GitBaselines) note(path string, data []byte, exists bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.files[path]; ok {
		return
	}
	g.files[path] = gitBaseline{Data: data, Exists: exists}
	if g.path == "" {
		return
	}
	out, err := json.Marshal(g.files)
	if err == nil {
		_ = writeAtomic(g.path, out)
	}
}

// writeAtomic replaces the file at path whole, so a daemon stopped halfway leaves
// the old one or the new.
func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".git-baselines-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (g *GitBaselines) get(path string) (gitBaseline, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.files[path]
	return b, ok
}

// judge is how a config file at path, which holds before now, is judged: against
// the file as first seen, and the remotes its repository had then, from its own
// config and, for a worktree's config.worktree, the repository's config, which git
// reads with it. A file not seen before is seen now.
func (g *GitBaselines) judge(path string, before []byte, exists bool) gitconfig.Judge {
	g.note(path, before, exists)
	j := gitconfig.Judge{Path: path}
	base, ok := g.parsed(path)
	if !ok {
		return j
	}
	j.Base, j.Remotes = base, []*gitconfig.File{base}
	if common := commonConfig(path); common != path {
		if _, seen := g.get(common); !seen {
			snap := snapConfig(common)
			if snap.known {
				g.note(common, snap.data, snap.exists)
			}
		}
		if f, ok := g.parsed(common); ok {
			j.Remotes = append(j.Remotes, f)
		}
	}
	return j
}

func (g *GitBaselines) parsed(path string) (*gitconfig.File, bool) {
	b, ok := g.get(path)
	if !ok {
		return nil, false
	}
	if !b.Exists {
		return &gitconfig.File{}, true
	}
	f, err := gitconfig.Parse(b.Data)
	return f, err == nil
}

// GitJudge is how edit judges a change to the git config file at path, which holds
// before now: as a command's would be. See GitBaselines.
func (s *Sandbox) GitJudge(path string, before []byte, exists bool) gitconfig.Judge {
	return s.baselines.judge(path, before, exists)
}

// commonConfig is the config of the repository whose git directory holds path: the
// git directory's own, or for a linked worktree the one its commondir names.
func commonConfig(path string) string {
	dir := filepath.Dir(path)
	data, err := os.ReadFile(filepath.Join(dir, "commondir"))
	if err != nil {
		return filepath.Join(dir, "config")
	}
	common := strings.TrimSpace(string(data))
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	return filepath.Join(filepath.Clean(common), "config")
}
