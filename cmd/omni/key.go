package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const keyHelp = `omni key — your own API keys, for omni's native sessions

USAGE
    omni key [--json]
    omni key add <provider> [--all-projects | --no-project]
    omni key enable <provider> [--all-projects]
    omni key disable <provider> [--all-projects]
    omni key remove <provider>
    omni key cap <dollars | none>

Providers are anthropic and openai. A native session calls its provider's API with
the key you add here, and with no other: a key in your environment or in
~/.omni/credentials isn't used for this. Claude Code and Codex keep their own
sign-ins and aren't affected. A subscription sign-in isn't taken: make an API key in
the provider's console, and give it a spending limit there too.

"add" asks for the key at this terminal and doesn't show what you type. It never
takes a key as an argument, which other programs can see, or from a pipe. The key
goes in your OS keychain (macOS Keychain, or the Secret Service on Linux), under
"omni provider API keys", and can't be read back through omni. It never reaches
omni's log, config, recordings, or any command a session runs. On a Linux machine
with no keyring (a server, a container, SSH) it goes in provider-keys.secret in
omni's home instead, unencrypted and readable by you alone, and omni says so.

A key covers only the projects you enable it for. "add" offers the project of the
folder you're in, or every project. "enable" adds this folder's project, and
"disable" takes it away; with --all-projects they turn every project on or off.

The first key you add shows [budget], what sessions may spend, and offers a daily
cap in dollars. "cap" sets that cap later, and "cap none" takes it away. omni.conf's
own [budget] wins over it. "remove" takes the key out: sessions
send nothing more with it from their next turn.

FLAGS
    --all-projects   every project, now and later
    --no-project     no project yet: enable one later
    --json           the daemon's answer, on one line
`

// keyCaller is the daemon, as far as these commands need it.
type keyCaller interface {
	call(ctx context.Context, method string, params, out any) error
}

// keyTerm is the terminal a key is typed at.
type keyTerm interface {
	IsTerminal() bool
	// Secret reads a line without echoing it.
	Secret(prompt string) (string, error)
	// Line reads a line that can be shown.
	Line(prompt string) (string, error)
}

type stdTerm struct{ lines *bufio.Reader }

func (stdTerm) IsTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

func (stdTerm) Secret(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	data, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(data), err
}

func (t *stdTerm) Line(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	if t.lines == nil {
		t.lines = bufio.NewReader(os.Stdin)
	}
	line, err := t.lines.ReadString('\n')
	if errors.Is(err, io.EOF) && line != "" {
		err = nil
	}
	return strings.TrimSpace(line), err
}

type keyFlags struct {
	all, none, asJSON, helping bool
	words                      []string
}

func parseKeyFlags(raw []string) (keyFlags, error) {
	var f keyFlags
	for _, arg := range raw {
		switch {
		case arg == "--all-projects":
			f.all = true
		case arg == "--no-project":
			f.none = true
		case arg == "--json":
			f.asJSON = true
		case arg == "--help" || arg == "-h":
			f.helping = true
		case strings.HasPrefix(arg, "-") && arg != "-":
			// No flag takes a key, so nothing a person types here can be mistaken
			// for one and echoed back.
			return f, errors.New("unknown flag")
		default:
			f.words = append(f.words, arg)
		}
	}
	if f.all && f.none {
		return f, errors.New("--all-projects and --no-project don't go together")
	}
	return f, nil
}

func runKey(inv *Invocation) int {
	f, err := parseKeyFlags(inv.SubcommandArgs)
	if err != nil {
		return usageError(keyHelp, "%v", err)
	}
	if f.helping {
		fmt.Fprint(os.Stdout, keyHelp)
		return exitOK
	}
	ctx, stop := signalContext()
	defer stop()
	verb, args := "list", []string(nil)
	if len(f.words) > 0 {
		verb, args = f.words[0], f.words[1:]
	}
	wantArgs := map[string]int{"list": 0, "add": 1, "enable": 1, "disable": 1, "remove": 1, "cap": 1}
	n, ok := wantArgs[verb]
	if !ok {
		// Not quoted: what was typed here could be a key pasted in the wrong place.
		return usageError(keyHelp, "unknown key command")
	}
	if len(args) != n {
		return usageError(keyHelp, "key %s takes %d argument(s)", verb, n)
	}
	if verb != "list" && verb != "cap" && !slices.Contains(apikeys.Families, args[0]) {
		return usageError(keyHelp, "omni keeps keys for %s only", strings.Join(apikeys.Families, " and "))
	}
	// add reads the key before anything else, so a terminal is checked first and
	// nothing is started for a key that won't be given.
	t := &stdTerm{}
	if verb == "add" && !t.IsTerminal() {
		errorf("omni key add reads the key at a terminal, so it isn't shown or kept in your shell's history, and stdin isn't one. Run it in a terminal, or add the key in the app's settings.")
		return exitUsage
	}
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	wd, _ := os.Getwd()
	k := keyCommand{d: d, t: t, out: os.Stdout, errOut: os.Stderr, wd: wd, flags: f}
	switch verb {
	case "list":
		return k.list(ctx)
	case "add":
		return k.add(ctx, args[0])
	case "enable":
		return k.enable(ctx, args[0], true)
	case "disable":
		return k.enable(ctx, args[0], false)
	case "remove":
		return k.remove(ctx, args[0])
	default:
		return k.cap(ctx, args[0])
	}
}

type keyCommand struct {
	d      keyCaller
	t      keyTerm
	out    io.Writer
	errOut io.Writer
	wd     string
	flags  keyFlags
}

func (k keyCommand) fail(err error) int {
	var refused *api.Error
	if errors.As(err, &refused) {
		fmt.Fprintf(k.errOut, "omni: %s\n", refused.Message)
	} else {
		fmt.Fprintf(k.errOut, "omni: %v\n", err)
	}
	return exitUnavailable
}

func (k keyCommand) list(ctx context.Context) int {
	var got api.KeyListResult
	if err := k.d.call(ctx, "key.list", api.Empty{}, &got); err != nil {
		return k.fail(err)
	}
	if k.flags.asJSON {
		return printJSONTo(k.out, got)
	}
	if got.Problem != "" {
		fmt.Fprintf(k.errOut, "omni: %s\n", cell(got.Problem))
	}
	w := tabwriter.NewWriter(k.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PROVIDER\tKEY\tCOVERS")
	for _, key := range got.Keys {
		state, covers := "none", "-"
		if key.Added {
			state, covers = "added", coverage(key)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", cell(key.Provider), state, covers)
	}
	w.Flush()
	fmt.Fprintf(k.out, "\n%s\n", got.Kept)
	k.showBudget(got.Budget)
	return exitOK
}

func coverage(key api.ProviderKey) string {
	if key.AllProjects {
		return "every project"
	}
	if len(key.Projects) == 0 {
		return "no project yet: omni key enable " + key.Provider
	}
	names := make([]string, 0, len(key.Projects))
	for _, p := range key.Projects {
		name := p.Name
		if name == "" {
			name = string(p.ID)
		}
		names = append(names, cell(name))
	}
	return strings.Join(names, ", ")
}

func (k keyCommand) showBudget(b api.BudgetCaps) {
	fmt.Fprintln(k.out, "\n[budget]")
	for _, line := range b.Lines {
		fmt.Fprintf(k.out, "  %s\n", line)
	}
}

func (k keyCommand) add(ctx context.Context, provider string) int {
	if !k.t.IsTerminal() {
		fmt.Fprintln(k.errOut, "omni: omni key add reads the key at a terminal, and stdin isn't one")
		return exitUsage
	}
	value, err := k.t.Secret(fmt.Sprintf("%s API key (not shown): ", provider))
	if err != nil {
		fmt.Fprintln(k.errOut, "omni: the key can't be read")
		return exitUnavailable
	}
	value = strings.TrimSpace(value)
	p := api.KeyAddParams{Provider: provider, Key: value, AllProjects: k.flags.all}
	if !k.flags.all && !k.flags.none {
		// The stricter choice is the default: this project alone.
		answer, err := k.t.Line(fmt.Sprintf("Use it for [1] the project of %s (the default) or [2] every project? ", k.wd))
		if err != nil {
			fmt.Fprintln(k.errOut, "omni: nothing was added")
			return exitUnavailable
		}
		switch answer {
		case "", "1":
			p.Here = k.wd
		case "2":
			p.AllProjects = true
		default:
			fmt.Fprintln(k.errOut, "omni: nothing was added: answer 1 or 2")
			return exitUsage
		}
	}
	var got api.KeyAddResult
	err = k.d.call(ctx, "key.add", p, &got)
	value, p.Key = "", ""
	if err != nil {
		return k.fail(err)
	}
	if k.flags.asJSON {
		return printJSONTo(k.out, got)
	}
	// The daemon's list says when a key went somewhere a person should know about:
	// a file, where there's no keyring.
	var now api.KeyListResult
	if err := k.d.call(ctx, "key.list", api.Empty{}, &now); err == nil && now.Problem != "" {
		fmt.Fprintf(k.out, "Added your %s key. It covers %s.\n", cell(provider), coverage(got.Key))
		fmt.Fprintf(k.errOut, "omni: %s\n", cell(now.Problem))
	} else {
		fmt.Fprintf(k.out, "Added your %s key to the keychain. It covers %s.\n", cell(provider), coverage(got.Key))
	}
	if got.First {
		k.offerCap(ctx, got.Budget)
	}
	return exitOK
}

// offerCap shows [budget] after a first key, and offers a day's cap.
func (k keyCommand) offerCap(ctx context.Context, b api.BudgetCaps) {
	k.showBudget(b)
	if b.Locked != "" || b.Limits.DayDollars > 0 {
		return
	}
	answer, err := k.t.Line("Set a daily spend cap in dollars, or press Enter to skip: ")
	if err != nil || answer == "" {
		fmt.Fprintln(k.out, "No cap set. Set one later with: omni key cap <dollars>")
		return
	}
	dollars, err := parseDollars(answer)
	if err != nil {
		fmt.Fprintf(k.errOut, "omni: %v. Set one later with: omni key cap <dollars>\n", err)
		return
	}
	var caps api.BudgetCaps
	if err := k.d.call(ctx, "budget.setDayCap", api.BudgetDayCapParams{DayMaxDollars: dollars}, &caps); err != nil {
		k.fail(err)
		return
	}
	fmt.Fprintf(k.out, "Native sessions stop for the day once they've spent $%.2f.\n", caps.Limits.DayDollars)
}

func parseDollars(s string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(s), "$"), 64)
	if err != nil || v <= 0 || v > 1e9 {
		return 0, errors.New("a cap is a number of dollars more than 0")
	}
	return v, nil
}

func (k keyCommand) cap(ctx context.Context, arg string) int {
	dollars := 0.0
	if arg != "none" {
		var err error
		if dollars, err = parseDollars(arg); err != nil {
			fmt.Fprintf(k.errOut, "omni: %v, or none\n", err)
			return exitUsage
		}
	}
	var caps api.BudgetCaps
	if err := k.d.call(ctx, "budget.setDayCap", api.BudgetDayCapParams{DayMaxDollars: dollars}, &caps); err != nil {
		return k.fail(err)
	}
	if k.flags.asJSON {
		return printJSONTo(k.out, caps)
	}
	k.showBudget(caps)
	return exitOK
}

// enable turns a key on or off for this folder's project, or for every project.
func (k keyCommand) enable(ctx context.Context, provider string, on bool) int {
	var list api.KeyListResult
	if err := k.d.call(ctx, "key.list", api.Empty{}, &list); err != nil {
		return k.fail(err)
	}
	i := slices.IndexFunc(list.Keys, func(key api.ProviderKey) bool { return key.Provider == provider })
	if i < 0 || !list.Keys[i].Added {
		fmt.Fprintf(k.errOut, "omni: there's no %s key: add one with omni key add %s\n", cell(provider), cell(provider))
		return exitUsage
	}
	now := list.Keys[i]
	p := api.KeyScopeParams{Provider: provider}
	for _, proj := range now.Projects {
		p.Projects = append(p.Projects, proj.ID)
	}
	switch {
	case k.flags.all:
		p.AllProjects = on
	case on:
		p.AllProjects, p.Here = now.AllProjects, k.wd
	default:
		if now.AllProjects {
			fmt.Fprintln(k.errOut, "omni: the key covers every project. Take that away first with: omni key disable "+provider+" --all-projects, then enable the projects you want")
			return exitUsage
		}
		var found api.ResolveResult
		if err := k.d.call(ctx, "project.resolve", api.ResolveParams{Path: k.wd}, &found); err != nil {
			return k.fail(err)
		}
		if found.Project == nil {
			fmt.Fprintln(k.errOut, "omni: this folder isn't in an omni project, so the key doesn't cover it")
			return exitOK
		}
		p.Projects = slices.DeleteFunc(p.Projects, func(id event.ProjectID) bool { return id == found.Project.ID })
	}
	var got api.ProviderKey
	if err := k.d.call(ctx, "key.scope", p, &got); err != nil {
		return k.fail(err)
	}
	if k.flags.asJSON {
		return printJSONTo(k.out, got)
	}
	fmt.Fprintf(k.out, "Your %s key covers %s.\n", cell(provider), coverage(got))
	return exitOK
}

func (k keyCommand) remove(ctx context.Context, provider string) int {
	var got api.KeyListResult
	if err := k.d.call(ctx, "key.remove", api.KeyRef{Provider: provider}, &got); err != nil {
		return k.fail(err)
	}
	if k.flags.asJSON {
		return printJSONTo(k.out, got)
	}
	fmt.Fprintf(k.out, "Removed your %s key. Native sessions send nothing more with it from their next turn.\n", cell(provider))
	return exitOK
}
