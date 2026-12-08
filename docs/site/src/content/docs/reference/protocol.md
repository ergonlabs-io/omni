---
title: Client protocol
summary: How a client talks to the omni daemon, and what version 1 promises.
last_updated: 2026-12-07
related:
  - ../cli/
---

# Client protocol

The CLI, the desktop app and `omni acp` all talk to the daemon the same way:
JSON-RPC 2.0 over a WebSocket on the daemon's Unix socket. The full schema is
`internal/daemon/api/schema.json`, and `clients/ts` is a typed client generated
from it.

## Connecting

The first call is `daemon.hello`. `protocol` is required: it is the major version
the client speaks.

```json
{"jsonrpc":"2.0","id":1,"method":"daemon.hello",
 "params":{"protocol":1,"client":{"name":"my-app","version":"1.0.0"}}}
```

The answer says the range of versions the daemon serves (`protocols`), the
features it serves (`capabilities`) and what this client may do (`grants`).
`daemon.version` works before hello, so a client can check the range first.

A daemon serves the current major and the one before it, once there is one. A
client outside the range gets `version_mismatch`. Its message names the side to
update, and `error.data.update` says the same for a program: `client` or
`daemon`.

## What a daemon serves

`capabilities` lists features such as `browser`, `documents`, `schedules` and
`memory`. A client hides what isn't listed. `daemon.methods` lists every method
this daemon serves, whether this client's grants allow it, and whether it is
`stable` or `experimental`.

## Errors

`error.data.code` is what a client acts on, such as `not_found`,
`session_busy`, `log_damaged`, `newer_format` (a session a newer omni wrote)
or `version_mismatch`. `unavailable` is something this daemon wasn't started
to do, such as a method of a capability `daemon.hello` didn't list.
`error.message` is written
for a person and may change between releases. Some codes carry more in
`error.data`: `session_busy` has a `reasonCode` (`lease_held` when another
process is writing the session).

Browser steps and `browser.signIns` answer with `chrome_not_installed` when
they need omni's own Chrome for Testing and it isn't installed. A client can
offer to run `omni setup chrome` and show `error.message` as the daemon's
sentence. Other browser refusals use `browser_refused`.

## What version 1 promises

Within protocol 1:

- No method, notification or field is removed or renamed.
- No field a client sends becomes required.
- New methods, fields, item kinds, enum values and error codes can appear. A
  client skips what it doesn't know.

Method names are a singular namespace and lowerCamel words, dotted:
`session.grantFolder`, `project.config.get`.

Methods marked experimental are outside this promise: they can change or go in a
minor release. In 1.0 these are the methods for paired devices (`peer.*`,
`remote.connect`), sharing with named clients (`client.*`, `session.sharing`),
recorded skills (`skill.*`) and channels (`channel.list`, `subscription.list`).
