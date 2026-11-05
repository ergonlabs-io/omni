package drift

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/record"
)

// NoticeCode identifies a detected agent-version change in a session log.
const NoticeCode = "agent_drift"

var userAgents = map[string]*regexp.Regexp{
	"claude": regexp.MustCompile(`(?:^|\s)claude-cli/([^\s()]+)`),
	"codex":  regexp.MustCompile(`(?:^|\s)(?:codex_cli_rs|codex-cli|codex)/([^\s()]+)`),
}
var probeVersion = regexp.MustCompile(`\b[0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][A-Za-z0-9][A-Za-z0-9.+-]*)?`)

// Launch displays changes detected in earlier sessions, before the agent takes
// the terminal, and returns a recorder option for live detection. With recording
// off there is no observation or version probe. Unknown versions never become a
// shared "unknown" baseline. The wire's agent-specific User-Agent wins over a
// --version fallback, which runs only on the recorder's background goroutine.
func Launch(home, agent, binary string, terminal io.Writer) record.Option {
	store := Store{Home: home}
	if home != "" && validAgent(agent) && terminal != nil {
		if warnings, err := store.TakeWarnings(agent); err == nil {
			for _, warning := range warnings {
				fmt.Fprintln(terminal, "omni: warning: "+warning)
			}
		}
	}
	return func(r *record.Recorder) {
		if home == "" || !validAgent(agent) {
			return
		}
		done, probed, fallback := false, false, ""
		var first *Fingerprint
		record.WithRequestObserver(func(provider string, h http.Header, body []byte) []event.Item {
			if done {
				return nil
			}
			if first == nil {
				f, ok := Read(body)
				if !ok {
					return nil
				}
				first = &f
			}
			version := versionFromUA(agent, h.Get("User-Agent"))
			if version == "" {
				if !probed {
					fallback = binaryVersion(binary)
					probed = true
				}
				version = fallback
			}
			if version == "" {
				return nil
			}
			done = true
			r.SetAgentVersion(version)
			warning, err := store.Observe(agent, version, *first)
			first = nil
			if err != nil || warning == "" {
				return nil
			}
			return []event.Item{{ID: "agent-drift", Body: event.Notice{Level: "warn", Code: NoticeCode, Text: warning}}}
		})(r)
	}
}

func versionFromUA(agent, ua string) string {
	re := userAgents[agent]
	if re == nil {
		return ""
	}
	if m := re.FindStringSubmatch(ua); len(m) == 2 && validVersion(m[1]) {
		return m[1]
	}
	return ""
}

func binaryVersion(binary string) string {
	if binary == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--version")
	cmd.WaitDelay = 100 * time.Millisecond
	var out limitedOutput
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return ""
	}
	v := probeVersion.FindString(string(out))
	if validVersion(v) {
		return v
	}
	return ""
}

type limitedOutput []byte

func (b *limitedOutput) Write(p []byte) (int, error) {
	if room := 4096 - len(*b); room > 0 {
		*b = append(*b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}
