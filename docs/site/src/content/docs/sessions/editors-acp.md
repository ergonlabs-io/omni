---
title: Editors with ACP
summary: Drive native omni sessions from Zed and other ACP editors.
last_updated: 2026-12-10
---

Install `omni` on your PATH and run `omni init` once. Set up
[native sessions](../native-sessions/): add a key with `omni key add` and set a
default model with `omni models set <model>`. In Zed settings, add:

```json
{
  "agent_servers": {
    "omni": {
      "command": "omni",
      "args": ["acp"]
    }
  }
}
```

Open a project and select **omni** in the agent panel. Send a text prompt, watch
messages, thinking, tool progress and the plan, then try cancelling a running
turn. The daemon keeps the session when the editor closes. ACP v1 session loading
replays its durable log; the session list includes wrapped sessions too.

Each native session offers a **Model** option (an ACP session config option in the
`model` category). Zed shows it as the model picker in the agent panel. Choosing a model
switches the session from its next turn, as the
[desktop app's menu](../native-sessions/#change-a-sessions-model) does. The list is the
models of the backend sessions run on, in the API style of the session's history. A
switch made in the desktop app or another editor updates the picker while the session is
open.

Wrapped Claude Code and Codex sessions are read-only here, including headless
sessions. Use their own interface for prompts and permissions. Native permissions
use the same checks as `omni approve`. An editor generally has no terminal token,
so approvals on tainted sessions and person-only approvals may need
`omni approve <approval-id>` in your own foreground terminal. Cancelling a
permission dialog sends a plain rejection, when that option is offered.
Structured MCP questions require `omni approve <approval-id> --response '<json>'`.
Editor-provided MCP servers are refused; configure trusted servers in omni.

Only committed messages are streamed, so text appears when it reaches the log.
File patches appear as tool content: the log does not contain complete old/new
file text for ACP diff panels. ACP does not display messages between sessions, the session tree,
taint metadata, grants, model request records, ledger or cost lines. Use
`omni attach --json <session>` for the complete record. ACP v2 is not advertised.

Clients implementing reconnects may save the last checkpoint's `_meta.omniCursor`
and pass it to `session/load` in `_meta.omniCursor`; it is the last log sequence
already received, and replay starts at the next one. Only the last chunk of an
entry carries a checkpoint; a partially received entry can replay its chunks. Standard clients without
this extension replay from the beginning. The adapter stores no session data.
