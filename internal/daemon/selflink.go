package daemon

import (
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/scratch"
)

// linkSelf makes a folder in the temp directory holding only a link named omni to
// this daemon's binary, and returns the link: the folder sessions get first on
// PATH. The binary's own folder can hold other programs (~/.local/bin, say), which
// would then come before the person's own, and could be one a session can write.
// It is "" when this binary isn't an omni, as in tests, or the link can't be made.
func linkSelf(logf func(string, ...any)) string {
	self := config.SelfOmni()
	if self == "" {
		return ""
	}
	dir, err := scratch.MkdirTemp(scratch.Self)
	if err != nil {
		logf("sessions run the omni on their PATH, not this one: %v", err)
		return ""
	}
	link := filepath.Join(dir, "omni")
	if err := os.Symlink(self, link); err != nil {
		logf("sessions run the omni on their PATH, not this one: %v", err)
		os.RemoveAll(dir)
		return ""
	}
	return link
}
