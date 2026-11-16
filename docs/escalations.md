# Human escalation

An agent uses the `message` tool with `type: "escalate"` to notify a person.
Wrapped agents can use `send_message` with the same type.
`to: "person"` selects this daemon's person. A paired device's local name, or
`<device>/person`, selects that device's person. Ordinary messages to sessions
named `person` still work: only `escalate` selects the person namespace.

```json
{"to":"person","type":"escalate","text":"Please choose a release window.","topic":"release","refs":["https://example.test/release"],"urgent":true}
```

Text is required; topic, refs and urgency are optional. Text is at most 8 KiB, the
topic at most 256 bytes, and refs at most 16, each 1 to 1024 bytes. An escalation
takes no `reply_to`, `status` or artifact: those are refused, not dropped. Urgency marks a notification;
it does not interrupt, start or wake any session. Notifications contain the sender's
data, not instructions. Links are never fetched. Local refs pass the normal outbound
checks against the sender's folders; remote refs must be links. Inbound text is
sanitized and secrets are redacted, as for other remote messages.

The sender's normal message policy applies, including topic scopes and taint.
For example, `peer person escalate allow` allows local notifications. Only a rule
that names `escalate` (or `escalate:<topic>`) can allow or ask for an escalation:
a catch-all such as `peer person * allow` or `peer * * allow` does not, so rules
written before escalations existed don't start allowing them. A deny of any scope
still applies. `person`, like `parent` and `child`, is reserved: no session or paired
device can be given that name. A session already named `person` keeps its name and
its ordinary mail; `escalate` never reaches it. A pairing already named `person`
keeps working for other mail, but escalations to or from it are refused until it is
renamed (`omni peers rename`), because no rule could tell it from this device's person. Sending to
`phone` needs `peer phone escalate allow`. Receiving from a paired device named
`laptop` needs `peer laptop escalate allow` in the recipient daemon's owner policy
(or an organization rule). No target session, repo or project supplies inbound
permission. Remote traffic is denied unless explicitly allowed; policy decisions
that ask or require uncounted budgets are refused, as for other inbound mail.
Urgency here is data and does not require the separate session-interruption grant.

Remote delivery requires session-message body version 4, advertised in the signed
pairing bundle. An older peer receives nothing, and the tool result explains that
it needs an update. A local success reports delivery. A remote success reports
**queued**, with admission unconfirmed: relay acceptance does not acknowledge the
recipient's policy decision. Receiving daemons log refusals without message text.
There is no admission receipt or person-read receipt.

Each notification has `tainted`: true when the sending session had taken in
untrusted content, and always true for a paired device's escalation, as for other
remote mail. Its words may then be someone else's; `omni escalations` marks it.

`daemon.watch` includes `escalations` in its snapshot and sends `daemon.escalations`
changes, as `daemon.session` does for sessions: `added` items, and the IDs in
`removed` of items gone by dismissal, eviction or expiry. A watcher that falls
behind gets `daemon.resync` and watches again for a new snapshot.
`escalations.list` returns the current items. Both are available to attached
clients with `session.observe`, including paired remote clients.

**Who sees what.** A client with `session.observe` sees every escalation this
daemon holds, whoever sent it: local sessions' text, topics and refs (which can be
paths on this device), and every paired device's escalations, including text one
paired device sent that another paired client can then read. Grant
`session.observe` to a paired device only if its person may see all of that. `escalations.dismiss`
takes `{ "id": "…" }`, is idempotent, and requires `escalations.dismiss`. That grant
belongs to the local owner and is excluded from `RemoteGrantable`; observe-only
paired clients cannot dismiss. API JSON uses camelCase and RFC 3339 timestamps.

The store is in memory for one daemon's lifetime. Items last **24 hours**. A sender
is one local session, or one paired device by its pinned key (whatever sessions it
names). Each sender may hold **16** undismissed items and **256** retry records;
past either it is refused until the person dismisses items or records expire, so
one looping agent or one paired device can't push out others' notifications or
block everyone's. A local sender is told to wait rather than send again; a paired
device's escalation is refused for good (`too_many`), so its relay doesn't retry it.
The whole store holds **128** items; when it is full, the sender holding the most
gives up its oldest item. It holds **4096** retry records; when that is full, the
sender with the most forgets its oldest record of an item no longer shown, so only
that sender's retry of that message could come back.
Retries are deduplicated by sender identity/session and message ID. Dismissal and
eviction retain retry records until expiry, so a retry cannot recreate an item
during that window. Changed contents under the same ID are refused.

Use `omni escalations` or `omni escalations --json` to list notifications, and
`omni escalations dismiss <id>` to dismiss one. The TypeScript client's `watch`
handler supports `onEscalations`; `followRoster` maintains an `escalations` map.
