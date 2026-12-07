package main

import (
	"fmt"
	"strings"

	"github.com/ergonlabs-io/omni/internal/profile"
)

// helpText renders `omni --help`, following internal-docs/09-cli-design.md §5.
//
// Examples come before flags because people scan for the example matching their
// intent. The AGENTS section shows detection status because "is my agent
// installed" is a real question and --help is where people look. The
// passthrough rule is restated at the bottom because it is the single most
// surprising behavior.
func helpText() string {
	var b strings.Builder

	b.WriteString(`omni — run coding agents through an interception proxy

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
    init         create or repair ~/.omni
    config       show, check, and locate configuration
    run          run an agent (unambiguous form)
    serve        run the omni daemon, or install it as a service
    daemon       restart, stop or uninstall the daemon
    report       model costs and prompt cache misses
    eval         fork a recorded session, re-run variants of it, and compare
    route        run fresh child sessions on another model, on an eval's receipt
    sessions     list the daemon's sessions
    attach       follow a session read-only, or a background task and talk to it
    chat         talk to a session, one line at a time
    revert       undo what a native session did to your files
    todo         show a session's todo list
    mcp          credentials for MCP servers
    approve      list what sessions are waiting on, and answer it
    unlock       give a session the password of a PDF it can't open
    stop         stop what a session is doing, without asking its model
    breaker      see and clear the circuit breakers that stopped a session
    activity     what a session's browser steps did, in plain words
    browser      sign in to a site in a project's browser, and see its sign-ins
    doc          read and edit Office files, from a session's commands
    ocr          the OCR model that reads scanned PDF pages on this machine
    setup        install the document engine or the browser driver
    acp          serve editors over ACP v1 on stdin and stdout
    ask          put a question to a session, and print its answer
    inbox        list the messages sessions haven't read yet
    escalations  list or dismiss notifications for you
    tasks        list background commands and child sessions, with cost
    schedule     run a prompt later, once or again and again
    memory       the notes a project's sessions keep; accept what a session proposed
    status       say whether a session would run, and what omni keeps
    agents       show Claude Code and Codex, and link them to omni
    models       list models, and set the default
    gateway      connect omni to an inference gateway
    key          add your own API key for native sessions, and a spend cap
    project      settings for every session in a project: omni project config
    device       show this device's name, or set it once; rotate its key
    whoami       show this device's name and its key's fingerprint
    peers        pair with other devices by a short code; revoke, renew, vouch

  Reserved, not yet implemented — these exit with an error:
    ca           manage the Tier 2 certificate authority
    completions  generate shell completions

FLAGS
    --mode <off|record>         interception mode (default: from config)
    --record                    record this session to ~/.omni/sessions;
                                off by default, because recorded prompts
                                contain your working directory's source
    --no-record                 force recording off for this run
    --bridge                    let this session message other sessions, whether
                                or not the project turned the bridge on. Refused
                                with permission checks skipped or full access;
                                interactive shells and web search stay off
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
    --record-only               shorthand for --mode record --record
    --model-map <from=to>       one-off model rewrite; repeatable
    -c <key=value>              override one config key for this run;
                                repeatable, and it beats everything else
    --dry-run                   print what would happen; launch nothing
    -v, --verbose               diagnostics to stderr; repeatable
    --version                   version, commit, build date

  Reserved, not yet implemented:
    --all-traffic               Tier 2 full MITM; errors on agents that
                                cannot support it, otherwise does nothing

Everything after <agent> is passed through untouched. ` + "`omni claude --help`" + `
shows Claude Code's help; use ` + "`omni --help`" + ` for this.
`)

	return b.String()
}
