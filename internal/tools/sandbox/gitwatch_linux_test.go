package sandbox

import (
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
