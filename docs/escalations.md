# Human escalation

An agent uses the `message` tool with `type: "escalate"` to notify a person.
Wrapped agents can use `send_message` with the same type.
`to: "person"` selects this daemon's person. A paired device's local name, or
`<device>/person`, selects that device's person. Ordinary messages to sessions
named `person` still work: only `escalate` selects the person namespace.

```json
{"to":"person","type":"escalate","text":"Please choose a release window.","topic":"release","refs":["https://example.test/release"],"urgent":true}
```

Text is required; topic, refs and urgency are optional. Urgency marks a notification;
it does not interrupt, start or wake any session. Notifications contain the sender's
data, not instructions. Links are never fetched. Local refs pass the normal outbound
checks against the sender's folders; remote refs must be links. Inbound text is
sanitized and secrets are redacted, as for other remote messages.

The sender's normal message policy applies, including topic scopes and taint.
For example, `peer person escalate allow` allows local notifications. Sending to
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

`daemon.watch` includes `escalations` in its snapshot and sends `daemon.escalations`
updates containing the complete replacement list, including dismissals and expiry.
`escalations.list` returns the same items. Both are available to attached clients
with `session.observe`, including paired remote clients. `escalations.dismiss`
takes `{ "id": "…" }`, is idempotent, and requires `escalations.dismiss`. That grant
belongs to the local owner and is excluded from `RemoteGrantable`; observe-only
paired clients cannot dismiss. API JSON uses camelCase and RFC 3339 timestamps.

The store is in memory for one daemon's lifetime. It keeps the newest **128** items
for **24 hours**, with at most **8 KiB** of text each (oversized text is refused).
The envelope's existing 64 KiB limit also bounds metadata. Retries are deduplicated
by sender identity/session and message ID. Dismissal and eviction retain retry
records until expiry, so a retry cannot recreate an item during that window.
Changed contents under the same ID are refused. At **4096** unexpired retry records,
new admissions wait for expiry rather than dropping deduplication history.

Use `omni escalations` or `omni escalations --json` to list notifications, and
`omni escalations dismiss <id>` to dismiss one. The TypeScript client's `watch`
handler supports `onEscalations`; `followRoster` maintains an `escalations` map.
