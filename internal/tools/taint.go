package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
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
	TaintNetwork = event.Taint{Reason: "a command ran with network access", Source: "bash:network", By: event.TaintPeer, Via: event.TaintViaNetwork}
)

// TaintOutside is a file from outside the project, by the tool that showed it. The
// reason names the file, when there is one, so that a person asked later is told what
// was read rather than a guess at it. The log keeps the first mark of each source, so
// it is the first such file that is named.
func TaintOutside(tool, path string) event.Taint {
	reason := "a file from outside the project"
	if path != "" {
		reason += ": " + path
	}
	return event.Taint{Reason: reason, Source: "file:" + tool, By: event.TaintPeer, Via: event.TaintViaFile}
}

// TaintCommandReads is a command that could read folders of a person's outside the
// project, by the tool that ran it. Omni can't see what it read, so the reason names
// the folders it could.
// The folders are named up to maxReadsNamed of them and maxReadsReason bytes, as the
// reason is shown wherever the mark is, and a command's folders have no bound.
func TaintCommandReads(tool string, reads []string) event.Taint {
	reason := "a command that could read folders outside the project"
	named := 0
	for i, r := range reads {
		if i == maxReadsNamed || (i > 0 && len(reason)+len(r) > maxReadsReason) {
			break
		}
		if len(r) > maxReadsReason {
			r = strings.ToValidUTF8(r[:maxReadsReason], "") + "…"
		}
		if i == 0 {
			reason += ": " + r
		} else {
			reason += ", " + r
		}
		named++
	}
	if more := len(reads) - named; more > 0 {
		reason += fmt.Sprintf(", and %d more", more)
	}
	return event.Taint{Reason: reason, Source: "file:" + tool, By: event.TaintPeer, Via: event.TaintViaFile}
}

const (
	maxReadsNamed  = 8
	maxReadsReason = 600
)

// TaintDownloaded is a file a browser or a mail client saved, which carries the mark
// they leave (see downloadmark), by the tool that showed it. Where it is doesn't
// matter: a download in the project is as much outside content as one elsewhere.
func TaintDownloaded(tool string) event.Taint {
	return TaintDownloadedFile(tool, "")
}

// TaintDownloadedFile is TaintDownloaded naming the file, when the tool has one.
func TaintDownloadedFile(tool, path string) event.Taint {
	reason := "a file that was downloaded or came by email"
	if path != "" {
		reason += ": " + path
	}
	return event.Taint{Reason: reason, Source: "file:downloaded:" + tool, By: event.TaintPeer, Via: event.TaintViaFile}
}

// TaintUncheckedDownloads is a command that counts as reading a download because omni
// couldn't check all it names: what says what was left unchecked, such as a folder with
// too many files or a pattern too deep to follow. It is the same mark as
// TaintDownloaded, in other words, so that a person is told what omni didn't check
// rather than that a file was downloaded.
func TaintUncheckedDownloads(tool, what string) event.Taint {
	t := TaintDownloaded(tool)
	t.Reason = "a command omni couldn't check for downloaded files"
	if what != "" {
		t.Reason += ": " + what
	}
	return t
}

// MarkDownloaded marks the session for an open file with a download mark, which a
// tool is about to show the model. It asks of the file in hand, not of its name, so
// nothing swapped in under the name changes the answer. A file that can't be asked
// isn't shown: the error says so.
func MarkDownloaded(env Env, tool string, f *os.File) error {
	marked, err := downloadmark.File(f)
	if err != nil {
		return fmt.Errorf("can't tell whether %s was downloaded: %w", f.Name(), err)
	}
	if !marked {
		return nil
	}
	return MarkTaint(env, TaintDownloadedFile(tool, f.Name()))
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
	return MarkTaint(env, TaintOutside(tool, path))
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
	return MarkTaint(env, TaintOutside(tool, path))
}

// MarkCommandReads marks the session for a command that can read folders outside the
// project, before it starts: reads is what its sandbox lets it read of a person's
// beyond the project (Command.Reads), and the system and toolchains aren't in it.
// Omni can't see what a command reads, so being able to is enough, unless the command
// plainly reads nothing there: it changes nothing, by the classifier, and none of its
// words leads into one of those folders. One in the background is never that plain:
// what it does from here on isn't in any call. Its output, read later as a task's, is
// covered by the mark made now, since its sandbox is fixed when it starts.
func MarkCommandReads(env Env, reads []string, command string, background bool) error {
	if len(reads) == 0 {
		return nil
	}
	if !background && readsOnlyOwn(env, reads, command) {
		return nil
	}
	return MarkTaint(env, TaintCommandReads("bash", reads))
}

// readsOnlyOwn reports whether a command reads nothing of reads that it names: it is
// read-only, it has no glob, which could expand to anything, and none of its words
// leads into one of those folders, by a link either. A word is taken as a path wherever
// it could be one, so a pattern that happens to be a path counts as one. Following
// links under a folder it names isn't something the command's words show, so a flag
// that could ask for that makes it not plain, and so does a word whose origin can't
// be told.
func readsOnlyOwn(env Env, reads []string, command string) bool {
	if classifyCommand(command) != ReadOnly {
		return false
	}
	commands, _ := lexShell(command)
	for _, c := range commands {
		if c.glob {
			return false
		}
		name, args := program(c)
		for _, w := range args {
			if followsLinks(name, w) || leadsInto(env, reads, w) {
				return false
			}
		}
	}
	return true
}

// followsLinks says a flag could have a read-only program follow links below the
// paths it was given, out of the project.
func followsLinks(program, word string) bool {
	if longFlag(word, "--follow") || longFlag(word, "--dereference") || longFlag(word, "--dereference-recursive") {
		return true
	}
	switch program {
	case "grep", "egrep", "fgrep":
		return shortFlag(word, 'R')
	case "find", "rg", "tree", "ls", "du", "stat":
		return shortFlag(word, 'L')
	}
	return false
}

// leadsInto reports whether a word of a command, taken as a path from the workspace,
// leads into one of reads and out of the project, short of a dependency's cache, which
// read doesn't count either. A word that names its home could be anywhere in it.
func leadsInto(env Env, reads []string, word string) bool {
	if strings.HasPrefix(word, "-") {
		_, value, ok := strings.Cut(word, "=")
		if !ok {
			// A path stuck to a short flag, such as -f/path, can't be told from the flag.
			return strings.ContainsAny(word, "/~")
		}
		word = value
	}
	if word == "" {
		return false
	}
	if strings.HasPrefix(word, "~") {
		return true
	}
	path := word
	if !filepath.IsAbs(path) {
		path = filepath.Join(env.Workspace, path)
	}
	real, err := project.Canonical(path)
	if err != nil {
		return true
	}
	if !slices.ContainsFunc(reads, func(r string) bool { return within(r, real) }) {
		return false
	}
	if out, err := Outside(env, real); err == nil && !out {
		return false
	}
	dep, err := Dependency(env, real)
	return err != nil || !dep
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
