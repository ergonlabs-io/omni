//go:build darwin && !omni_contract

package personprompt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Available reports whether Ask can show a prompt here.
func Available() bool { return true }

// script shows the system's own alert, its text read from standard input so that
// nothing of the question is on a command line. The text is in a box of its own, wide
// enough for a table of cells, that can't be edited or selected, with nothing cut:
// the box is as tall as the system lays the text out. "Don't Allow" is the default
// button, so Return says no; Escape, with or without Shift or any other key held, and Cmd-. say no too (an alert gives Escape only to a
// button titled Cancel, so the text's box takes it); so does giving up, and anything
// that goes wrong. An Allow says how many milliseconds passed since the script asked
// the system to show the alert, so the time it took the script to start isn't
// counted; the time it took to draw is.
//
// Before it shows anything it lays out the very alert it would show, and if that would
// be taller or wider than the smallest screen's visible part, the buttons could be off
// the screen, so it says "toolong" and shows nothing; a margin is kept on top. Run with
// the argument "measure", it says how tall the alert would be and how tall it can be,
// and shows nothing.
const script = `function run(argv) {
	ObjC.import('Foundation');
	ObjC.import('AppKit');
	var data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
	var text = $.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding).js;
	var dontAllow = 1000, allow = 1001;
	ObjC.registerSubclass({name: 'OmniPromptText', superclass: 'NSView', methods: {
		'performKeyEquivalent:': {types: ['bool', ['id']], implementation: function (e) {
			// Flags come back as strings, so each is made a number first.
			var command = Number($.NSEventModifierFlagCommand);
			var keys = Number(e.modifierFlags) & (Number($.NSEventModifierFlagShift) | Number($.NSEventModifierFlagControl) |
				Number($.NSEventModifierFlagOption) | command);
			// Escape says no with any keys held, Shift-Escape among them: a no is always safe.
			if (Number(e.keyCode) === 53 || (Number(e.keyCode) === 47 && keys === command)) {
				$.NSApplication.sharedApplication.stopModalWithCode(dontAllow);
				return true;
			}
			return false;
		}}
	}});
	var width = %[2]d;
	var view = $.NSTextView.alloc.initWithFrame($.NSMakeRect(0, 0, width, 10));
	view.editable = false;
	view.selectable = false;
	view.richText = false;
	view.drawsBackground = false;
	view.verticallyResizable = false;
	view.horizontallyResizable = false;
	view.textContainerInset = $.NSMakeSize(0, 0);
	view.textContainer.lineFragmentPadding = 0;
	view.textContainer.widthTracksTextView = false;
	view.textContainer.heightTracksTextView = false;
	view.textContainer.containerSize = $.NSMakeSize(width, 1e7);
	view.font = $.NSFont.systemFontOfSize(13);
	view.textColor = $.NSColor.labelColor;
	view.string = $(text);
	view.layoutManager.glyphRangeForTextContainer(view.textContainer);
	var tall = Math.ceil(view.layoutManager.usedRectForTextContainer(view.textContainer).size.height);
	view.frame = $.NSMakeRect(0, 0, width, tall);
	var box = $.OmniPromptText.alloc.initWithFrame($.NSMakeRect(0, 0, width, tall));
	box.addSubview(view);
	var alert = $.NSAlert.alloc.init;
	alert.messageText = $('omni');
	alert.informativeText = $('');
	alert.icon = $.NSImage.imageNamed($.NSImageNameCaution);
	var no = alert.addButtonWithTitle($("Don't Allow"));
	var yes = alert.addButtonWithTitle($('Allow'));
	// Allow takes no key and can't hold the keyboard's focus, so only a click on it is a
	// yes: Return, Escape, and Space with keyboard navigation on, all say no.
	yes.keyEquivalent = $('');
	yes.refusesFirstResponder = true;
	alert.accessoryView = box;
	alert.layout;
	alert.window.initialFirstResponder = no;
	var size = alert.window.frame.size;
	var need = size.height + %[3]d;
	// All of the text is shown: the box and the text in it are as tall as the text was
	// laid out, the text is all laid out, and the box is all inside the window, clear of
	// the buttons. A tall alert is laid out another way, with the box running past the
	// window's right edge, and every line's end would be cut off. (Numbers from AppKit
	// can come back as strings.)
	var drawn = function (v) { return Number(v.frame.size.width) === width && Number(v.frame.size.height) === tall; };
	var glyphs = view.layoutManager.glyphRangeForTextContainer(view.textContainer);
	var content = alert.window.contentView;
	var at = function (v) {
		var r = v.convertRectToView(v.bounds, content);
		return {x: Number(r.origin.x), y: Number(r.origin.y), w: Number(r.size.width), h: Number(r.size.height)};
	};
	var r = at(box), whole = {w: Number(content.bounds.size.width), h: Number(content.bounds.size.height)};
	var inside = r.x >= 0 && r.y >= 0 && r.x + r.w <= whole.w && r.y + r.h <= whole.h && r.w === width && r.h === tall;
	[no, yes].forEach(function (b) {
		var o = at(b);
		if (o.x < r.x + r.w && r.x < o.x + o.w && o.y < r.y + r.h && r.y < o.y + o.h) {
			inside = false;
		}
	});
	if (!drawn(box) || !drawn(view) || Number(view.frame.origin.x) !== 0 || Number(view.frame.origin.y) !== 0 || !inside ||
		Number(glyphs.location) !== 0 || Number(glyphs.length) !== Number(view.layoutManager.numberOfGlyphs) ||
		!box.window.isEqual(alert.window) || yes.keyEquivalent.js !== '' || yes.acceptsFirstResponder ||
		Number(yes.tag) !== allow || Number(no.tag) !== dontAllow || !alert.window.initialFirstResponder.isEqual(no)) {
		need = 1e9;
	}
	var screens = $.NSScreen.screens, room = screens.count > 0 ? 1e9 : 0, across = room;
	for (var i = 0; i < screens.count; i++) {
		room = Math.min(room, screens.objectAtIndex(i).visibleFrame.size.height);
		across = Math.min(across, screens.objectAtIndex(i).visibleFrame.size.width);
	}
	if (size.width + %[3]d > across) {
		need = 1e9;
	}
	if (argv.length > 0 && argv[0] === 'measure') {
		return 'measured ' + Math.ceil(Math.min(need, 1e9)) + ' ' + Math.floor(room);
	}
	if (!(need <= room)) {
		return 'toolong';
	}
	var app = Application.currentApplication();
	app.includeStandardAdditions = true;
	// The daemon starts this in the background, and macOS may then keep it behind the
	// window the person just pressed Allow in: it is asked to come to the front past
	// other apps as well, so the alert isn't hidden after a relaunch.
	$.NSApplication.sharedApplication.setActivationPolicy($.NSApplicationActivationPolicyAccessory);
	$.NSRunningApplication.currentApplication.activateWithOptions($.NSApplicationActivateIgnoringOtherApps | $.NSApplicationActivateAllWindows);
	$.NSApplication.sharedApplication.activateIgnoringOtherApps(true);
	app.activate();
	try {
		// Giving up ends the alert as aborted (-1001, NSModalResponseAbort), which isn't
		// Allow, and is said apart from a Don't Allow.
		$.NSApplication.sharedApplication.performSelectorWithObjectAfterDelayInModes('abortModal', $(), %[1]d,
			$([$('NSModalPanelRunLoopMode'), $('kCFRunLoopDefaultMode')]));
		var shown = Date.now();
		// The answer comes back as a string, as every integer does here, so it is made
		// a number before it is compared: as it is, it would never equal Allow.
		var r = Number(alert.runModal);
		return r === allow ? 'allow ' + (Date.now() - shown) : r === -1001 ? 'unanswered' : 'no';
	} catch (e) {
		return 'no';
	}
}`

// textWidth is the width, in points, the alert's text is laid out at: wide enough for
// a web job's table of cells. margin is room, in points, kept free beyond what the
// layout says.
const (
	textWidth = 520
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
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return false, ErrUnanswered
		}
		return false, fmt.Errorf("the system prompt didn't run: %w", err)
	}
	said := strings.TrimSpace(out.String())
	switch said {
	case "no":
		return false, nil
	case "unanswered":
		return false, ErrUnanswered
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
