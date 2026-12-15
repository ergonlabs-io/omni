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
//
// Before it shows anything it lays the text out as the dialog would, and if the
// dialog would be taller than the smallest screen's visible part, the buttons could be
// off the screen, so it says "toolong" and shows nothing. The text is laid out in the
// dialog's bold font, wider than the regular one it is shown in, at the width of the
// dialog's text; what the dialog adds around the text (its title, icon, buttons and
// margins) is taken from a dialog of one line, laid out but never shown, and a margin
// is added on top. Run with the argument "measure", it says how tall the dialog would
// be and how tall it can be, and shows nothing.
const script = `function run(argv) {
	ObjC.import('Foundation');
	ObjC.import('AppKit');
	var data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
	var text = $.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding).js;
	var tall = function (s, font, width) {
		var storage = $.NSTextStorage.alloc.init;
		storage.replaceCharactersInRangeWithString($.NSMakeRange(0, 0), $(s));
		storage.addAttributeValueRange($.NSFontAttributeName, font, $.NSMakeRange(0, storage.length));
		var layout = $.NSLayoutManager.alloc.init;
		var box = $.NSTextContainer.alloc.initWithSize($.NSMakeSize(width, 1e7));
		box.lineFragmentPadding = 0;
		layout.addTextContainer(box);
		storage.addLayoutManager(layout);
		layout.glyphRangeForTextContainer(box);
		return layout.usedRectForTextContainer(box).size.height;
	};
	var one = $.NSAlert.alloc.init;
	one.messageText = $('omni');
	one.informativeText = $('x');
	one.addButtonWithTitle($('Allow'));
	one.addButtonWithTitle($("Don't Allow"));
	one.layout;
	var width = Math.min(%[2]d, one.window.frame.size.width);
	var regular = $.NSFont.systemFontOfSize(13);
	var around = one.window.frame.size.height - tall('x', regular, width);
	var need = around + tall(text, $.NSFont.boldSystemFontOfSize(13), width) + %[3]d;
	var screens = $.NSScreen.screens, room = screens.count > 0 ? 1e9 : 0;
	for (var i = 0; i < screens.count; i++) {
		room = Math.min(room, screens.objectAtIndex(i).visibleFrame.size.height);
	}
	if (argv.length > 0 && argv[0] === 'measure') {
		return 'measured ' + Math.ceil(need) + ' ' + Math.floor(room);
	}
	if (!(need <= room)) {
		return 'toolong';
	}
	var app = Application.currentApplication();
	app.includeStandardAdditions = true;
	// The daemon starts this in the background, and macOS may then keep it behind the
	// window the person just pressed Allow in: it is asked to come to the front past
	// other apps as well, so the dialog isn't hidden after a relaunch.
	$.NSApplication.sharedApplication.setActivationPolicy($.NSApplicationActivationPolicyAccessory);
	$.NSRunningApplication.currentApplication.activateWithOptions($.NSApplicationActivateIgnoringOtherApps | $.NSApplicationActivateAllWindows);
	$.NSApplication.sharedApplication.activateIgnoringOtherApps(true);
	app.activate();
	try {
		var shown = Date.now();
		var r = app.displayDialog(text, {withTitle: 'omni', withIcon: 'caution',
			buttons: ["Don't Allow", 'Allow'], defaultButton: "Don't Allow", cancelButton: "Don't Allow",
			givingUpAfter: %[1]d});
		return (!r.gaveUp && r.buttonReturned === 'Allow') ? 'allow ' + (Date.now() - shown) : 'no';
	} catch (e) {
		return 'no';
	}
}`

// textWidth is the width, in points, the dialog's text is laid out at: that of the
// system's own alert, or less. Narrower is the safe side, as text laid out narrower
// takes more rows. margin is room, in points, kept free beyond what the layout says.
const (
	textWidth = 220
	margin    = 32
)

// source is the script as osascript runs it.
func source() string {
	return fmt.Sprintf(script, int(Timeout.Seconds())-5, textWidth, margin)
}

// osascript is the system's own: a process running as the person can't replace it,
// or attach to it to read or change its answer. Tests point it at a stub.
var osascript = "/usr/bin/osascript"

// Ask shows text in a system dialog and reports whether the person chose Allow. Text
// that can't be shown as it is, whole, isn't asked about: Check refuses it first, and
// the dialog's script refuses what Check let by that wouldn't fit the screen (ErrTooLong).
// Only "allow" from the dialog, MinRead or more after it was asked for, is a yes; an
// Allow sooner is ErrTooFast, and anything else it says is an error.
func Ask(ctx context.Context, text string) (bool, error) {
	if err := Check(text); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, osascript, "-l", "JavaScript", "-e", source())
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "LANG=en_US.UTF-8"}
	cmd.Stdin = strings.NewReader(text)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("the system prompt didn't run: %w", err)
	}
	said := strings.TrimSpace(out.String())
	switch said {
	case "no":
		return false, nil
	case "toolong":
		return false, ErrTooLong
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

// Measure lays text out as the dialog would and says how tall, in points, the dialog
// would be and how tall it can be on the smallest screen. It shows nothing.
func Measure(ctx context.Context, text string) (need, room int, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, osascript, "-l", "JavaScript", "-e", source(), "measure")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "LANG=en_US.UTF-8"}
	cmd.Stdin = strings.NewReader(text)
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, fmt.Errorf("the dialog's script didn't run: %w", err)
	}
	if _, err := fmt.Sscanf(strings.TrimSpace(string(out)), "measured %d %d", &need, &room); err != nil {
		return 0, 0, fmt.Errorf("the dialog's script said %q", out)
	}
	return need, room, nil
}
