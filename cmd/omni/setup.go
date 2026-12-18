package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

const statusHelp = `omni status — say whether a session would run, and what omni keeps

USAGE
    omni status [--json]

FLAGS
    --json    one object: {"schema_version":1,"status":...,"settings":...}, the
              daemon's daemon.status and daemon.settings

Not being ready isn't a failure of this command, which exits 0 once it has an
answer. The answer comes from the daemon, which is started if it isn't running.
`

const agentsHelp = `omni agents — show Claude Code and Codex, and link them to omni

USAGE
    omni agents [--json]
    omni agents link <agent>
    omni agents unlink <agent>

Each agent reports for itself whether it's installed and signed in. omni never
signs in for you: run the command shown in your own terminal, and check again.

Linking says you want the agent used in omni. It runs on your account, under the
agent's own permission rules and not omni's sandbox. Linking starts nothing.

FLAGS
    --json    the daemon's answer, on one line
`

const modelsHelp = `omni models — list models, and set the default

USAGE
    omni models [--json]
    omni models set <model> [--backend <name>]
    omni models refresh [<provider>]

A session that names no model gets the default. Running sessions keep theirs.
<name> is a backend declared in omni.conf, or a gateway. What omni.conf sets wins, so a default
set there has to be changed there.

"refresh" asks each provider, or one, for the models it offers: one request to its
models list, and no model call. Listing omni does nothing else to reach a provider,
so a list stays as it was until you refresh it. A provider's own API is asked once
you've added a key for it (omni key add), and a backend or gateway that takes a key
isn't asked while omni holds real credentials. Claude Code and Codex are listed as agents
once linked (omni agents), and start their own sessions rather than set the default.

FLAGS
    --backend <name>  what the model runs on
    --json            the daemon's answer, on one line
`

// setupCall connects, makes one call and hangs up.
func setupCall(method string, params, out any) error {
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return err
	}
	defer d.close()
	return d.call(ctx, method, params, out)
}

// setupArgs splits a command's arguments, and handles what they all share. done is
// true if there's nothing left to do, and code is then what to exit with.
func setupArgs(verb, help string, args []string) (words []string, asJSON, done bool, code int) {
	for _, arg := range args {
		switch {
		case arg == "--json":
			asJSON = true
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, help)
			return nil, false, true, exitOK
		case strings.HasPrefix(arg, "-"):
			return nil, false, true, usageErr(help, "unknown %s argument %q", verb, arg)
		default:
			words = append(words, arg)
		}
	}
	return words, asJSON, false, exitOK
}

func printJSON(v any) int { return printJSONTo(os.Stdout, v) }

func printJSONTo(w io.Writer, v any) int {
	data, err := json.Marshal(v)
	if err != nil {
		return report(err)
	}
	fmt.Fprintf(w, "%s\n", data)
	return exitOK
}

func runStatus(inv *Invocation) int {
	words, asJSON, done, code := setupArgs("status", statusHelp, inv.SubcommandArgs)
	if done {
		return code
	}
	if len(words) > 0 {
		return usageErr(statusHelp, "unknown status argument %q", words[0])
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	var status api.StatusResult
	if err := d.call(ctx, "daemon.status", api.Empty{}, &status); err != nil {
		return report(err)
	}
	var settings api.SettingsResult
	if err := d.call(ctx, "daemon.settings", api.Empty{}, &settings); err != nil {
		return report(err)
	}
	if asJSON {
		return printJSON(struct {
			SchemaVersion int                `json:"schema_version"`
			Status        api.StatusResult   `json:"status"`
			Settings      api.SettingsResult `json:"settings"`
		}{1, status, settings})
	}
	printStatus(status, settings)
	return exitOK
}

func printStatus(st api.StatusResult, set api.SettingsResult) {
	if st.Ready {
		fmt.Fprintln(os.Stdout, "ready: a session would run")
	} else {
		fmt.Fprintln(os.Stdout, "not ready")
	}
	fmt.Fprintf(os.Stdout, "\nmodel     %s\n", cell(st.Model.Default))
	if st.Model.Problem != "" {
		fmt.Fprintf(os.Stdout, "          %s\n", cell(st.Model.Problem))
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "\nPROVIDER\tKIND\tSTATE\tACTIVE")
	for _, p := range st.Providers {
		active := ""
		if p.Active {
			active = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", cell(p.Name), cell(p.Kind), cell(p.State), active)
	}
	w.Flush()
	if set.Sandbox.Kind == "" {
		// sandbox.external has none, and empty brackets would read as a fault.
		fmt.Fprintf(os.Stdout, "\nsandbox   %s\n", cell(set.Sandbox.State))
	} else {
		fmt.Fprintf(os.Stdout, "\nsandbox   %s (%s)\n", cell(set.Sandbox.State), cell(set.Sandbox.Kind))
	}
	if set.Sandbox.Detail != "" {
		fmt.Fprintf(os.Stdout, "          %s\n", cell(set.Sandbox.Detail))
	}
	for _, rule := range set.Sandbox.Rules {
		fmt.Fprintf(os.Stdout, "          %s\n", rule)
	}
	size := fmt.Sprintf("%d bytes", set.Data.Bytes)
	if set.Data.Partial {
		size = "at least " + size
	}
	fmt.Fprintf(os.Stdout, "\ndata      %s: %d sessions, %s\n", set.Data.Home, set.Data.Sessions, size)
	fmt.Fprintf(os.Stdout, "recording %s\n", onOff(set.Data.Recording))
	printBrowser(st.BrowserSetup, st.Browser)
}

// printBrowser says whether omni's browser is on, and which levels of browser and
// computer use omni allows. A refused one waits on omni itself, so the list of what
// it waits for is the whole answer. A browser that's off is allowed nothing, so then
// no level is listed.
func printBrowser(setup *api.BrowserSetup, levels []api.LevelStatus) {
	fmt.Fprintln(os.Stdout)
	switch {
	case setup == nil:
		// An older daemon, which doesn't say whether its browser is on.
	case !setup.On:
		fmt.Fprintf(os.Stdout, "browser   off\n")
		if setup.Off != "" {
			fmt.Fprintf(os.Stdout, "          %s\n", cell(setup.Off))
		}
		return
	case setup.Chrome == "" || setup.Chrome == api.ChromeInstalled:
		fmt.Fprintf(os.Stdout, "browser   on\n")
	case setup.Chrome == api.ChromeApp:
		fmt.Fprintf(os.Stdout, "browser   on, in the omni app's own browser\n")
	default:
		fmt.Fprintf(os.Stdout, "browser   on, not ready\n")
		fmt.Fprintf(os.Stdout, "          %s\n", cell(setup.Problem))
		fmt.Fprintf(os.Stdout, "          At a terminal, omni setup chrome installs it.\n")
	}
	for i, l := range levels {
		label := ""
		if i == 0 {
			label = "levels"
		}
		state := "not yet"
		if l.Allowed {
			state = "allowed"
		}
		fmt.Fprintf(os.Stdout, "%-9s %s: %s\n", label, cell(l.Title), state)
		for _, m := range l.Missing {
			fmt.Fprintf(os.Stdout, "            waits for %s\n", cell(m))
		}
	}
	if len(levels) > 0 {
		fmt.Fprintln(os.Stdout, "          These come with updates to omni. No setting turns them on.")
	}
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func runAgents(inv *Invocation) int {
	words, asJSON, done, code := setupArgs("agents", agentsHelp, inv.SubcommandArgs)
	if done {
		return code
	}
	switch {
	case len(words) == 0:
	case words[0] != "link" && words[0] != "unlink":
		return usageErr(agentsHelp, "unknown agents command %q", words[0])
	case len(words) != 2:
		return usageErr(agentsHelp, "agents %s takes one agent", words[0])
	default:
		var got api.AgentStatus
		linked := words[0] == "link"
		err := setupCall("agent.link", api.AgentLinkParams{Agent: words[1], Linked: linked}, &got)
		if err != nil {
			return report(err)
		}
		if asJSON {
			return printJSON(got)
		}
		if linked {
			fmt.Fprintf(os.Stdout, "%s is linked. It runs on your account, under its own permission rules, not omni's sandbox.\n", cell(got.Label))
		} else {
			fmt.Fprintf(os.Stdout, "%s is no longer linked.\n", cell(got.Label))
		}
		return exitOK
	}

	var got api.AgentStatusResult
	if err := setupCall("agent.status", api.Empty{}, &got); err != nil {
		return report(err)
	}
	if asJSON {
		return printJSON(got)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "AGENT\tSTATE\tVERSION\tHOW\tLINKED\tTO SIGN IN")
	for _, a := range got.Agents {
		login := "-"
		if a.State != api.AgentSignedIn && a.State != api.AgentNotInstalled {
			login = a.Login
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%v\t%s\n", cell(a.Name), cell(a.State), cell(a.Version), cell(a.Method), a.Linked, cell(login))
	}
	w.Flush()
	return exitOK
}

func runModels(inv *Invocation) int {
	var args []string
	backend := ""
	raw := inv.SubcommandArgs
	for i := 0; i < len(raw); i++ {
		switch {
		case raw[i] == "--backend" && i+1 < len(raw):
			i++
			backend = raw[i]
		case raw[i] == "--backend":
			return usageErr(modelsHelp, "--backend takes a name")
		case strings.HasPrefix(raw[i], "--backend="):
			backend = strings.TrimPrefix(raw[i], "--backend=")
		default:
			args = append(args, raw[i])
		}
	}
	words, asJSON, done, code := setupArgs("models", modelsHelp, args)
	if done {
		return code
	}
	switch {
	case len(words) == 0:
		if backend != "" {
			return usageErr(modelsHelp, "--backend goes with models set")
		}
		return listModels(asJSON)
	case words[0] == "refresh":
		if backend != "" || len(words) > 2 {
			return usageErr(modelsHelp, "models refresh takes one provider, or none")
		}
		p := api.ModelRefreshParams{}
		if len(words) == 2 {
			p.Provider = words[1]
		}
		var got api.ModelListResult
		if err := setupCall("model.refresh", p, &got); err != nil {
			return report(err)
		}
		if asJSON {
			return printJSON(got)
		}
		return showModels(got)
	case words[0] != "set":
		return usageErr(modelsHelp, "unknown models command %q", words[0])
	case len(words) != 2:
		return usageErr(modelsHelp, "models set takes one model")
	}
	var status api.StatusResult
	if err := setupCall("daemon.setModel", api.SetModelParams{Model: words[1], Backend: backend}, &status); err != nil {
		return report(err)
	}
	if asJSON {
		return printJSON(status)
	}
	fmt.Fprintf(os.Stdout, "new sessions use %s\n", cell(status.Model.Default))
	if status.Model.Problem != "" {
		fmt.Fprintf(os.Stderr, "omni: it can't run yet: %s\n", cell(status.Model.Problem))
	}
	return exitOK
}

func listModels(asJSON bool) int {
	var got api.ModelListResult
	if err := setupCall("model.list", api.Empty{}, &got); err != nil {
		return report(err)
	}
	if asJSON {
		return printJSON(got)
	}
	return showModels(got)
}

func showModels(got api.ModelListResult) int {
	if len(got.Models) == 0 && len(got.Agents) == 0 {
		fmt.Fprintln(os.Stderr, "no models: declare a backend, or set native.model, in omni.conf, then omni models refresh")
	}
	if len(got.Models) > 0 {
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "MODEL\tBACKEND\tPROVIDER\tFROM\tSTATE\tDEFAULT")
		for _, m := range got.Models {
			def, from := "", "config"
			if m.Default {
				def = "yes"
			}
			if m.Listed {
				from = "listed"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", cell(m.Model), cell(m.Backend), cell(m.Provider), from, cell(m.State), def)
		}
		w.Flush()
	}
	for _, a := range got.Agents {
		fmt.Fprintf(os.Stdout, "agent %s (%s): %s\n", cell(a.Agent), cell(a.Label), cell(a.State))
	}
	for _, p := range got.Providers {
		switch {
		case p.Problem != "" && p.ListedAt != "":
			fmt.Fprintf(os.Stderr, "%s: %s (listed %s)\n", cell(p.Label), cell(p.Problem), cell(p.ListedAt))
		case p.Problem != "" && p.ReasonCode != api.ListHeld:
			fmt.Fprintf(os.Stderr, "%s: %s\n", cell(p.Label), cell(p.Problem))
		}
	}
	if got.Locked {
		fmt.Fprintln(os.Stderr, "omni.conf sets the default, so change it there")
	}
	return exitOK
}
