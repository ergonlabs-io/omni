package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/profile"
)

// helpText renders `omni --help`.
//
// Examples come before flags because people scan for the example matching their
// intent. The AGENTS section shows detection status because "is my agent
// installed" is a real question and --help is where people look. The
// passthrough rule is restated at the bottom because it is the single most
// surprising behavior.
func helpText() string {
	var b strings.Builder

	b.WriteString(`omni — run coding agents on your machine, with their model traffic and actions in view

USAGE
    omni [flags] <agent> [agent-args...]
    omni <subcommand> [flags]

EXAMPLES
    omni claude                                  run Claude Code through omni
    omni --record claude                         ...and record the session
    omni --model-map claude-opus-5=claude-sonnet-5 claude
    omni codex --search                          flags after the agent go to it
    omni config show --agent claude              effective config + provenance
    omni attach backend-orders                   follow a session as it runs

AGENTS
`)

	for _, p := range profile.All() {
		status := "not found on PATH"
		if path, err := p.Resolve(); err == nil {
			status = "detected: " + path
		}
		fmt.Fprintf(&b, "    %-11s %-22s (%s)\n", p.Name, p.Desc, status)
	}

	b.WriteString(`
SUBCOMMANDS
  Sessions
    run          run an agent (unambiguous form)
    session      list the daemon's sessions, and manage them
    chat         talk to a session, one line at a time
    attach       follow a session read-only, or a background task and talk to it
    ask          put a question to a session, and print its answer
    stop         stop what a session is doing, without asking its model
    revert       undo what a native session did to your files
    tasks        what is running in the background: commands and child sessions
    todo         one session's checklist of the steps its model planned
    schedule     run a prompt later, once or again and again

  Waiting on you, and what happened
    approve      list what sessions are waiting on, and answer it
    inbox        list the messages sessions haven't read yet
    escalation   list or dismiss notifications for you
    activity     what a session's browser steps did, in plain words
    breaker      see and clear the circuit breakers that stopped a session
    unlock       give a session the password of a PDF it can't open
    report       model costs and prompt cache misses

  Setup and settings
    init         create or repair ~/.omni
    setup        install the document engine or the browser driver
    status       say whether a session would run, and what omni keeps
    key          manage API keys for native sessions, and a spend cap
    models       list models, and set the default
    gateway      connect omni to an inference gateway
    agents       show Claude Code and Codex, and link them to omni
    config       show, check, and locate configuration
    project      settings for every session in a project: omni project config
    mcp          credentials for MCP servers
    memory       manage the notes a project's sessions keep for later sessions
    serve        run the omni daemon, or install it as a service
    daemon       see, restart, stop or uninstall the daemon

  Tools
    browser      sign in to a site in a project's browser, and see its sign-ins
    doc          read documents and edit Office files from a session's commands
    acp          serve editors over ACP v1 on stdin and stdout

    help <command> says more about one of them; version says which omni this is
`)

	if experimentalOn() {
		b.WriteString("\n  Experimental, not part of this release\n")
		for _, name := range slices.Sorted(maps.Keys(experimentalCommands)) {
			fmt.Fprintf(&b, "    %-12s %s\n", name, experimentalCommands[name])
		}
	}

	b.WriteString(`
FLAGS
    --mode <off|record>         interception mode (default: from config)
    --record                    record this session to ~/.omni/sessions;
                                off by default, because recorded prompts
                                contain your working directory's source
    --no-record                 force recording off for this run
    --bridge                    the bridge, which is on by default for Claude Code
                                and Codex: this session can message other sessions,
                                and omni's taint gate is in front of every tool it
                                calls. Refused with permission checks skipped or
                                full access; interactive shells and web search
                                stay off. --bridge turns it on where the project
                                turned it off
    --no-bridge                 start this session without the bridge, and so
                                without omni's taint gate
    --browser                   let this session drive omni's browser as well
                                as its own browser tools, on real websites, as
                                omni's egress rules allow, signed out. It never
                                reaches this computer or a private network.
                                Pages it shows reach the agent's
                                provider as tool results, under your own plan.
                                Steps that need you are asked in omni, and only
                                you can say yes, from a terminal of your own.
                                Refused as --bridge is; needs omni.browser in
                                native.first_party_servers, and no recording
    --nudge                     when a message is waiting for an idle agent, type
                                a short reminder into its terminal, as well as
                                telling you. Only while you aren't typing and no
                                permission prompt is open. Claude Code only
    --model-map <from=to>       one-off model rewrite; repeatable
    -c <key=value>              override one config key for this run;
                                repeatable, and it beats everything else
    --dry-run                   print what would happen; launch nothing
    -v, --verbose               diagnostics to stderr; repeatable
    --version                   version, commit, build date

EXIT STATUS
    omni <agent> exits as the agent did. Otherwise: 0 done; 1 the command ran and
    found a conflict, a difference or a problem; 2 an omni doc call failed; 64
    usage; 65 refused data; 66 unreadable file; 69 unavailable; 70 a bug in omni;
    75 timed out; 78 bad configuration.

Everything after <agent> is passed through untouched. ` + "`omni claude --help`" + `
shows Claude Code's help; use ` + "`omni --help`" + ` for this.
`)

	return b.String()
}

// deprecatedCommands are old names that still run, with a warning that says the
// new one: the names that follow the daemon's method names.
var deprecatedCommands = map[string]string{
	"sessions":    "session",
	"escalations": "escalation",
}

// internalCommands are what omni runs for itself: an agent's configuration names
// them, and a person never types them, so no help lists them.
var internalCommands = []string{"bridge", "gate", "idle-hook"}

// runHelp is omni help [command].
func runHelp(inv *Invocation) int {
	if len(inv.SubcommandArgs) == 0 {
		fmt.Fprint(os.Stdout, helpText())
		return exitOK
	}
	name, rest := inv.SubcommandArgs[0], inv.SubcommandArgs[1:]
	if p := profile.Lookup(name); p != nil {
		fmt.Fprintf(os.Stdout, "omni %s runs %s, and what follows it is %s's own: see omni %s --help.\nomni --help lists the flags that go before it.\n", name, p.Desc, p.Name, name)
		return exitOK
	}
	if !profile.IsReserved(name) || slices.Contains(internalCommands, name) {
		errorf("no help for %q: omni --help lists the commands", name)
		return exitUsage
	}
	switch name {
	case "help", "version", "run", "ca", "completions":
		fmt.Fprint(os.Stdout, helpText())
		return exitOK
	}
	return runSubcommand(&Invocation{Subcommand: name, SubcommandArgs: append(slices.Clone(rest), "--help")})
}
