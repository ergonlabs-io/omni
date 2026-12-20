package sandbox

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

var _ tools.UnaskedSandbox = (*Sandbox)(nil)

// Unasked implements tools.UnaskedSandbox.
func (s *Sandbox) Unasked() (tools.Sandbox, bool) {
	if s.External() {
		return nil, false
	}
	return unasked{s}, true
}

// UnaskedFolder is the session's unasked folder, where a step nobody was asked about
// keeps its files: see plan.unasked.
func (s *Sandbox) UnaskedFolder() string { return filepath.Join(s.scratch, UnaskedDir) }

// unasked is a session's sandbox as a step nobody was asked about has it. It is not
// an Egress: nothing it runs reaches the proxy, so nothing waits to be asked about.
// It forwards only what holds for any step: reading, explaining, and where a file
// comes from.
type unasked struct{ s *Sandbox }

var (
	_ tools.Sandbox        = unasked{}
	_ tools.Origins        = unasked{}
	_ tools.PlainExplainer = unasked{}
)

// Confine runs every command as unasked, and refuses one the sandbox didn't hold so.
func (u unasked) Confine(cmd tools.Command) (tools.Command, error) {
	cmd.Unasked = true
	out, err := u.s.Confine(cmd)
	if err != nil {
		return tools.Command{}, err
	}
	if !out.Unasked || out.Network {
		if out.Cleanup != nil {
			out.Cleanup()
		}
		for _, f := range out.ExtraFiles {
			f.Close()
		}
		return tools.Command{}, fmt.Errorf("sandbox: the command would not have run held to the unasked folder, so it did not run")
	}
	return out, nil
}

func (u unasked) CheckRead(path string) error { return u.s.CheckRead(path) }

// CheckWrite allows only the unasked folder, and there only what the sandbox would.
// It is asked of where a path leads, and edit asks it of the directory it has open,
// so a link swapped in on the way leads nowhere new.
func (u unasked) CheckWrite(path string) error {
	real, err := project.Canonical(path)
	if err != nil {
		return err
	}
	if !within(u.s.UnaskedFolder(), real) {
		return fmt.Errorf("%s is %w: a step the person wasn't asked about, in a session that has read outside content, can write only in %s", path, ErrReadOnly, u.s.UnaskedFolder())
	}
	return u.s.CheckWrite(path)
}

// Explain adds what an unasked command couldn't do to what the sandbox says. It is
// omni's own words, the same every time: nothing of the command's output is in it.
func (u unasked) Explain(output string) string {
	hint := "This ran without asking the person, as this session has read outside content: it had no network, and could write only in " +
		u.s.UnaskedFolder() + `. If it needs more, such as writing in the person's folders, run the same step again with "ask_person": true ` +
		"beside its command, not with escalate: this tool takes ask_person though its list of inputs leaves it out. The person " +
		"will be asked, and it can then write in their folders. An `omni doc edit` of their file needs neither when its edits are in the command itself, " +
		"as --edit '<json>', or in a file given as --edits with its full path, with no $(...), variables or backslashes: the person is shown the change and asked. Don't try other steps or test files to find out what is allowed."
	// The sandbox's own hint is about the session's usual bounds: that it can write in
	// the person's folders, or to escalate. Here both mislead, and an agent that read
	// them asked for full access to rename a file. A protected path is still named.
	// ask_person is left out of the tool's schema, and a model that looked for it
	// there and didn't find it asked for full access instead, which marks the session
	// for the network and for every folder: so the hint says where it goes.
	if h := u.s.Explain(output); h != "" && !strings.Contains(h, "can write to") && !strings.Contains(h, "escalate") {
		return h + "; " + hint
	}
	return hint
}

// ForPerson is what the person reads where a step the person wasn't asked about
// failed: the agent's hint names a scratch folder and an input, neither of them theirs.
func (u unasked) ForPerson() string {
	return "This step ran without asking you, as the task has read things from outside, so it couldn't change anything in your folders or use the internet."
}

func (u unasked) Outside(path string) (bool, error)    { return u.s.Outside(path) }
func (u unasked) Dependency(path string) (bool, error) { return u.s.Dependency(path) }
