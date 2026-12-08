---
title: Native sessions
summary: Run omni's own agent on your API key, answer what it asks, and undo
  what it changed.
last_updated: 2026-12-07
related:
  - ../../configuration/credentials/
  - ../../configuration/permissions/
  - ../messaging/
---

# Native sessions

A native session is omni's own agent. The daemon runs it, calls the model with your API
key, and runs its commands in omni's sandbox. It keeps going when you close the terminal.

On Linux its commands run under [bubblewrap](https://github.com/containers/bubblewrap)
(`bwrap`): install it from your distribution first. macOS needs nothing extra.

## Add a key

Make an API key in the Anthropic or OpenAI console and give it a spending limit there. A
Claude or ChatGPT subscription sign-in isn't taken. Then, in your project's folder:

```sh
omni key add anthropic
```

or `omni key add openai`. omni asks for the key without showing it, keeps it in your OS
keychain, and asks which projects it covers. It also offers a daily spend cap. Details are
in [Your own API key](../../configuration/credentials/#your-own-api-key-for-native-sessions).

## Pick a model

```sh
omni models refresh
```

```sh
omni models
```

```sh
omni models set <model>
```

`refresh` asks the provider which models your key has. `set` makes one the default.

## Start a session

```sh
omni chat --new
```

Type a line and press Enter. Add `--model <model>` to use another model for this session,
or `--attach <file>` to give it a file. Ctrl-C leaves, and the session carries on.

If something is missing, `omni status` says whether a session would run, and why not.

## Follow it, answer it, stop it

| Command | Does |
|---|---|
| `omni session` | Lists sessions with their names and addresses |
| `omni chat <session>` | Talks to one again |
| `omni attach <session>` | Follows one without typing into it |
| `omni approve` | Lists what sessions are waiting on, and answers it |
| `omni stop <session>` | Stops what it is doing, without asking its model |
| `omni revert <session>` | Puts back the files its latest turn changed |
| `omni todo <session>` | The steps its model planned |
| `omni tasks` | Background commands and child sessions |

A session asks before it leaves its sandbox, and after it has read something untrusted it
asks before it acts. What it may do, and your own rules, are in
[Permissions](../../configuration/permissions/).

## In the desktop app or an editor

The [desktop app](../desktop-app/) starts, follows and approves the same sessions. Editors
that speak ACP can too: see [Editors with ACP](../editors-acp/).

## What it costs

`omni report` shows each session's cost, and `[budget]` caps it: see
[Receipts and limits](../../reference/receipts/).
