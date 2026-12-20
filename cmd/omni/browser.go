package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

const browserHelp = `omni browser — sign in to a site in a project's browser, and see its sign-ins

USAGE
    omni browser signin [<url>] [--session <session>]
    omni browser done [--session <session>]
    omni browser signins [--session <session>] [--json]
    omni browser signout <site> [--session <session>]

Each works on the browser of the project this folder belongs to, or of the
session named with --session. A project has one browser, which all its sessions
share, so a sign-in is the project's.

The browser keeps sign-ins only once omni allows the signed_in level, which
omni status lists with what it waits for. Until then signin is refused, nobody
can take the browser over, and the browser starts with an empty profile each
time, so nothing a site set outlives it. signins and signout still work on what
it holds while it runs.

signin takes the browser over from the agent, shows it as a window, and opens
<url> if you give one. Sign in there, in Chrome's own window. While you have the
browser, the agent waits and gets nothing of the page, and omni keeps nothing you
type: not in a log, a recording or the session. When you're done, press Enter
here, or run omni browser done from any terminal. The browser goes back to the
agent only when you say so: closing this terminal leaves it with you.

Afterwards, what you typed stays hidden from the agent: in a field, in the page's
text, in a picture of it and in an address. omni keeps what you typed in memory
only, never on disk, so this lasts while the browser runs. The browser stops
after 10 minutes with nobody using it, and when omni's daemon restarts. After
that, a page that shows what you typed, such as "signed in as" your name, shows
it to the agent too. Pictures of the sites you typed on stay refused.

The browser doesn't offer to save passwords, addresses or cards: Chrome's
password manager and autofill are off.

done hands the browser back to the agent.

signins lists the sites the browser keeps cookies or storage for (localStorage,
IndexedDB, Cache Storage), where sites keep their sign-ins, and how they are kept
on disk. Cookies are encrypted with a key your computer holds; storage isn't. On
macOS that key is the Keychain item "Chromium Safe Storage" of omni's own Chrome
for Testing (omni setup chrome), never your Chrome's. It never shows a cookie or
what is stored.

signout removes one site's cookies and storage from the browser, for the site,
such as example.com, and every name under it, such as login.example.com. Every
other site stays signed in. The browser's cache of pages goes too, for every
site, as it can't be cleared one site at a time.
`

// browserCaller is the daemon, as the browser commands use it.
type browserCaller interface {
	call(ctx context.Context, method string, params, out any) error
}

func runBrowser(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		if len(args) == 0 {
			fmt.Fprint(os.Stderr, browserHelp)
			return exitUsage
		}
		fmt.Fprint(os.Stdout, browserHelp)
		return exitOK
	}
	verb := args[0]
	cmd, err := parseBrowserArgs(verb, args[1:])
	if err != nil {
		return usageErr(browserHelp, "%v", err)
	}
	if cmd.help {
		fmt.Fprint(os.Stdout, browserHelp)
		return exitOK
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	target, err := browserTarget(ctx, d, cmd.session)
	if err != nil {
		return report(err)
	}
	switch verb {
	case "signin":
		err = browserSignIn(ctx, d, target, cmd.url, os.Stdin, os.Stdout)
	case "done":
		err = browserDone(ctx, d, target.ref, os.Stdout)
	case "signins":
		err = browserSignIns(ctx, d, target.ref, cmd.json, os.Stdout)
	case "signout":
		err = browserSignOut(ctx, d, target.ref, cmd.site, os.Stdout)
	}
	if err != nil {
		return report(err)
	}
	return exitOK
}

// browserCmd is what a browser command was asked.
type browserCmd struct {
	session string
	url     string
	site    string
	json    bool
	help    bool
}

func parseBrowserArgs(verb string, args []string) (browserCmd, error) {
	var cmd browserCmd
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h":
			cmd.help = true
		case arg == "--session":
			if i+1 >= len(args) || args[i+1] == "" {
				return cmd, fmt.Errorf("--session needs a session")
			}
			i++
			cmd.session = args[i]
		case strings.HasPrefix(arg, "--session="):
			cmd.session = strings.TrimPrefix(arg, "--session=")
		case arg == "--json" && verb == "signins":
			cmd.json = true
		case strings.HasPrefix(arg, "-"):
			return cmd, fmt.Errorf("unknown flag %q", arg)
		default:
			rest = append(rest, arg)
		}
	}
	if cmd.help {
		return cmd, nil
	}
	switch verb {
	case "signin":
		if len(rest) > 1 {
			return cmd, fmt.Errorf("signin takes one address, and got %d", len(rest))
		}
		if len(rest) == 1 {
			cmd.url = rest[0]
		}
	case "signout":
		if len(rest) != 1 {
			return cmd, fmt.Errorf("signout takes one site, such as example.com")
		}
		cmd.site = rest[0]
	case "done", "signins":
		if len(rest) != 0 {
			return cmd, fmt.Errorf("%s takes no arguments, and got %q", verb, rest[0])
		}
	default:
		return cmd, fmt.Errorf("unknown browser command %q", verb)
	}
	return cmd, nil
}

// browserTargeted is whose browser a command is about, and how to say so.
type browserTargeted struct {
	ref  api.BrowserRef
	name string // the project's name, or the session's ID
}

// browserTarget is the named session's browser, or else the browser of the project
// this folder belongs to.
func browserTarget(ctx context.Context, d *daemonConn, session string) (browserTargeted, error) {
	if session != "" {
		id, err := resolveSession(ctx, d, session)
		if err != nil {
			return browserTargeted{}, err
		}
		return browserTargeted{ref: api.BrowserRef{SessionID: id}, name: "session " + string(id)}, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return browserTargeted{}, err
	}
	var found api.ResolveResult
	if err := d.call(ctx, "project.resolve", api.ResolveParams{Path: wd}, &found); err != nil {
		return browserTargeted{}, err
	}
	if found.Project == nil {
		return browserTargeted{}, &failure{code: exitUsage, msg: "this folder isn't in an omni project, so it has no browser",
			hints: []string{"run it in a project's folder, or name a session with --session"}}
	}
	return browserTargeted{ref: api.BrowserRef{ProjectID: found.Project.ID}, name: "project " + found.Project.Name}, nil
}

// browserSignIn takes the browser over, shows it, and waits for the person to say
// they're done. Only a line on in, or omni browser done elsewhere, hands it back: the
// end of in, or a signal, leaves the browser with the person.
func browserSignIn(ctx context.Context, d browserCaller, target browserTargeted, url string, in io.Reader, out io.Writer) error {
	ref := target.ref
	var before api.BrowserState
	if err := d.call(ctx, "browser.open", api.BrowserOpenParams{SessionID: ref.SessionID, ProjectID: ref.ProjectID}, &before); err != nil {
		return err
	}
	var st api.BrowserState
	if err := d.call(ctx, "browser.takeover", ref, &st); err != nil {
		return err
	}
	// Hands back only what this command took: nothing the person did is undone.
	undo := func(err error) error {
		if before.Takeover == api.TakeoverNone {
			_ = d.call(context.WithoutCancel(ctx), "browser.handBack", ref, &st)
			return err
		}
		return fmt.Errorf("%w (the browser is still yours: run omni browser done to hand it back)", err)
	}
	if err := d.call(ctx, "browser.popOut", ref, &api.Empty{}); err != nil {
		return undo(err)
	}
	if url != "" {
		if err := d.call(ctx, "browser.navigate", api.BrowserURLParams{SessionID: ref.SessionID, ProjectID: ref.ProjectID, URL: url}, &st); err != nil {
			return undo(err)
		}
	}
	fmt.Fprintf(out, "You have the browser of %s. The agent waits, and omni keeps nothing you type.\n", target.name)
	fmt.Fprintln(out, "Sign in in the Chrome window that has opened.")
	fmt.Fprintln(out, "When you're done, press Enter here to hand the browser back to the agent.")

	line := make(chan error, 1)
	go func() {
		_, err := bufio.NewReader(in).ReadString('\n')
		line <- err
	}()
	stays := func() error {
		fmt.Fprintln(out, "\nThe browser stays yours. Run omni browser done to hand it back.")
		return nil
	}
	select {
	case <-ctx.Done():
		return stays()
	case err := <-line:
		if err != nil {
			return stays()
		}
	}
	return browserDone(ctx, d, ref, out)
}

func browserDone(ctx context.Context, d browserCaller, ref api.BrowserRef, out io.Writer) error {
	var st api.BrowserState
	if err := d.call(ctx, "browser.handBack", ref, &st); err != nil {
		return err
	}
	fmt.Fprintln(out, "Handed back. The agent can use the browser again, and won't see what you typed.")
	return nil
}

func browserSignIns(ctx context.Context, d browserCaller, ref api.BrowserRef, asJSON bool, out io.Writer) error {
	var got api.BrowserSignIns
	if err := d.call(ctx, "browser.signIns", ref, &got); err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(got)
	}
	printSignIns(out, got, time.Local)
	return nil
}

// printSignIns lists sites, which are the daemon's own grouping of cookie domains and
// of the origins that keep storage.
func printSignIns(out io.Writer, got api.BrowserSignIns, loc *time.Location) {
	if got.OtherKey {
		// Nothing was listed, so don't say it keeps nothing: AtRest says why.
	} else if len(got.Sites) == 0 {
		fmt.Fprintln(out, "The browser keeps nothing for any site.")
	} else {
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "SITE\tCOOKIES\tKEPT UNTIL\tSTORAGE")
		for _, s := range got.Sites {
			until := "the browser closes"
			switch {
			case s.Until > 0:
				until = time.Unix(s.Until, 0).In(loc).Format("2006-01-02")
			case s.Cookies == 0:
				until = "-"
			}
			storage := "-"
			if len(s.Storage) > 0 {
				storage = strings.Join(s.Storage, ", ")
			}
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", s.Site, s.Cookies, until, storage)
		}
		w.Flush()
	}
	fmt.Fprintln(out, got.AtRest)
}

func browserSignOut(ctx context.Context, d browserCaller, ref api.BrowserRef, site string, out io.Writer) error {
	var got api.BrowserSignOutResult
	if err := d.call(ctx, "browser.signOut", api.BrowserSignOutParams{SessionID: ref.SessionID, ProjectID: ref.ProjectID, Site: site}, &got); err != nil {
		return err
	}
	defer func() {
		switch got.TabsClosed {
		case 0:
		case 1:
			fmt.Fprintf(out, "1 tab that had %s open was closed.\n", got.Site)
		default:
			fmt.Fprintf(out, "%d tabs that had %s open were closed.\n", got.TabsClosed, got.Site)
		}
	}()
	if got.Removed == 0 && got.Storage == 0 {
		fmt.Fprintf(out, "The browser kept nothing for %s.\n", got.Site)
		return nil
	}
	cookies := fmt.Sprintf("%d cookies", got.Removed)
	if got.Removed == 1 {
		cookies = "1 cookie"
	}
	switch got.Storage {
	case 0:
		fmt.Fprintf(out, "Signed out of %s: %s removed. It kept nothing in storage.\n", got.Site, cookies)
	case 1:
		fmt.Fprintf(out, "Signed out of %s: %s removed, and what 1 of its origins kept in storage.\n", got.Site, cookies)
	default:
		fmt.Fprintf(out, "Signed out of %s: %s removed, and what %d of its origins kept in storage.\n", got.Site, cookies, got.Storage)
	}
	return nil
}
