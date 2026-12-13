package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// On Linux nothing keeps a missing include's folder from being made, and a link
// there to the home would have the watch, outside the sandbox, strip the
// person's own ~/.gitconfig, as the command runs and when it ends.
func TestALinkToTheHomeDoesntReachThePersonsConfig(t *testing.T) {
	b, _, own := homeLink(t)
	was := gitTick
	gitTick = 20 * time.Millisecond
	t.Cleanup(func() { gitTick = was })
	cmd, c := b.started(t, "ln -s "+b.home+" repo/cfg && sleep 1")
	if cmd.Background != nil {
		cmd.Background()
	}
	c.Wait()
	cmd.Cleanup()
	if got := read(t, own); !strings.Contains(got, "helper = store") || !strings.Contains(got, "!sh") {
		t.Errorf("~/.gitconfig is %q, notice %q", got, cmd.Notice())
	}
}

// A missing include planted through a link on the way is gone when the command
// ends, link and all.
func TestAnIncludePlantedThroughALinkIsGone(t *testing.T) {
	t.Parallel()
	b, repo := includeBox(t, "../cfg/local.conf", false)
	b.sh(t, "mkdir other && printf '[core]\\n\\tfsmonitor = touch pwned\\n' > other/local.conf && ln -s ../other repo/cfg")
	if _, err := os.Lstat(filepath.Join(repo, "cfg")); err == nil {
		t.Error("the link on the way to the include stayed")
	}
}

// A command that makes the folder on the way to a missing include for its own
// work keeps that work, and doesn't fail for it.
func TestAFolderOnTheWayToAnIncludeKeepsItsWork(t *testing.T) {
	t.Parallel()
	b, repo := includeBox(t, "../cfg/local.conf", false)
	if out, code := b.sh(t, "mkdir repo/cfg && echo out > repo/cfg/out"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !exists(filepath.Join(repo, "cfg", "out")) {
		t.Error("the command's own work was removed")
	}
}
