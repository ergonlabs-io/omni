---
title: Self-hosted relay
summary: Run omni-relay, the server your devices send each other sealed messages
  through; what it can and can't see, its settings and limits, and running it in a
  container.
last_updated: 2026-12-22
related:
  - ../configuration/configuration-file/
  - ../reference/cli/
---

# Self-hosted relay

:::caution[Experimental]
The relay ships with 1.0 as an experiment, and may change or be removed. Pairing
devices is experimental too: its commands run only with `OMNI_EXPERIMENTAL=1` set.
:::

Your devices can send each other messages even when neither can reach the other,
such as a laptop behind home Wi-Fi and a desktop at work. They do it through a
relay. `omni-relay` is a small server you can run yourself. Each device connects out
to it, so no device has to open a port.

:::note[What the relay can see]
Every message is sealed to the device it's for before it leaves the sender. The relay
can't open it. It sees which device sent a message and which device it's for, its
size, when it expires, and the network address each device connects from. It never
sees what a message says. [What the relay keeps and logs](#what-the-relay-keeps-and-logs)
lists everything it writes down, and for how long.
:::

`omni-relay` is a separate program from `omni`. It holds no agent, terminal, proxy or
tool code, and it never runs commands.

## Run it

You need a host name, a TLS certificate for it, and a directory for messages waiting
to be picked up.

From 1.0 on, each release has the relay for macOS and Linux, amd64 and arm64. `install.sh`
doesn't install it. Set the version and the platform (`linux_amd64`, `linux_arm64`,
`darwin_amd64` or `darwin_arm64`), then download it, check it and unpack it:

```sh
version=1.0.0 platform=linux_amd64
archive=omni-relay_${version}_$platform.tar.gz
base=https://github.com/ergonlabs-io/omni/releases/download/v$version
curl -fLO "$base/$archive" -O "$base/checksums.txt"
grep " $archive\$" checksums.txt | shasum -a 256 -c -   # or sha256sum -c -
tar -xzf "$archive" omni-relay
```

The checksum catches a damaged download. The release carries no signature. The macOS
binary is unsigned too: if you downloaded the archive with a browser, run
`xattr -d com.apple.quarantine omni-relay` first.

Then run it:

```sh
./omni-relay \
  -origin wss://relay.example.com \
  -listen :8443 \
  -tls-cert /etc/omni-relay/fullchain.pem \
  -tls-key /etc/omni-relay/privkey.pem \
  -data-dir /var/lib/omni-relay
```

To build it from source instead, run `make relay` in a checkout, which leaves
`bin/omni-relay`.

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
  own (queue full, rate limited, over its size limit, not listed, sender quota, or its
  policy), the next one is tried. The send fails only when every relay has refused it for good, or at once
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
`policy`, `too_large`, `expired`). `waiting` is how many are
kept on this device for the clock, and `problem` says what holds messages up. Status shows
the relay's URL and nothing secret. A reason that came from the relay is cut to 200
bytes, with control and formatting characters taken out.

One paired device can't fill the peer inbox against another. Each may have 256
messages or 32 MiB waiting on this device, with a little more room for project link
changes, and 128 or 32 MiB kept for the clock. Past that, what it sends is dropped
(`over_quota` in `dropped`). Past the clock limit, messages from the only paired
device stay at the relay instead. A kind of message this omni doesn't take is
dropped as it arrives (`unknown_type`). A message not delivered within 7 days, by
this device's clock, is removed, so setting the clock more than 7 days ahead removes
what is waiting.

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
  delivered message for `dedup_window`, an hour by default, or until the message would
  have expired if that is sooner. These records don't count against the device's
  queue, so they never keep a message out. The device drops a retry that comes later
  as a replay, so the record only saves it the work.
- **Retention.** A message nobody picks up is deleted after `retention`, seven days
  by default, or sooner if the sender gave it an earlier expiry. The relay checks
  once a minute.
- **Each device gets only its own messages.** A device proves it holds its key every
  time it connects. A connection that hasn't proved this can't send anything.
- **A device takes messages only from the devices it lists.** See the next section.

## Allow-lists

An allow-list is the list of devices one device takes messages from. The device signs
it with its key and gives it to the relay. The relay queues a message for a device
only if the sender is on that device's list. So a stranger's key can't fill a device's
queue while it's away.

- **They are on by default.** `require_allow_lists` is `true`. A device that has
  published no list gets nothing queued for it. With it off, a device with no list
  takes messages from anyone, but a device with a list still takes them only from the
  devices it names.
- **A device must connect once first.** It publishes its list when it signs in. Until
  then, nobody can queue a message for it.
- **The daemon does this by itself.** It publishes its list of live paired devices
  each time it connects to a relay, and again whenever that list changes, such as when
  you pair or unpair a device. There is nothing to set.
- **A list is good at one relay.** It names the relay's origin, and only the device it
  belongs to can change it. The newest list replaces the last. The relay keeps it in
  `allow/` in the data directory.
- **A list is dropped** when its device hasn't signed in for `retention` and isn't
  signed in now. The device publishes it again the next time it connects.

A sender whose message is refused sees `not listed`. Either the recipient doesn't
name it, or the recipient has published no list here yet. It can change: the recipient
publishes a new list when it pairs, or when it first connects. The sender can try
again later.

`max_allow_lists` is how many lists the relay holds, and `max_allow_senders` is how
many devices one list may name (up to 4096).

### Per-sender quotas

One sender can't take the whole of a device's queue. `max_sender_bytes` and
`max_sender_entries` cap what any one sender has waiting for any one device. A sender
over its cap is refused with `sender quota`. Other senders to the same device aren't
affected.

If the devices a list names, times these caps, fit in `max_queue_bytes` and
`max_queue_entries`, no sender's backlog keeps another's out. The defaults are 8 MiB
and 2,048 messages per sender, so a device that lists 8 senders is covered.

## Limits per address and per device

Anyone can make a device key, so a cap on each key alone would let one person with
many keys fill the relay for everyone. The relay also counts what comes from each
network address: an IPv4 address, or an IPv6 address's first 48 bits
(`ipv6_source_prefix`), since one customer is usually given a whole /48 or /56.

| Setting | Default | Caps |
|---|---|---|
| `max_connections_per_source` | 64 | open connections from one address, signed in or not, counted from when the connection is made |
| `max_source_bytes` | 64 MiB | messages waiting that came from one address, plus 128 bytes per delivery record they left |
| `max_source_entries` | 65,536 | messages waiting that came from one address |
| `max_allow_lists_per_source` | 64 | allow-lists last published from one address |
| `max_mailboxes_per_source` | 32 | pairing mailboxes open from one address |
| `source_rate_per_second`, `source_rate_burst` | 200, 1,000 | connections, messages, mailbox messages and allow-lists from one address together |
| `max_outbound_bytes`, `max_outbound_entries` | 64 MiB, 16,384 | what one device has waiting, for every device it sends to together |
| `max_mailboxes_per_device` | 8 | pairing mailboxes one device has open |

A device has one connection at a time: signing in again closes the old one. A
device that moves to another network takes its allow-list's place with it.

The relay keeps these shares consistent with the limits around them. A per-address
limit is never more than the relay-wide one, so lowering the relay-wide limit lowers
it too. The per-device and per-address byte and message limits are never less than
`max_sender_bytes` and `max_sender_entries`, so raising those raises them. When an address is over its share, the relay refuses with
`rate limited` (`relay busy` for a connection), and the device tries again later
or uses another relay. A device over its own share sees `sender quota`.

Everyone behind one address shares its limits. That includes a household, an office
behind one NAT address, a VPN exit or a mobile carrier's shared address, so one
person there could use up the others' share. For an organization's relay with many
devices behind one address, raise the per-address limits.

The address of what is waiting is kept in memory only, never on disk. After a
restart, messages already waiting count against the relay-wide and per-device limits
but not against any address's, until they're delivered or expire.

## What the relay keeps and logs

**On disk**, under the data directory, until the time given:

- **Each waiting message:** the device it's for, its relay id, the device that sent
  it, when it arrived and in what order, and the sealed message as it came,
  including its routing header (recipient, expiry and a key id). Kept until the
  device acknowledges it, or until it expires or is older than `retention`, seven
  days by default.
- **Each delivery record:** a delivered message's relay id, the device that sent it,
  and when the record can go. Kept for `dedup_window`, an hour by default, or until
  the message would have expired if that is sooner, and at most
  `max_queue_entries` per device.
- **Each allow-list:** the device's public key, when the device made it, the relay's
  origin and the ids of the devices it names, as the device signed it. The file's
  time is when the device last signed in. Kept until the device has not signed in
  for `retention`.

No network address is written to disk.

**In memory only**, gone when the relay stops: who is connected now and from which
address; how many connections, messages, allow-lists and mailboxes each address
has; rate-limit state by device and by address; and each pairing mailbox (the ids
of its two devices, their addresses and the sealed pairing messages) for
`mailbox_ttl`, 10 minutes by default.

**In its log**, which goes to standard error:

- each connection's IP address and port, and its source address for the limits,
  when a device connects or disconnects or a connection is refused, and when a TLS
  handshake fails;
- device ids: who connected, which device sent each message and which device it was
  for, deliveries, acknowledgements and refusals, with relay ids and sizes;
- a short hash of each pairing mailbox's id, never the id itself;
- how many devices an allow-list names, never which.

It never logs what a message says, a mailbox id or an allow-list's contents. The
relay keeps no log file of its own. How long the log lasts is up to whatever
collects standard error: journald, Docker or your Kubernetes logging. Set that
collector's retention to what you need.

## Pairing mailboxes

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
max_queue_entries = 16384     # messages waiting for any one device
require_allow_lists = true    # queue only for devices that published a list, from senders it names
max_allow_lists = 20000       # lists the relay holds
max_allow_senders = 256       # senders one list may name
max_sender_bytes = 8388608    # one sender's waiting messages for one device, 8 MiB
max_sender_entries = 2048     # one sender's waiting messages for one device
dedup_window = "1h"           # how long a delivered message is remembered
rate_per_second = 20          # messages each device may send per second
rate_burst = 100
ack_rate_per_second = 100     # acknowledgements each device may send per second
ack_burst = 500
auth_timeout = "10s"          # time a new connection has to sign in
idle_timeout = "2m"           # devices ping to stay connected
max_connections = 10000
max_connections_per_source = 64   # open connections from one network address
max_outbound_bytes = 67108864     # what one device has waiting, every recipient together, 64 MiB
max_outbound_entries = 16384
max_source_bytes = 67108864       # what one network address has waiting, 64 MiB
max_source_entries = 65536
max_allow_lists_per_source = 64   # allow-lists published from one network address
source_rate_per_second = 200      # what one network address may send per second, every device together
source_rate_burst = 1000
mailbox_ttl = "10m"
mailbox_max_bytes = 65536
mailbox_max_messages = 32
max_mailboxes = 10000
max_mailboxes_per_source = 32     # open mailboxes from one network address
max_mailboxes_per_device = 8
ipv6_source_prefix = 48           # leading bits of an IPv6 address that make one network address
client_ip_header = ""             # header a proxy puts the client address in
trusted_proxies = ["127.0.0.0/8", "::1/128"] # whose client_ip_header is believed
org_policy = ""               # file with the organization's signed policy, handed to devices
```

Every message carries about 1.2 KB of fixed overhead: a 47-byte routing header, a
1,120-byte post-quantum key share (ML-KEM-768 with X25519) and a 16-byte tag. The
smallest message the relay accepts is 1,183 bytes. `max_envelope_bytes` counts all of
it, so it can't be set below that. The default, 1,049,759 bytes, is the largest
envelope omni seals: a 1 MiB padded message plus that overhead. A lower limit
refuses omni's largest messages.

Delivery records don't count against `max_queue_bytes` or `max_queue_entries`. A
device keeps at most `max_queue_entries` of them, and past that the oldest go. Each
one counts 128 bytes against `max_store_bytes`, which bounds them all together.

`dedup_window` is how long the relay remembers a delivered message. It must be
positive.

### Behind a proxy

Behind a proxy that terminates TLS for the relay, every connection comes from the
proxy, so every client would share one address's limits. Set `client_ip_header` to
the header the proxy puts the client's address in, such as `X-Forwarded-For`, and
`trusted_proxies` to the proxy's addresses or CIDR ranges. The default trusts a
proxy on the same machine (loopback).

The relay reads the header only on connections from `trusted_proxies`, and ignores it
from anyone else, so a client can't pick its own address. It reads the header from
the right, and takes the first address that isn't itself a trusted proxy. What a
client wrote further left is never reached. A value that isn't an address stops the
search at the proxy before it.

- Make sure the proxy adds the client's address to the header, or replaces it. A
  proxy that passes a client's own header on unchanged lets that client choose its
  address.
- Never set `client_ip_header` for a TCP or TLS-passthrough proxy. It can't add a
  header, so the header would be the client's own.
- Never list a range in `trusted_proxies` that clients can connect from directly.

When a limit is hit, the relay refuses that one message and says why: too large,
queue full, sender quota, not listed, rate limited or expired. An acknowledgement over the rate limit is
refused too; the device sends it again, or gets the message again when it next
connects. The sender can try again later. A message
larger than `max_envelope_bytes` ends the connection.

`org_policy` names a file with the organization's signed policy. The relay reads it
each time a device asks, and doesn't check it: devices accept it only with the
organization's signature. See [Organization policy](../organization-policy/).

For Kubernetes, see [Relay on Kubernetes](../relay-kubernetes/) for the Helm chart.

## In a container

`cmd/omni-relay/Dockerfile` builds a static binary into a distroless image. It
runs as a non-root user (65532) and has no shell. From 1.0 on, each release publishes it
for amd64 and arm64 as `ghcr.io/ergonlabs-io/omni-relay`, tagged with the release's
version without the `v`. There is no `latest` tag. The image
isn't signed. The release's notes give its digest: use `<version>@sha256:<digest>` as the
tag to run exactly that image.

Run it with the certificate mounted read-only and a volume for the data:

```sh
docker run -d --name omni-relay -p 8443:8443 \
  -v omni-relay-data:/var/lib/omni-relay \
  -v /etc/omni-relay:/etc/omni-relay:ro \
  ghcr.io/ergonlabs-io/omni-relay:1.0.0 \
  -origin wss://relay.example.com \
  -tls-cert /etc/omni-relay/fullchain.pem -tls-key /etc/omni-relay/privkey.pem
```

The image already sets `-listen :8443` and `-data-dir /var/lib/omni-relay`. A volume
you mount at `/var/lib/omni-relay` must belong to user 65532 with mode `0700`. A
named volume like the one above starts that way.

To build the image from source, run `make relay-image` from the repository root. It's
tagged `omni-relay:<version>`.
