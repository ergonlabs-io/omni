# Project channels

A project channel lets more than two agents share notifications: a frontend, a
backend and a mobile session on one product, on this device or on paired ones.
A channel is a name in a project, held by the daemon of that project. It is built
on topic subscriptions: a member of a channel is a session holding at least one
subscription in it, and a channel notify is a topic notify fanned out to the
channel's subscribers of that topic.

## Joining and leaving

A session joins by subscribing to any session in the project, with `channel` set:

```json
{"to":"laptop/shop-api/backend","type":"subscribe","channel":"web","topic":"orders"}
```

The subscribe is checked exactly as one without a channel (the subscriber's rules
to send it, the producer's rules to take it, `paths` too). A member leaves a
topic by sending the same subscribe with `cancel: true`; like any subscription, it
also expires after 30 days unless renewed. A member holding no subscription in a
channel is no longer in it.

Channel names are 1 to 64 lowercase letters, digits, `.`, `_` and `-`, starting
with a letter or digit. A session name can no longer start with `#`.

## Sending to a channel

A session sends a notify to `#name`, which is that channel in its own project:

```json
{"to":"#web","type":"notify","topic":"orders","text":"orders v2 is live"}
```

Only a notify goes to a channel, it needs a topic, and it can't be urgent.
`channel` on a notify is refused unless `to` is `#name`: a notify to a session
has no channel. Each subscriber of that topic in that channel (other than the
sender) gets its own copy, checked on its own, as every topic notify's
subscribers are:

- the sender's rules must allow `notify:<topic>` to that subscriber outright (an
  `ask` or a budget refuses that subscriber; nobody is asked);
- the subscription must still be allowed by the rules it was admitted under;
- the outbound checks (size, refs, secrets) run for that subscriber;
- a subscriber on a paired device must read message body version 5.

A refusal for one subscriber never stops the others. The tool result names only
the subscribers the sender's own rules let it notify, and only in this device's
words: a session here by its ID, a session on a paired device as `session N on
<device>`, where `<device>` is the name this device's person gave it and N counts
within this result. A paired device's own project and session names never reach
the sender. Those refused after that are listed with one reason, `refused by the
recipient's rules or state`; the details are in the daemon's log. Subscribers the
sender's rules don't allow (deny, ask or a budget), or can't reach, are only a
count, `unnamed`:

```json
{"channel":{"channel":"web","topic":"orders","queued":["session 1 on phone","ses_…"],"refused":[{"to":"ses_…","reason":"refused by the recipient's rules or state"}],"unnamed":1}}
```

With nobody the sender may notify, the answer is the same whether the channel or
topic has no subscriber at all or only ones it may not notify.

Queued is admission to the daemon's notification outbox. Notifies are coalesced
per subscriber and sender for 30 seconds, and every check runs again when one is
delivered. A paired device's own policy (`peer <device> notify:<topic> allow`)
decides whether it is let in there, and the sender doesn't hear either way.

Topics are the channel's own. A subscription to `orders` in `web` matches only
notifies to `#web` on `orders`; one to `orders` in no channel matches only
notifies in no channel. Policy rules still name the topic alone (`notify:orders`).
Stored answers are the exception: a notify on `orders` in any channel makes the
sender's stored answers on `orders` stale, as an answer is its producer's word on
a topic, not a channel's. That only ever errs towards asking again.

A notify from a paired device keeps its `channel` only if the session it reaches
joined that channel, on that topic, on that device (renewed within 7 days);
otherwise the label is taken off and it arrives as a plain notify.

A session on another device can't post to this daemon's channel: it sends to
`#name` on its own daemon, which is that project's channel there.

## Bounds

- 64 members per channel (a member is a subscriber: a local session, or a session
  name on one paired device);
- 64 channels per project;
- one paired device, whatever session names it gives, may have members in at most
  16 channels of a project and 8 members in one channel, so it can't fill either
  bound alone;
- all paired devices together, however many keys they have or had, may hold at
  most 32 channels with no member on this device, and 32 members of one channel:
  the rest stay for this device's sessions;
- and every subscription bound: 64 per subscriber, 64 per paired device and 1024
  per project.

A member already in a channel can always take another topic there. A join past
any bound is refused for good, and the subscriber is told. A local join is refused
before it counts as mail between the two sessions. One from a paired device is
refused as `too_many`, which is not retried, and a version 5 subscriber gets a
receipt saying so: its tool result has `"refused":"too_many"`.

## Versions

`channel` is new in message body version 5. A subscribe with a channel to a
device that reads only version 4 or older is refused before it goes, saying that
device needs an update. A subscriber on such a device (one that downgraded) is
refused in the channel result and gets nothing; the daemon's log says why. A
refused subscription receipt is version 5 too.

The subscription store is schema 2 while it holds a channel subscription, and 1
otherwise. A daemon from before channels reads only schema 1, so it refuses the
store, and every subscription with it, rather than read channel members as plain
subscribers and drop their channels on its next write.

## Listing

`channels.list {projectId}` lists a project's channels, each member and its
topics. Membership is kept with the project's subscriptions, so it survives a
restart. Like `subscriptions.list`, it needs the configure grant: paired clients
with only `session.observe` can't enumerate members.
