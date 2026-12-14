---
title: Native sessions
summary: Run omni's own agent on your API key, answer what it asks, and undo
  what it changed.
last_updated: 2026-12-10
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

## Pictures

A model that can see pictures is shown a copy of each one: a picture you attach, one it
reads from your folder, a page omni draws and a screenshot from omni's browser. Your file
is never changed.

- The copy is scaled down so that its longer side is at most 1568 pixels, and never made
  larger. A model is charged by the pixel, and providers scale large pictures down anyway.
  `native.image_long_edge` in [omni.conf](../../reference/config-schema/) changes it.
- The copy carries none of the file's metadata. When it reads a picture from your folder,
  the model is also told the date taken, camera and place the file records, as text.
- omni reads JPEG, PNG, GIF, WebP and BMP, and on a Mac also HEIC, AVIF, TIFF, ICO, PSD,
  JPEG 2000 and JPEG XL, which macOS converts on your computer. Of an animated GIF the
  model sees the first frame.
- A picture that can't be read is never sent as it is. The model is told what the file
  says of itself instead.

## Change a session's model

The model menu in the desktop app's composer, or the model option in an
[ACP editor](../editors-acp/), switches an open session to another model. Clients use
the daemon's `session.setModel` call, and `session.models` for the list.

- It applies from the session's next turn. A turn in progress finishes on the model it
  started with.
- The menu offers the models of the backend sessions run on now, in the same API style
  as the session's history. omni doesn't translate a history between Anthropic's and
  OpenAI's formats, so a model of the other style needs a new session.
- The new model starts its own prompt cache, so the next turn costs more than usual. Its
  thinking or reasoning from the old model isn't passed on, as only that model reads it.
- Reasoning effort follows the new model's settings under `[models]` in omni.conf.
- Your organization's model allow-list applies, and a dollar cap needs a model omni
  has a price for.
- The switch is a line in the session's history. A fork taken after it runs on the
  new model, and a fork from before it on the old one.
- Claude Code and Codex sessions choose their own model. Change it in their own
  interface.

## Follow it, answer it, stop it

| Command | Does |
|---|---|
| `omni session` | Lists sessions with their names and addresses |
| `omni chat <session>` | Talks to one again |
| `omni attach <session>` | Follows one without typing into it |
| `omni approve` | Lists what sessions are waiting on, and answers it |
| `omni stop <session>` | Stops what it is doing, without asking its model |
| `omni revert <session>` | Puts back the files its latest turn changed: see [Undo and the Trash](../undo/) |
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
