// Package enablement is the rule that browser and computer-use tools wait for the
// controls they rely on. Each level of use names the controls it needs, and a level is
// refused while any of them is missing.
//
// Nothing outside this package's source can change the answer. It reads no config,
// no environment and no file, so no setting lifts a level, and that includes the one
// that lets native sessions use real provider credentials: a person testing a
// provider mustn't turn the browser on with it. What lifts a level is the code: the
// task that builds a control says where it is, below, a review or a measurement is
// recorded there with its day and where it was done, and every level waiting only on
// that control is allowed from then on.
package enablement

import (
	"fmt"
	"strings"
)

// Level is one way of using a browser or the computer, from practice sites up. The
// zero Level is none at all, which a server that doesn't say what it needs gets, and
// it is refused.
type Level int

const (
	// Mock is practice sites on this computer, with a model on this computer or a
	// scripted one. It needs nothing further: it's how the rest gets built.
	Mock Level = iota + 1
	// PublicSites is real websites.
	PublicSites
	// SignedIn is websites a person is signed in to, in a profile omni keeps.
	SignedIn
	// RealModel is a hosted model driving the browser in a native session. A session
	// is at this level as well as its server's whenever it runs on a real model.
	RealModel
	// RealChrome is a person's own Chrome, rather than one omni starts.
	RealChrome
	// ComputerUse is controlling the computer's apps.
	ComputerUse
)

// Levels is every level, from the least a server can need.
var Levels = []Level{Mock, PublicSites, SignedIn, RealModel, RealChrome, ComputerUse}

// Control is one thing a level relies on: code, a person's review, or code that a
// person has measured.
type Control struct {
	// What it is, in words a person who isn't a developer can read.
	What string
	// by is what makes it exist.
	by kind
	// in is the package or file that is the control, from the module's root, or "" while it
	// doesn't exist. A test checks that it does.
	in string
	// checked is a person's check, for a control that waits on one: what it found and
	// where, and the day it closed. Empty while it hasn't.
	checked Record
}

// kind is what makes a control exist.
type kind int

const (
	// built is code: it exists once its entry says where it is.
	built kind = iota
	// reviewed is a person's review: it exists once the review is recorded, with the
	// day it closed and what it covered.
	reviewed
	// measured is code that only counts once a person has measured it working: it
	// exists once its entry says where it is and the measurement is recorded.
	measured
)

// Record is a person's check of a control, as the code keeps it: never a bare mark,
// but the day it closed and where it was done.
type Record struct {
	// On is the day the check closed, such as 2026-11-02.
	On string
	// Where says where the check was done and what it covered: the computer, system
	// and site a measurement was made on, or what a review reached and what it didn't.
	Where string
}

// done says the record has a day, written as a day is, and says where.
func (r Record) done() bool {
	if len(r.On) != len("2006-01-02") || r.On[4] != '-' || r.On[7] != '-' {
		return false
	}
	for i, c := range r.On {
		if i != 4 && i != 7 && (c < '0' || c > '9') {
			return false
		}
	}
	return strings.TrimSpace(r.Where) != ""
}

// Exists reports whether omni has the control.
func (c Control) Exists() bool {
	switch c.by {
	case built:
		return c.in != ""
	case reviewed:
		return c.checked.done()
	case measured:
		return c.in != "" && c.checked.done()
	}
	return false
}

// The controls. One that exists says where, or records the check it waited on; one
// that doesn't is waiting for the work that builds it, or the person who checks it,
// who says so here.
var (
	permissionRules = Control{What: "rules that decide what a session may do", in: "internal/policy"}
	taintTracking   = Control{What: "tracking of which sessions have read something untrusted", in: "internal/daemon/api"}
	taintGate       = Control{What: "asking you before a session that read something untrusted acts", in: "internal/loop/dispatch.go"}
	actionRules     = Control{What: "rules that judge each browser action by what it could do", in: "internal/policy/action.go"}
	egress          = Control{What: "limits on which addresses the browser can reach", in: "internal/egress"}
	// captures are stored apart (internal/tools/captures.go): not in the log, the
	// session's folders, its commands' reach or any client but the local owner's. The
	// daemon's sweep, here, deletes each one on capture_retention_days, and the stored
	// requests that carried it go at the same sweep, even under a running or followed
	// session's writer (sessionlog.RemoveRequests). A request stored after is caught by
	// the loop (loop.outlived).
	// A tainted session would ask before nearly every browser step; a yes that covers a
	// site, or typing the person's own words there, is what keeps asking rare enough to
	// mean something, and covers nothing that sends, downloads or signs in.
	siteGrants = Control{What: "one question per site in a task, covering only its own pages, links, boxes and options", in: "internal/mcp/browsergrant.go"}
	typedWords = Control{What: "typing your own words on a site you let the browser open, and asking before any other text", in: "internal/mcp/browsergrant.go"}
	// A hosted model fetching files would reach for curl, out of the browser's sight;
	// in it, each download is asked about and only a document a person reads is kept,
	// marked so that reading it counts as outside content.
	browserDownloads = Control{What: "browser downloads asked about every time, kept only if they are documents or pictures, and marked as downloads", in: "internal/mcp/browserdownload.go"}
	captures         = Control{What: "keeping screenshots and page captures apart from the rest, and deleting them soon", in: "internal/daemon/api/captures.go"}
	// retention: the daemon deletes sessions nothing has touched for retention_days (90
	// by default) at start and every hour, by session.gc's rules (SweepSessions).
	retention = Control{What: "deleting old session records on a schedule", in: "internal/daemon/api/retention.go"}

	takeover = Control{What: "a way for you to take the browser over and sign in yourself", in: "internal/daemon/api/browser.go"}
	// keyedSignIns is built (internal/daemon/browser.go's atRest, the driver's --os-keys,
	// and the browser.signIns and browser.signOut methods, which cover what sites keep in
	// storage as well as cookies) but not yet measured on a real Keychain or keyring,
	// which no test may touch. Only cookies are keyed: storage sits in the profile in the
	// clear, as the help and the sign-ins list say. On macOS the key is omni's own
	// Chrome for Testing's Keychain item, "Chromium Safe Storage", never the person's
	// Chrome's "Chrome Safe Storage" (internal/daemon/browserkey.go): a profile records
	// the item that keyed it, and omni refuses an item it didn't make. A person measures
	// it on a mock site, with the Chrome for Testing omni setup chrome installs, and
	// records the day, where, the Chrome for Testing version and the Keychain item, in
	// checked, before it counts.
	keyedSignIns = Control{What: "sign-ins kept under a key your computer holds, listed and removed site by site",
		by: measured, in: "internal/daemon/browser.go"}
	personApproval = Control{What: "approvals that only you can give, never a program in the session", in: "internal/daemon/api/approvaltoken.go"}
	personOnly     = Control{What: "actions only you can take, such as signing in or paying", in: "internal/policy/action.go"}

	sandboxReview = Control{What: "an independent review of the sandbox sessions run in", by: reviewed, checked: Record{
		On: "2026-11-02",
		Where: "A reviewer other than its author tested the sandbox live on macOS, and on Linux with bubblewrap, from a fake home " +
			"with planted fake secrets. It didn't reach independent probing of system calls, which was accepted when it closed.",
	}}
	browserReview = Control{What: "an independent security review of omni's browser", by: reviewed, checked: Record{
		On: "2026-12-17",
		Where: "Reviewers other than its authors tested the browser live on macOS against mock sites, with a scripted model: " +
			"egress and the proxy, taint, site and typing grants, person-only actions, downloads, captures, injected pages, " +
			"and the no-ask lane, including launchd from it. Four highs were fixed, and each fix re-checked until it held, before it closed. " +
			"A model may still choose among a granted site's links without asking, up to 100 for a task, which was accepted. " +
			"It didn't cover Linux, signed-in profiles or a hosted model. " +
			"The browser the app carries for it (omni Browser, 2026-12-17) was checked only by the project's own reviews, " +
			"not by an independent one. Nor were a granted site's boxes, options and addresses in its own words (2026-12-18).",
	}}

	attachReview = Control{What: "a security review of how omni connects to your own Chrome", by: reviewed}

	images       = Control{What: "models that can look at screenshots", in: "internal/provider/images.go"}
	signedHelper = Control{What: "a signed helper app that holds your computer's permission to control apps"}
	appTiers     = Control{What: "limits on what omni may do in each app"}
)

// rule is what one level needs: every level it builds on, and controls of its own.
type rule struct {
	name     string // its name on the wire
	title    string // what it is, as a person reads it
	after    []Level
	needs    []*Control
	meantime string // what a person can do while it's refused
}

var rules = map[Level]rule{
	Mock: {
		name:  "mock",
		title: "the browser on practice sites on this computer",
	},
	PublicSites: {
		name:     "public_sites",
		title:    "the browser on real websites",
		needs:    []*Control{&permissionRules, &taintTracking, &taintGate, &actionRules, &egress, &captures, &retention, &siteGrants, &typedWords},
		meantime: "Until then omni's browser works only on practice sites on this computer.",
	},
	SignedIn: {
		name:  "signed_in",
		title: "the browser on websites you're signed in to",
		after: []Level{PublicSites},
		// A site's cookies are real credentials in all but name, so a profile signed in
		// to one waits for the independent review of omni's browser as well.
		needs: []*Control{&takeover, &keyedSignIns, &personApproval, &personOnly, &browserReview},
		meantime: "Until then omni's browser starts with an empty profile each time, so no sign-in outlasts it, " +
			"and it can't be taken over for you to sign in.",
	},
	RealModel: {
		name:  "real_model",
		title: "a hosted AI model driving the browser in a native session",
		needs: []*Control{&sandboxReview, &browserReview, &siteGrants, &typedWords, &browserDownloads},
		meantime: "Until then only a model running on this computer, or a scripted one, can use omni's browser in a native session. " +
			"Claude Code or Codex launched with --browser can use it on your own plan. " +
			"native.allow_real_credentials in omni.conf doesn't change this, and nor does a key you added with omni key add. " +
			"A gateway counts as a hosted model, as does a backend that sets headers. " +
			"omni takes any other backend on this computer that needs no key for a local model, but it can't tell where that " +
			"backend sends what it gets: a local proxy may pass it on to a hosted model.",
	},
	RealChrome: {
		name:     "real_chrome",
		title:    "your own Chrome",
		after:    []Level{PublicSites, SignedIn, RealModel},
		needs:    []*Control{&attachReview},
		meantime: "Until then omni uses only a browser it starts itself.",
	},
	ComputerUse: {
		name:     "computer_use",
		title:    "controlling the apps on your computer",
		after:    []Level{RealChrome},
		needs:    []*Control{&images, &signedHelper, &appTiers},
		meantime: "Until then omni can't see or control other apps.",
	},
}

// String is the level's name on the wire, such as "public_sites".
func (l Level) String() string {
	if r, ok := rules[l]; ok {
		return r.name
	}
	return fmt.Sprintf("level(%d)", int(l))
}

// Title is what the level is, in a person's words.
func (l Level) Title() string {
	if r, ok := rules[l]; ok {
		return r.title
	}
	return "a level omni doesn't know"
}

// Missing lists the controls a level is waiting for, including those of every level it
// builds on, each once.
func Missing(l Level) []Control {
	var out []Control
	seen := map[*Control]bool{}
	var walk func(Level)
	walk = func(l Level) {
		r := rules[l]
		for _, before := range r.after {
			walk(before)
		}
		for _, c := range r.needs {
			if !seen[c] && !c.Exists() {
				seen[c] = true
				out = append(out, *c)
			}
		}
	}
	walk(l)
	return out
}

// Check says why a level is refused, or nil if it's allowed. The reason is meant for
// the person, and says what they can do.
func Check(l Level) error {
	r, ok := rules[l]
	if !ok {
		return fmt.Errorf("omni refused a browser or computer-use tool that doesn't say what it needs. This is a fault in omni, and no setting changes it")
	}
	missing := Missing(l)
	if len(missing) == 0 {
		return nil
	}
	what := make([]string, len(missing))
	for i, c := range missing {
		what[i] = c.What
	}
	return fmt.Errorf("omni can't offer %s yet. It needs these first: %s. They come with updates to omni, and no setting turns this on. %s",
		r.title, strings.Join(what, "; "), r.meantime)
}
