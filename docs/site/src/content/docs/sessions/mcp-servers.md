---
title: MCP servers
summary: How native sessions use the servers in a project's .mcp.json, what has to
  be approved, and what a server can and can't reach.
last_updated: 2026-10-31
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

Servers you've set up for yourself in `~/.claude.json` count too, both the ones for
everywhere and the ones for this project. A project's definition of a name wins.

omni speaks every revision of the protocol, from `2024-11-05` to `2026-07-28`, and
settles on one with each server. Stdio, Streamable HTTP and the older HTTP+SSE
transport all work: name `"type": "sse"`, or let omni find it from an `http` entry. A
file that can't be read costs the session its servers, says so, and nothing else
happens.

An entry can also set:

| Key | Means |
|---|---|
| `timeout` | Milliseconds one request gets. Default 5 minutes |
| `startupTimeout` | Milliseconds a server gets to start. Default 30 seconds |
| `required` | A turn stops if the server can't be used, as when its entry is wrong. It doesn't start the server: that still takes an approval |

## Tools load when they're used

Every session has one fixed `mcp` tool, whatever servers exist. Servers can come and
go without changing the tool list or the prompt prefix, so they never cost a cache
rebuild. The session's context holds server names and, once a server has started,
the names of its tools and prompts and how many resources it has. A description and
a schema reach the model only when it asks for that tool. If a server's lists change,
only those names do.

The usage on a session's log records what each server's tools take up: all of its
definitions, and what the model really received.

## What a session can use

- **Tools**, including structured output.
- **Resources**, read by URI or from a template. A session can follow one, and is told
  when it has changed.
- **Prompts.** You invoke one by starting a message with `/mcp__<server>__<prompt>`.
  What comes back is the server's text, so it reaches the model as a tool result, with
  no more authority than any other.
- **Completion**, for suggestions as a prompt or template is filled in.
- **Tasks**, the official extension for long jobs. omni follows a task to its end, for
  up to an hour.
- **Logs and progress.** A server's log goes to the session's log for you to read, and
  never to the model. Progress shows while a call runs.

Models in native sessions read text. Images, audio and binary resources are saved to
a file in the session, and the result says what they are and where.

## What a server can ask for

A server only gets to ask while it's being used, and what it asks comes to you.

**Questions.** A server can ask you to fill in a form. The request says which server
it's from, and your answer goes to that server and not to the model. omni turns away
anything that looks like it's after a secret, such as a password, token or card
number, without showing it to you, and the session's log says it did. Forms that send
you to a web page aren't offered.

**A model's time.** A server can ask for a model to answer something, which spends your
budget on text it chose. You see the whole prompt and approve each one. The request
has nothing of the session in it and no tools, and the answer goes to the server. It
never joins the conversation. It takes its place in line with other model requests,
at most 4,096 tokens, and it's logged as a model call with its usage.

**Folders.** A server can ask for the session's folders, and that's all it hears of.

Waiting for you doesn't count against a request's time limit.

## What needs approval

A server is someone else's code, and `.mcp.json` is a file in a repository you may
have just cloned. Opening a session runs nothing.

| What | Approval |
|---|---|
| Starting a server | Every time, showing the exact command or URL |
| Network for a stdio server | Asked for in the start, with a reason |
| Calling a tool | Every call, showing the arguments |
| Reading or following a resource, getting a prompt, completion | Each use |
| A server's question, or a model's time | Each one |

Using a server offers **always allow**, until the session next stops. If a server
changes a tool's definition, that tool is asked about again. Hints a server gives
about its tools, such as calling one read-only, change nothing here: they're the
server's word about itself.

A call that was interrupted, or that got no answer, is reported as having an unknown
outcome, and the model is told to check before running it again. omni doesn't send a
tool call again by itself, even where the protocol says a client should, because it
may have run.

## What a server can reach

A **stdio server** runs in the session's sandbox, under the same rules as a command.
It can read the session's folders and the system, write the read-write folders, and
reach no network unless that was approved. The paths the sandbox always keeps shut
stay shut. It stops when the session does.

An **HTTP server** is reached by omni itself, outside the sandbox, so connecting is
approved as network access to that URL. Anything the model sends it leaves this
machine. Redirects aren't followed, nothing goes to any other origin even if the server
says to, and a URL has to be `https` unless the server is on this machine.

Whatever a server sends is checked before it's read, so a malformed message costs that
server its request and nothing else.

Sessions can't change `.mcp.json`: it's one of the files the sandbox locks in every
read-write folder.

## Credentials

A server gets no credentials from omni:

- Its environment holds only ordinary settings, such as `PATH` and the language,
  plus whatever `env` in the file sets. Nothing else in omni's environment reaches it.
- A placeholder in the file, such as `${GITHUB_TOKEN}`, isn't filled in, and a server
  that needs one can't be used. `${VAR:-default}` takes its default.
- A setting that looks like a credential, such as an `Authorization` header or a
  `GITHUB_TOKEN` variable, makes a server unusable, even written out in the file.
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
  whole of them goes to a file the session can read.
- A task doesn't survive a restart of omni.
