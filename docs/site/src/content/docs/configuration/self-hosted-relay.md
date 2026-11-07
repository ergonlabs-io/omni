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
