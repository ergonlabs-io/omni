//go:build darwin && !omni_contract

package personprompt

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Available reports whether Ask can show a prompt here.
func Available() bool { return true }

// script shows the system's own dialog, its text read from standard input so that
// nothing of the question is on a command line. "Don't Allow" is the default and the
// cancel button, so Return and Escape both say no; so does giving up.
const script = `function run(argv) {
	ObjC.import('Foundation');
	var data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
	var text = $.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding).js;
	var app = Application.currentApplication();
	app.includeStandardAdditions = true;
	app.activate();
	try {
		var r = app.displayDialog(text, {withTitle: 'omni', withIcon: 'caution',
			buttons: ["Don't Allow", 'Allow'], defaultButton: "Don't Allow", cancelButton: "Don't Allow",
			givingUpAfter: %d});
		return (!r.gaveUp && r.buttonReturned === 'Allow') ? 'allow' : 'no';
	} catch (e) {
		return 'no';
	}
}`

// osascript is the system's own: a process running as the person can't replace it,
// or attach to it to read or change its answer.
const osascript = "/usr/bin/osascript"

// Ask shows text in a system dialog and reports whether the person chose Allow.
func Ask(ctx context.Context, text string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, osascript, "-l", "JavaScript", "-e", fmt.Sprintf(script, int(Timeout.Seconds())-5))
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "LANG=en_US.UTF-8"}
	cmd.Stdin = strings.NewReader(Fit(text))
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("the system prompt didn't run: %w", err)
	}
	return strings.TrimSpace(out.String()) == "allow", nil
}
