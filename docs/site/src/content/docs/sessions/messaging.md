---
title: Sessions working together
summary: Let local sessions message and ask each other, start child sessions,
  and bring approvals to you.
last_updated: 2026-12-07
related:
  - ../native-sessions/
  - ../../configuration/permissions/
---

# Sessions working together

Sessions on your computer can send each other messages and questions. Native sessions can,
and so can Claude Code and Codex with the bridge, which is on by default.

## Find and name sessions

```sh
omni session
```

Each session has a name and an address such as `shop-api/backend`. Give one a name you can
say:

```sh
omni session rename <session> backend
```

## Allow them to talk

A session can always reach its parent and its children. **Any other pair is refused until
you add a rule** to `~/.omni/policy`. This one asks you about each message between your
sessions:

```
peer *   *   ask
```

To allow chat and questions between sessions without being asked each time:

```
peer *   chat     allow
peer *   ask      allow
peer *   answer   allow
```

`peer *` also covers parents and children, and your rule beats the default, so the first
example asks about those too. The rule is on the sender's side, so answers need allowing too. Rules are read when a
session's run starts. Their full form is in [Rules](../../configuration/permissions/#rules).

## Send and ask

Tell a session what you want in words, for example "ask the backend session which port the
API listens on". The agent uses its message tool. Claude Code and Codex get these through
the bridge: `list_peers`, `send_message`, `ask`, `read_inbox`.

A session that is busy reads messages when its turn ends. You can see what is waiting:

```sh
omni inbox
```

A message from another session carries no permission with it. One from a session that has
read untrusted content taints the session that reads it.

You can ask a native session something yourself and get only the answer:

```sh
omni ask backend "which port does the API listen on?"
```

## Child sessions

A session can start a child to do part of its work. A native session does this with its
`spawn` tool, and Claude Code or Codex with `spawn_session` and `session_result`. The child
runs in the parent's folders, within the parent's limits. A background child shows in
`omni tasks`, and `omni attach <task>` follows it.

## Approvals reach you

Anything a session or its child needs a yes for waits in one list:

```sh
omni approve
```

A session can also send you a notification. `omni escalation` lists them.

Messaging between computers isn't part of this release.
