//go:build darwin && !omni_contract

package personprompt

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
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
// or attach to it to read or change its answer. Tests point it at a stub.
var osascript = "/usr/bin/osascript"

// clock is the time, for how soon an answer came. Tests set it.
var clock = time.Now

// MinRead is how long the dialog has to be up before an Allow counts. One sooner was
// a click meant for something else, landing where the dialog appeared.
const MinRead = time.Second

// Ask shows text in a system dialog and reports whether the person chose Allow. Text
// that can't be shown whole isn't asked about. Only the word "allow" from the dialog,
// at least MinRead after it opened, is a yes; anything else it says is an error.
func Ask(ctx context.Context, text string) (bool, error) {
	text = Clean(text)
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
	opened := clock()
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("the system prompt didn't run: %w", err)
	}
	switch strings.TrimSpace(out.String()) {
	case "allow":
		return clock().Sub(opened) >= MinRead, nil
	case "no":
		return false, nil
	}
	return false, fmt.Errorf("the system prompt said %q", strings.TrimSpace(out.String()))
}
