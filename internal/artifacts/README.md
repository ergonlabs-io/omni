Project artifacts
=================

`ProjectStore` extends this package's existing attachment store with versioned
project knowledge. Its files live at
`<omni home>/projects/<project ID>/artifacts/<SHA256 of key>.json`. Neither project
names nor workspace paths determine storage. `Put` compares the complete record's
revision, and `Append` retries conflicts. A file lock orders independent writers;
fsync and rename publish the entire history atomically. Invalidation and archive
also advance the revision. Archive stops automatic serving and preserves history.

Contract answers are keyed by producer session ID and the ask's existing `topic`.
An answer inherits that topic from its matched `reply_to`; a different topic is
refused. Questions without topics retain ordinary inbox delivery. There is no
automatic expiry: `notify` invalidates all copies of that topic in the sending and
receiving projects, and `force_fresh: true` on an ask bypasses saved answers.

A cache hit runs the current asker's policy and the producer's current answer
policy, plus outbound scope, secret and size checks. Remote inbound policy runs
before any artifact lookup. Approval or budget requirements go to the live session.
The producer receives no pending ask on a hit, so it makes no model call and adds
no usage or spending ledger entry. The answer carries an `artifact` receipt with
its reference, version, age in milliseconds and original provenance. Receipts are
kept with the original request so delivery retries remain stable across restarts.

Sending an answer returns `stored_artifact` in the tool result. A later `share`
names that receipt's `artifact://<key hash>/<version>` in `refs`; the daemon attaches
the exact version in `metadata.artifacts`. The receiver imports successive versions
into its own project's history, rewrites delivered references to those local
versions, and retains the source reference while marking the
authenticated sending peer. Provenance includes producer session, source message
and taint. Forwarding never clears taint, and every remote import is tainted.

The additions to message metadata are `force_fresh`, `artifact` and `artifacts`;
`topic` already existed. Peers must support these fields to exchange artifact
receipts, version payloads or force-fresh asks (remote parsing is intentionally
strict). Ordinary messages still omit the new optional fields.
