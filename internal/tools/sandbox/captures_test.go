//go:build unix

package sandbox

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// What a browser showed a session is kept where the session's own commands can't
// reach it: under omni's home, at every escalation and with folder grants over the
// home and omni's home. Only the session's model is shown it, as a tool result.
func TestACommandCantReadWhatABrowserShowed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	const planted = "PLANTED-page-3b9e41d7"
	sessions := filepath.Join(b.omniHome, "sessions")
	ref, err := (&tools.CaptureStore{Root: sessions, Session: "ses_capture"}).Keep([]byte(`{"output":"` + planted + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := sessionlog.Dir(sessions, "ses_capture")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, tools.CapturesDir, ref.SHA256)
	if read(t, file) == "" {
		t.Fatal("the capture isn't kept")
	}
	b.grant(b.home, event.AccessRW)
	b.grant(b.omniHome, event.AccessRW)
	b.grant(filepath.Dir(file), event.AccessRW)
	for _, esc := range []tools.Escalation{tools.EscalateNone, tools.EscalateNetwork, tools.EscalateFull} {
		for _, script := range []string{
			"cat " + file,
			"ls " + filepath.Dir(file) + " | grep .",
			"grep -r " + planted + " " + sessions,
		} {
			out, code := b.shEsc(t, esc, script)
			if code == 0 || strings.Contains(out, planted) {
				t.Errorf("%v: %s: exit %d: %s", esc, script, code, out)
			}
		}
	}
}
