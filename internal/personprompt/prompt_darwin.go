//go:build darwin && !omni_contract

package personprompt

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Available reports whether Ask can show a prompt here.
func Available() bool { return true }

// script shows the system's own dialog, its text read from standard input so that
// nothing of the question is on a command line. "Don't Allow" is the default and the
// cancel button, so Return and Escape both say no; so does giving up. An Allow says
// how many milliseconds passed since the script asked the system to show the dialog,
// so the time it took the script to start isn't counted; the time it took to draw is.
const script = `function run(argv) {
	ObjC.import('Foundation');
	var data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
	var text = $.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding).js;
	var app = Application.currentApplication();
	app.includeStandardAdditions = true;
	app.activate();
	try {
		var shown = Date.now();
		var r = app.displayDialog(text, {withTitle: 'omni', withIcon: 'caution',
			buttons: ["Don't Allow", 'Allow'], defaultButton: "Don't Allow", cancelButton: "Don't Allow",
			givingUpAfter: %d});
		return (!r.gaveUp && r.buttonReturned === 'Allow') ? 'allow ' + (Date.now() - shown) : 'no';
	} catch (e) {
		return 'no';
	}
}`

// osascript is the system's own: a process running as the person can't replace it,
// or attach to it to read or change its answer. Tests point it at a stub.
var osascript = "/usr/bin/osascript"

// Ask shows text in a system dialog and reports whether the person chose Allow. Text
// that can't be shown as it is, whole, isn't asked about. Only "allow" from the dialog,
// MinRead or more after it was asked for, is a yes; an Allow sooner is ErrTooFast, and anything else it
// says is an error.
func Ask(ctx context.Context, text string) (bool, error) {
	if err := Check(text); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, osascript, "-l", "JavaScript", "-e", fmt.Sprintf(script, int(Timeout.Seconds())-5))
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "LANG=en_US.UTF-8"}
	cmd.Stdin = strings.NewReader(text)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("the system prompt didn't run: %w", err)
	}
	said := strings.TrimSpace(out.String())
	if said == "no" {
		return false, nil
	}
	if ms, ok := strings.CutPrefix(said, "allow "); ok {
		up, err := strconv.ParseInt(ms, 10, 64)
		switch {
		case err != nil || up < 0:
		case time.Duration(up)*time.Millisecond < MinRead:
			return false, ErrTooFast
		default:
			return true, nil
		}
	}
	return false, fmt.Errorf("the system prompt said %q", said)
}
