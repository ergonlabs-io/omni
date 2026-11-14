---
title: Self-hosted relay
summary: Run omni-relay, the server your devices send each other sealed messages
  through; what it can and can't see, its settings and limits, and running it in a
  container.
last_updated: 2026-11-07
related:
  - ../configuration/configuration-file/
  - ../reference/cli/
---

# Self-hosted relay

Your devices can send each other messages even when neither can reach the other,
such as a laptop behind home Wi-Fi and a desktop at work. They do it through a
relay. `omni-relay` is a small server you can run yourself. Each device connects out
to it, so no device has to open a port.

:::note[What the relay can see]
Every message is sealed to the device it's for before it leaves the sender. The relay
can't open it. It sees which device a message is for, its size, when it expires, and
the address each device connects from. It never sees what a message says. Its log
holds ids and sizes only.
:::

`omni-relay` is a separate program from `omni`. It holds no agent, terminal, proxy or
tool code, and it never runs commands.

## Run it

You need a host name, a TLS certificate for it, and a directory for messages waiting
to be picked up.

```sh
make relay   # builds bin/omni-relay
bin/omni-relay \
  -origin wss://relay.example.com \
  -listen :8443 \
  -tls-cert /etc/omni-relay/fullchain.pem \
  -tls-key /etc/omni-relay/privkey.pem \
  -data-dir /var/lib/omni-relay
```

- **`-origin`** is the URL devices use to reach the relay, exactly as they'll dial
  it. Each device signs it when it connects, so a sign-in made for one relay is no
  good at another. If you change it, devices must use the new URL.
- **TLS is required.** The relay serves only `wss://`. The one exception is
  `-insecure-ws`, which serves plain `ws://` on a loopback address only. Use it to
  test, or behind a TLS proxy on the same machine. In that case, set `-origin` to
  the proxy's `wss://` URL.
- **`-data-dir`** is created `0700`, and the files in it `0600`. The relay won't
  start with a data directory that other users can read.

`GET /healthz` answers `ok` for a load balancer. Devices connect at `/v1/relay`.

## Connect your devices

Each device's daemon connects to the relays listed in its `omni.conf`:

```toml
[relay]
urls = ["wss://relay.example.com"]
```

Restart the daemon after changing the list (`omni serve` picks it up when it
starts). The URL must be the relay's `-origin`. omni writes a URL with the scheme
and host in lower case and without `:443`, so give the relay its `-origin` that way
too. The device signs it each
time it connects, so a URL that only reaches the relay some other way is refused.
See [Relays](../configuration-file/#relays) for the rules on URLs.

Once it's connected, the daemon:

- **signs in with the device's key**, the same key `omni device` shows. Nothing else
  identifies it, and there is no password to set.
- **stays connected.** It pings every 30 seconds. If the connection drops or a try
  fails, it tries again after a wait that doubles from 1 second up to 5 minutes, at
  a random point in the second half of each wait, so that devices a relay drops at
  once don't all come back at once.
- **receives on every relay listed.** A message is opened and checked, stored in
  the device's inbox, and only then acknowledged. Until the relay has the
  acknowledgement, it sends the message again on the next connection. A message that
  comes twice, from a retry or from two relays, is stored once, and so is one that
  comes again after it was read and removed.
- **reconnects to have a message sent again.** A relay sends a message again only on
  a new connection. When the inbox can't be written, the daemon hangs up after 10
  seconds and connects again, after the same growing wait as above. When the inbox is
  full, it waits, and connects again as soon as a message has been read and removed,
  and every 5 minutes. Neither of those counts as a failure.
- **keeps a message whose send time is out of range**, rather than drop it, in case
  it's this device's clock that is wrong. It's from a paired device and signed, so the
  daemon keeps it as it came, acknowledges it so other messages keep coming, and tries
  it again every 5 minutes. It keeps up to 64 like that; more wait at the relay.
  Status says so, and once the clock is right the messages arrive.
- **sends on the first relay that is connected**, in the order listed. If that
  relay is down, doesn't answer within 15 seconds, or refuses for a reason of its
  own (queue full, rate limited, over its size limit, or its policy), the next one is
  tried. The send fails only when every relay has refused it for good, or at once
  when the message itself is malformed or has expired. A retry sends the same sealed
  message, so it is still delivered once.
- **drops what it can't trust**, and acknowledges it so the relay stops sending it:
  a message from a device you haven't paired, one sealed to a key this device no
  longer has, a replay, or one that doesn't open or verify. The daemon counts each by
  reason. It logs the first of each reason, with its relay id and size, and then at
  most once a minute how many more there were: never what a message says or who it
  claims to be from.

Pairing your devices is what tells each one whose messages to take. Until a device
is paired, the daemon connects and drops what arrives.

`omni status --json` shows each relay under `relays`:

| `state` | Means |
|---|---|
| `connected` | Signed in and connected. |
| `connecting` | Dialing now. |
| `backing_off` | A try failed or the connection ended. `nextTry` says when it tries again and `reason` why it stopped. |
| `failing` | Five tries in a row have failed, or the relay refused the sign-in. It still tries again at `nextTry`. |

`peerInbound` counts what has come in since the daemon started: `stored`,
`duplicates`, `dropped` by reason, and `held` by reason (`clock`, `inbox_full`,
`not_stored`): the times a message couldn't be stored yet. `delivered` is how many
messages from sessions on paired devices reached a session's log, and `refused` counts
those kept out by reason (`not_paired`, `malformed`, `no_target`, `unreadable`, `ended`,
`policy`, `too_large`). `waiting` is how many are
kept on this device for the clock, and `problem` says what holds messages up. Status shows
the relay's URL and nothing secret. A reason that came from the relay is cut to 200
bytes, with control and formatting characters taken out.

The daemon also deletes old envelope keys once an hour, and when it starts: once
nothing sealed to a key can still be delivered, the key is deleted, so what was
sealed to it can't be opened again, even by someone who later takes the device.

## How messages are kept

- **Waiting messages survive a restart.** Each one is a file of its own under the
  data directory. The relay sends them in the order they arrived when the device next
  connects.
- **Delivered until acknowledged.** A device acknowledges each message once it has
  stored it. The relay sends unacknowledged messages again on the next connection. A
  sender's retry of a message the relay already has, or has already delivered, is
  not delivered twice. To know that, the relay keeps a short record of each
  delivered message until the message would have expired. Those records count
  against the device's quota (see below).
- **Retention.** A message nobody picks up is deleted after `retention`, seven days
  by default, or sooner if the sender gave it an earlier expiry. The relay checks
  once a minute.
- **Each device gets only its own messages.** A device proves it holds its key every
  time it connects. A connection that hasn't proved this can't send anything.

Pairing a new device uses a short-lived mailbox on the relay. A mailbox has two
sides and lasts 10 minutes. Mailboxes are held in memory only, so a relay restart
cancels a pairing that's still going. Start the pairing again.

## Settings

Flags override a TOML file given with `-config`. The file uses the names below.
The relay refuses keys it doesn't know, so a misspelled setting doesn't silently
fall back to its default.

```toml
listen = ":8443"
origin = "wss://relay.example.com"
tls_cert = "/etc/omni-relay/fullchain.pem"
tls_key = "/etc/omni-relay/privkey.pem"
data_dir = "/var/lib/omni-relay"

retention = "168h"            # 7 days
max_envelope_bytes = 1049759  # largest message, overhead included: a full padded envelope
max_queue_bytes = 67108864    # waiting for any one device, 64 MiB
max_store_bytes = 4294967296  # waiting for everyone, 4 GiB
max_queue_entries = 16384     # messages and delivery records for any one device
rate_per_second = 20          # messages each device may send per second
rate_burst = 100
ack_rate_per_second = 100     # acknowledgements each device may send per second
ack_burst = 500
auth_timeout = "10s"          # time a new connection has to sign in
idle_timeout = "2m"           # devices ping to stay connected
max_connections = 10000
mailbox_ttl = "10m"
mailbox_max_bytes = 65536
mailbox_max_messages = 32
max_mailboxes = 10000
```

Every message carries about 1.2 KB of fixed overhead: a 47-byte routing header, a
1,120-byte post-quantum key share (ML-KEM-768 with X25519) and a 16-byte tag. The
smallest message the relay accepts is 1,183 bytes. `max_envelope_bytes` counts all of
it, so it can't be set below that. The default, 1,049,759 bytes, is the largest
envelope omni seals: a 1 MiB padded message plus that overhead. A lower limit
refuses omni's largest messages.

Each record of a delivered message counts 128 bytes against `max_queue_bytes` and
`max_store_bytes`, and one entry against `max_queue_entries`, until it expires. A
device that floods itself with messages fills only its own quota.

When a limit is hit, the relay refuses that one message and says why: too large,
queue full, rate limited or expired. An acknowledgement over the rate limit is
refused too; the device sends it again, or gets the message again when it next
connects. The sender can try again later. A message
larger than `max_envelope_bytes` ends the connection.

## In a container

`cmd/omni-relay/Dockerfile` builds a static binary into a distroless image. It
runs as a non-root user (65532) and has no shell. Build it from the repository root:

```sh
make relay-image
```

Then run it with the certificate mounted read-only and a volume for the data:

```sh
docker run -d --name omni-relay -p 8443:8443 \
  -v omni-relay-data:/var/lib/omni-relay \
  -v /etc/omni-relay:/etc/omni-relay:ro \
  omni-relay:latest \
  -origin wss://relay.example.com \
  -tls-cert /etc/omni-relay/fullchain.pem -tls-key /etc/omni-relay/privkey.pem
```

The image already sets `-listen :8443` and `-data-dir /var/lib/omni-relay`. A volume
you mount at `/var/lib/omni-relay` must belong to user 65532 with mode `0700`. A
named volume like the one above starts that way.
