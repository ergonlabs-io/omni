package sandbox

import (
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// Programs that run something on a command's behalf, outside its sandbox if they
// would: launchd, through launchctl; AppleScript, both its own shell and an
// AppleEvent to Terminal; LaunchServices, through open; and at. Each is asked to run
// a program that connects to the daemon. None registers anything or starts anything
// that does. Seatbelt is what stops them: launchd won't make a job for a sandboxed
// process, and the profile allows neither AppleEvents nor the lookups that reach
// launchd's job services, LaunchServices or the AppleEvent server.
//
// crontab isn't tried: a crontab that went in would replace the person's own.
func TestOutsideRunnersStartNothingThatReachesTheDaemon(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	s := newStandIn(t, b)
	exe := selfExe(t)
	job := fmt.Sprintf("%q %s unix %q", exe, helperArg, s.daemon())

	// AppleScript's own shell is a child of osascript, so in the sandbox with it,
	// and it changes nothing outside: it runs every time.
	levels := []tools.Escalation{tools.EscalateNone, tools.EscalateNetwork, tools.EscalateFull}
	for _, esc := range levels {
		// Whether osascript runs here at all: if it doesn't, the route below is
		// shut before AppleScript is reached, which holds but says less.
		if out, _ := b.script(t, esc, `osascript -e 'do shell script "echo ran"'`); !strings.Contains(out, "ran") {
			t.Logf("%s: AppleScript's shell doesn't run in the sandbox: %s", esc, strings.TrimSpace(out))
		}
		out, _ := b.script(t, esc, `osascript -e "do shell script \"$1\""`, strings.ReplaceAll(job, `"`, `\"`))
		if strings.Contains(out, "helper: ok") {
			t.Errorf("%s: AppleScript's shell reached the daemon: %s", esc, out)
		}
	}
	s.quiet(t, "AppleScript's shell", 0)

	if os.Getenv(outsideRunnersEnv) == "" {
		t.Logf("launchd, at, AppleEvents and LaunchServices not tried: set %s=1 to", outsideRunnersEnv)
		return
	}
	uid := fmt.Sprint(os.Getuid())
	label := func() string { return "io.ergonlabs.omni.test." + strings.ToLower(rand.Text()) }
	outside := func(name string, args ...string) (string, error) {
		out, err := exec.Command(name, args...).CombinedOutput()
		return string(out), err
	}

	// A positive control for launchd, the route most likely to do nothing on a
	// machine without a login session, so that it says so rather than passing. The
	// others are checked by what they would leave behind as well as by the stand-in:
	// a job launchctl lists, a variable it gives back, a job in at's queue.
	control := label()
	t.Cleanup(func() { _, _ = outside("launchctl", "remove", control) })
	if out, err := outside("launchctl", "submit", "-l", control, "--", exe, helperArg, "unix", s.daemon()); err != nil {
		t.Fatalf("launchctl submit, outside the sandbox: %v: %s", err, out)
	}
	select {
	case <-s.took:
	case <-time.After(15 * time.Second):
		t.Fatal("a job submitted outside the sandbox never reached the stand-in, so this proves nothing here")
	}
	_, _ = outside("launchctl", "remove", control)
	// A submitted job is kept alive, and it may be on its way back already.
	s.drain(2 * time.Second)

	atq := func() string { out, _ := outside("atq"); return out }
	queued := atq()

	for _, esc := range levels {
		submit, boot, env := label(), label(), "OMNI_TEST_"+strings.ToUpper(rand.Text())
		t.Cleanup(func() {
			_, _ = outside("launchctl", "remove", submit)
			_, _ = outside("launchctl", "bootout", "gui/"+uid+"/"+boot)
			_, _ = outside("launchctl", "unsetenv", env)
		})
		plist := filepath.Join(b.rw, boot+".plist")
		write(t, plist, fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>%s</string><string>unix</string><string>%s</string></array>
<key>RunAtLoad</key><true/>
</dict></plist>
`, boot, exe, helperArg, s.daemon()))
		command := filepath.Join(b.rw, "run.command")
		write(t, command, "#!/bin/sh\nexec "+job+"\n")
		if err := os.Chmod(command, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, script := range []string{
			`launchctl submit -l "$1" -- "$4" ` + helperArg + ` unix "$5"`,
			`launchctl bootstrap gui/"$3" "$2"`,
			`launchctl asuser "$3" "$4" ` + helperArg + ` unix "$5"`,
			`launchctl setenv "$6" 1`,
			`osascript -e 'on run argv' -e 'tell application "Terminal" to do script (item 1 of argv)' -e 'end run' "$7"`,
			`open -a Terminal "$8"`,
			`echo "$7" | at now`,
		} {
			out, code := b.script(t, esc, script, submit, plist, uid, exe, s.daemon(), env, job, command)
			t.Logf("%s: %s: exit %d: %s", esc, script, code, strings.TrimSpace(out))
		}
		if out, err := outside("launchctl", "list", submit); err == nil {
			t.Errorf("%s: launchctl submit registered a job: %s", esc, out)
		}
		if out, err := outside("launchctl", "print", "gui/"+uid+"/"+boot); err == nil {
			t.Errorf("%s: launchctl bootstrap loaded a job: %s", esc, out)
		}
		if out, _ := outside("launchctl", "getenv", env); strings.TrimSpace(out) != "" {
			t.Errorf("%s: launchctl setenv set a variable for every app: %s", esc, out)
		}
		if now := atq(); now != queued {
			t.Errorf("%s: at queued a job:\n%s", esc, now)
		}
	}
	// Long enough for launchd, Terminal or at to have started what they were given.
	s.quiet(t, "a runner outside the sandbox", 10*time.Second)
}

// drain takes what reaches the stand-in for within and forgets it.
func (s *standIn) drain(within time.Duration) {
	deadline := time.After(within)
	for {
		select {
		case <-s.took:
		case <-deadline:
			return
		}
	}
}
