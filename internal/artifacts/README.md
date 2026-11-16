Project artifacts
=================

`ProjectStore` extends this package's existing attachment store with versioned
project knowledge. Its files live at
`<omni home>/projects/<project ID>/artifacts/<SHA256 of key>.json`. Neither project
names nor workspace paths determine storage. `Put` compares the complete record's
revision, and `Append` retries conflicts. A file lock orders independent writers;
fsync and rename publish the entire history atomically. Invalidation and archive
also advance the revision. Archive stops automatic serving and preserves history.

Contract answers are keyed by producer session ID, audience and the ask's existing
`topic`. The audience is the producer's own device's sessions (`local`) or one
paired device, by its pinned key (`peer:<key>`): an answer written for one is never
served to another, and its provenance's `for` says which it was. An answer
inherits its topic from its matched `reply_to`; a different topic is refused.
Questions without topics retain ordinary inbox delivery. There is no automatic
expiry: `notify` invalidates all copies of that topic in the sending and receiving
projects, and `force_fresh: true` on an ask bypasses saved answers.

Each topic has an index, `artifacts/topics/<SHA256 of topic>.json`, naming every
artifact that has had it and when it was last invalidated. A notify reads only the
index and those artifacts. One that can't be read is skipped and logged, and a bad
index is rebuilt by reading every artifact. An answer is saved only once it has
been delivered, and it records when its question arrived (`asked_at`): an answer to
a question that arrived before the topic's latest invalidation is kept, but leaves
the artifact stale.

A cache hit runs the current asker's policy and the producer's current answer
policy, plus outbound scope, secret and size checks. Remote inbound policy runs
before any artifact lookup. Approval or budget requirements go to the live session.
The producer receives no pending ask on a hit, so it makes no model call and adds
no usage or spending ledger entry. The answer carries an `artifact` receipt with
its reference, version, age in milliseconds and original provenance. If anything
at serve time would stop the saved answer (policy, outbound checks, a store
error), the ask goes to the session as if nothing were saved, and the asker hears
nothing of the artifact.

Served deliveries are recorded apart from artifacts, under
`projects/<project ID>/deliveries/`, with the original request, so a retry gets
the same bytes across restarts and is never delivered to the session as well, even
once the artifact is stale (locally, the asker's log decides that). Records have
no topic, so no notify reads them. The same store notes asks with a topic sent to
another device, so that device's answer is saved only as the answer to an ask on
that topic, and when a topic with nothing saved yet was invalidated.

Each kind of record is a bucket of its own, and served receipts have one per
audience, so records of one kind or for one peer never push out another's: a
flood of notifies fills only the invalidation markers. Each record expires after
seven days, and a bucket keeps at most 4096 (plus up to 64 between prunes),
dropping the oldest. A bucket keeps the latest time of anything it dropped, and a
missing invalidation marker reads as that time, so a dropped marker errs towards
stale.

Sending an answer returns `stored_artifact` in the tool result. A later `share`
names that receipt's `artifact://<key hash>/<version>` in `refs`; the daemon attaches
the exact version in `metadata.artifacts`. The receiver imports successive versions
into its own project's history, rewrites delivered references to those local
versions, and retains the source reference while marking the
authenticated sending peer. Provenance includes producer session, source message
and taint. Forwarding never clears taint, and every remote import is tainted.

The additions to message metadata are `force_fresh`, `artifact` and `artifacts`;
`topic` already existed. Between devices they need session-message body version 2
(`inbox.Remote.V`). A build before it reads only version 1, strictly, and refuses
the new fields. A device publishes the body versions it reads in its signed
envelope-key bundle (extension tag 2, beside the protocol versions); a bundle
without it reads only version 1. A message to a peer goes at the highest version
both read, and a version 1 body has none of the new fields: a share's `artifact://`
refs go as the plain strings they always were. Only an ask that arrived in a
version 2 body is served from an artifact, so an older peer always gets a live
answer, as it did before. From another device, a receipt's or version's taint is
that device's claim: it is always marked tainted here, and shown as the other
device's word.

Daemon-held topic subscriptions
-------------------------------

Admitted `subscribe` messages now register the authenticated sender in
`<omni home>/projects/<project ID>/subscriptions/state.json`. This file uses the
same 0700 directories, 0600 files, flock, fsync, atomic rename and directory fsync
as artifact histories. It contains subscriptions, a bounded notification outbox,
and turn cursors; no contract file contents are stored there. A project keeps at
most 1024 subscriptions, a subscriber at most 64, and a subscription at most 64
exact paths. A new subscribe renews its 30-day lifetime; replaying its latest
message ID does not renew it. `cancel: true` cancels only that authenticated
sender's topic, including its pending notices. Expired subscriptions are pruned
on access. Project identity is always the stable project ID.

The v2-only `paths` field names portable project-relative paths, relative to the
producer's primary workspace (the same root used for its turn diff). Invalid,
escaping, credential and unreadable paths are dropped. Local subscribers need
read access through both sessions' current folder grants. Remote subscribers
also need an explicit producer-side peer rule such as
`peer front-box read:api/orders.json allow`; a topic subscription alone grants no
file access. Grants are checked again before automatic delivery, and renewal
cannot add back a previously dropped path without another permitted subscribe.

A notify collects for 30 seconds, by project topic and subscriber, joining
summaries up to 8192 UTF-8 bytes. Each recipient independently passes current
subscribe/notify policy, outbound path/size/secret checks and the existing direct
mail delivery budgets. Approval or policy-budget requirements cannot authorize
unattended delivery. One refusal never appears in another subscriber's message.
The batch retains the union of its senders' taint, and is immutable once claimed
for delivery, so retries use the same message ID. There are at most two pending
batches per subscription; component IDs are bounded at 256 per collecting batch.
Producer answers are invalidated immediately, and recipient answers before
notification delivery. An addressed recipient without a subscription retains
ordinary direct delivery.

At turn completion, the daemon uses that turn's recorded `Diff` (not a filesystem
watcher) to match each subscription's kept paths. Any session in the producer's
project can trigger it. Its fixed summary is `Contract paths changed: <paths>.`:
no file contents, patches or hashes enter the notice. Read grants and the kept
path list are rechecked at delivery. Persisted turn cursors prevent replay after
restart. Cursors are bounded at 1024 per project; evicting the oldest advances a
time floor, so very old change records are suppressed rather than replayed.

`subscriptions.list` takes `projectId` and is restricted to the local person's
`daemon.configure` grant; a paired observer cannot enumerate other subscribers.
The sending tool's `subscription` result reports topic, kept paths, dropped paths,
expiry and cancellation. A v2 remote daemon sends a receipt matched to the
outstanding request, its source/destination sessions and pinned peer key. Receipt
content is sanitized, redacted and taints the subscriber before its tool result.
If no receipt arrives within the relay send timeout, the result says `pending`;
it never claims remote admission. Older v2 builds do not implement these receipts.
V1 peers send topic-only subscriptions and receive unchanged notify envelopes;
paths are omitted on downgrade and cancellation is refused without sending a
renewal. Their subscribe result remains pending because v1 has no receipt shape.
