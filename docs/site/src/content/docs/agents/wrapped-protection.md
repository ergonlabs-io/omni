---
title: "Wrapped sessions: what protects them"
summary: What omni protects in a Claude Code or Codex session, and what it
  doesn't, compared with omni's own sessions.
last_updated: 2026-12-07
related:
  - ../claude-code/
  - ../codex/
  - ../../configuration/permissions/
---

# What a wrapped session is and isn't protected by

`omni claude` and `omni codex` run the agent you already have, on your own sign-in.
By default each session gets omni's **bridge**: it can message your other sessions, and
omni's **taint gate** sits in front of every tool the agent calls. Once the session has
taken in untrusted content, such as a web page, the gate holds what would act on it
until you say yes with `omni approve`.

```sh
omni --dry-run claude     # says whether the bridge and gate will be on, and why
omni --no-bridge claude   # one session without them
```

How the gate works, and when omni refuses to start a session without it, is in
[Claude Code and Codex: the bridge and the gate](../../configuration/permissions/#claude-code-and-codex-the-bridge-and-the-gate).

## Compared with omni's own sessions

A native session runs inside omni: its commands are in omni's sandbox, its network goes
through omni's proxy, and omni sees every tool call. A Claude Code or Codex session runs
the agent's own loop, its own tools and its own sandbox. omni sees each tool call's name
and input through the gate, before the call runs, and the model's traffic through its
proxy. It doesn't see what a command does. So a wrapped session is protected less, in
these ways:

| | Native session | Claude Code or Codex, with the bridge |
|---|---|---|
| Taint gate | Always. | On by default. Off with `--no-bridge` or the project's `bridge = false`, and then nothing below applies. |
| Taints on a web fetch or search, or an MCP answer | Yes. | Yes. |
| Taints on a file read from outside the project | Yes, by its read tools and by a command that could read there. | By the agent's read tools only. A command that reads a file outside, such as `cat ~/notes.txt`, doesn't taint, and Codex reads files with commands. |
| Taints on a downloaded file, of any type | Yes, by `read`, `edit`, `search` and `omni doc`, and by a command whose text names it. | When a read or edit tool names the file, or a command's text does, wherever the file is. `Grep` over a folder with a download in it doesn't taint, and nor does a file mentioned with `@` in Claude Code. See [Downloaded files](../../configuration/permissions/#downloaded-files). |
| Taints on a command's network use | Yes: a command with network, or a host it reaches. | Only when the command asks to leave the agent's sandbox. A command that reaches the network inside it, through Claude Code's proxy or with Codex's network on, doesn't taint: the agent's hook isn't told. |
| What a tainted session does waits for you | Commands, edits, MCP tools, messages. | The same, by tool name, with the gaps above. |
| Commands kept from omni's daemon and its keys | omni's sandbox keeps them out. | Only the agent's own sandbox does, where it holds: see the table [this table](../../configuration/permissions/#how-far-sessions-can-reach-omnis-own-files). |
| A yes only you can give | A command can't reach the daemon to try. | A command that makes a terminal of its own can get a token and say yes to its own session's approvals: see [Answering](../../configuration/permissions/#answering). |
| omni's browser pane and what the browser showed | A command can't reach the daemon to try. | A command the agent runs, or one still on the agent's terminal, is refused taking the browser over, typing into it, steering it and reading its captures. One that leaves the agent's process tree and its terminal isn't: it looks like the desktop app. |
| Git config a command writes | What runs a program, and where git fetches and pushes, is put back after each command: see [Git settings under a git-write grant](../../configuration/permissions/#git-settings-under-a-git-write-grant). | Not checked. A command can add a remote, route your next push to it, or set a hook or alias your own git runs later, as far as the agent's sandbox lets it write `.git`. |
| Network | Only through omni's proxy and its hosts. | Whatever the agent's sandbox allows. Claude Code's asks you before a new host; Codex's is on or off. omni's egress rules don't apply. |

So treat the gate on a wrapped session as a check that catches the common ways in,
web pages, searches, MCP servers and files from elsewhere, and asks before what follows
them. It isn't a boundary against an agent that is trying to get past it. For that,
run a native session.

For a session that is held to its folders and its network, use a
[native session](../../sessions/native-sessions/).
