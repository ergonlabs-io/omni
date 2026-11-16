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

Only a notify goes to a channel, it needs a topic, and it can't be urgent. Each
subscriber of that topic in that channel gets its own copy, checked on its own,
as every topic notify's subscribers are:

- the sender's rules must allow `notify:<topic>` to that subscriber outright (an
  `ask` or a budget refuses that subscriber; nobody is asked);
- the subscription must still be allowed by the rules it was admitted under;
- the outbound checks (size, refs, secrets) run for that subscriber;
- a subscriber on a paired device must read message body version 5.

A refusal for one subscriber never stops the others. The tool result names every
subscriber, queued or refused with the reason:

```json
{"channel":{"channel":"web","topic":"orders","queued":["phone/shop/mobile","ses_…"],"refused":[{"to":"ses_…","reason":"subscription grant no longer allows this topic"}]}}
```

Queued is admission to the daemon's notification outbox. Notifies are coalesced
per subscriber and sender for 30 seconds, and every check runs again when one is
delivered. A paired device's own policy (`peer <device> notify:<topic> allow`)
decides whether it is let in there, and the sender doesn't hear either way.

Topics are the channel's own. A subscription to `orders` in `web` matches only
notifies to `#web` on `orders`; one to `orders` in no channel matches only
notifies in no channel. Policy rules still name the topic alone (`notify:orders`).

A session on another device can't post to this daemon's channel: it sends to
`#name` on its own daemon, which is that project's channel there.

## Bounds

- 64 members per channel (a member is a subscriber: a local session, or a session
  name on one paired device);
- 64 channels per project;
- one paired device, whatever session names it gives, may have members in at most
  16 channels of a project and 8 members in one channel, so it can't fill either
  bound alone;
- and every subscription bound: 64 per subscriber, 64 per paired device and 1024
  per project.

A member already in a channel can always take another topic there. A join past a
bound is refused, and the subscriber is told; from a paired device it is refused
as `too_many`, which is not retried.

## Versions

`channel` is new in message body version 5. A subscribe with a channel to a
device that reads only version 4 or older is refused before it goes, saying that
device needs an update. A subscriber on such a device (one that downgraded) is
refused in the channel result, with the same reason, and gets nothing.

## Listing

`channels.list {projectId}` lists a project's channels, each member and its
topics. Membership is kept with the project's subscriptions, so it survives a
restart. Like `subscriptions.list`, it needs the configure grant: paired clients
with only `session.observe` can't enumerate members.
