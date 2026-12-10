package main

import (
	"fmt"
	"os"

	"github.com/ergonlabs-io/omni/internal/acp"
)

const acpHelp = `omni acp — serve editors over ACP v1 on stdin and stdout

USAGE
    omni acp

Newline-delimited JSON-RPC 2.0. Only protocol messages go to stdout.
Native sessions accept text prompts, stream committed log items, and support
permissions and turn cancellation. Wrapped Claude Code and Codex sessions,
including headless ones, are listed and readable but are read-only through ACP;
the agent's own interface owns prompts, cancellation and permission answers.

Permissions use the same approval.authenticate and approval.decide path as
omni approve. A yes requiring a terminal token cannot be given by an editor
without that token; use omni approve in a terminal of your own. Structured
questions also need omni approve --response. Editor MCP servers are refused;
configure trusted servers in omni. ACP v2 is not advertised or implemented.

session/load replays the log. For reconnects, _meta.omniCursor is the last seq
received; replay resumes after it. Updates include _meta.omniCursor. Ephemeral
previews, peers, session trees, taint and cost accounting have no ACP projection.
Native patches are shown as patch text because full old/new text is not logged.
`

func runACP(inv *Invocation) int {
	if len(inv.SubcommandArgs) > 0 {
		if len(inv.SubcommandArgs) == 1 && (inv.SubcommandArgs[0] == "--help" || inv.SubcommandArgs[0] == "-h") {
			fmt.Fprint(os.Stdout, acpHelp)
			return exitOK
		}
		errorf("acp takes no arguments")
		return exitUsage
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	hello := d.hello
	hello.Client.Name = "omni-acp"
	server := acp.Server{Backend: &acp.Daemon{Socket: d.socket, Hello: hello}, Version: version,
		Logf: func(format string, args ...any) { fmt.Fprintf(os.Stderr, "omni acp: "+format+"\n", args...) }}
	if err = server.Serve(ctx, os.Stdin, os.Stdout); err != nil {
		return report(err)
	}
	return exitOK
}
