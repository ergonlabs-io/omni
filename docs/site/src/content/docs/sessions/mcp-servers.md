---
title: MCP servers
summary: How native sessions use the servers in a project's .mcp.json, what has to
  be approved, and what a server can and can't reach.
last_updated: 2026-10-30
related:
  - ../configuration/configuration-file/
  - ../configuration/credentials/
---

# MCP servers

Native sessions use the MCP servers a project already has configured for Claude
Code. There's nothing to import: omni reads `.mcp.json` from the workspace and the
directories above it, up to the top of the repository, and the nearest definition of
a name wins.

```json
{
  "mcpServers": {
    "search": { "command": "npx", "args": ["-y", "some-mcp-server"] },
    "docs": { "type": "http", "url": "https://docs.example.com/mcp" }
  }
}
```

Stdio and Streamable HTTP servers work. The older SSE transport doesn't, and a
server using it is listed as unusable with the reason. A file that can't be read
costs the session its servers, says so, and nothing else happens.

## Tools load when they're used

Every session has one fixed `mcp` tool, whatever servers exist. Servers can come and
go without changing the tool list or the prompt prefix, so they never cost a cache
rebuild. The session's context holds server names and, once a server has started,
its tool names. A description and a schema reach the model only when it asks for
that tool.

The usage on a session's log records what each server's tools take up: all of its
definitions, and what the model really received.

## What needs approval

A server is someone else's code, and `.mcp.json` is a file in a repository you may
have just cloned. Opening a session runs nothing.

| What | Approval |
|---|---|
| Starting a server | Every time, showing the exact command or URL |
| Network for a stdio server | Asked for in the start, with a reason |
| Calling a tool | Every call, showing the arguments |

Calling a tool offers **always allow**, for that one tool until the session next
stops. Hints a server gives about its tools, such as calling one read-only, change
nothing here: they're the server's word about itself.

A call that was interrupted, or that got no answer, is reported as having an unknown
outcome, and the model is told to check before running it again.

## What a server can reach

A **stdio server** runs in the session's sandbox, under the same rules as a command.
It can read the session's folders and the system, write the read-write folders, and
reach no network unless that was approved. The paths the sandbox always keeps shut
stay shut. It stops when the session does.

An **HTTP server** is reached by omni itself, outside the sandbox, so connecting is
approved as network access to that URL. Anything the model sends it leaves this
machine. Redirects aren't followed, and a URL has to be `https` unless the server is
on this machine.

Sessions can't change `.mcp.json`: it's one of the files the sandbox locks in every
read-write folder.

## Credentials

A server gets no credentials from omni:

- Its environment holds only ordinary settings, such as `PATH` and the language,
  plus whatever `env` in the file sets. Nothing else in omni's environment reaches it.
- A placeholder in the file, such as `${GITHUB_TOKEN}`, isn't filled in, and a server
  that needs one can't be used. `${VAR:-default}` takes its default.
- An HTTP server gets the `headers` in the file, as written, and no others.
- There's no OAuth sign-in, so a server that answers 401 reports that it wants
  credentials.

So a server that needs a token doesn't work in a native session yet. This follows
[the same rule](../configuration/configuration-file/#native-sessions-dont-use-real-provider-credentials)
as provider keys, until the sandbox has had an independent review.

## Limits

- Servers are read when a session starts running, and a change to `.mcp.json` applies
  from its next run.
- A server stopped with the session starts again on next use, with a new approval.
- If omni itself crashes, a stdio server is told by its stdin closing. One that
  ignores that keeps running, inside its sandbox, until it's stopped by hand.
- Tool results longer than a command's output limit keep their start and end, and the
  whole of them goes to a file the session can read. Only text reaches the model.
