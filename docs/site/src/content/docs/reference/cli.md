---
title: CLI reference
summary: omni's flags, subcommands, argument-passthrough rule, and exit
  codes, verified against the argument parser.
last_updated: 2026-12-07
related:
  - ../getting-started/installation/
  - ../configuration/configuration-file/
---

# CLI reference

```
omni [flags] <agent> [agent-args...]
omni <subcommand> [flags]
```

Run `omni --help` for the authoritative list; it also reports which agents
were found on your `PATH`.

## The passthrough rule

Everything after the agent name belongs to the agent, verbatim. omni's own
flags come before it. `--` is accepted as an explicit terminator.

```sh
omni --mode record claude --some-claude-flag  # --mode is omni's, the rest is Claude's
omni claude --help                            # Claude Code's help
omni --help                                   # omni's help
```

An unknown flag before the agent name is an error rather than a
pass-through — a tool that silently swallows the agent's arguments is worse
than one that stops.

Reserved names always resolve as subcommands and can never be agents. If a
name is ambiguous, `omni run <agent>` is the unambiguous form.

## Flags

| Flag | Value | Meaning |
|---|---|---|
| `--mode` | `off\|record` | Interception mode. Overrides config. |
| `--record` | | Record this session to `~/.omni/sessions`. Off by default. |
| `--no-record` | | Force recording off for this run. Wins over `--record`. |
| `--bridge` | | Turn the bridge on for this session where the project turned it off. It is on by default for Claude Code and Codex: the session can message other sessions, and omni's taint gate is in front of every tool it calls. Refused with permission checks skipped or full access. See [Claude Code and Codex: the bridge and the gate](../../configuration/permissions/#claude-code-and-codex-the-bridge-and-the-gate). |
| `--no-bridge` | | Start this Claude Code or Codex session without the bridge, and so without omni's taint gate. |
| `--browser` | | Let a Claude Code or Codex session drive omni's browser for this launch, beside its own browser tools. What pages show reaches the agent's provider as tool results, under your own plan. Steps that need you are asked in omni, never in the agent. See [the browser in Claude Code and Codex](../../sessions/browser/#in-claude-code-and-codex). |
| `--model-map` | `from=to` | One-off model rewrite. Repeatable. |
| `--dry-run` | | Print what would happen; launch nothing. |
| `-v`, `--verbose` | | Diagnostics to stderr: the proxy address, each applied route, and any routed request a backend answered with an error. Repeatable. |
| `-c` | `key=value` | Override one config key for this run, on `omni <agent>`, `serve` and `config`. Repeatable, and beats everything else. |
| `--nudge` | | When a message is waiting for an idle Claude Code, type a short reminder into its terminal. |
| `--version` | | Version, commit, and build date. |
| `-h`, `--help` | | omni's help. |

`--model-map` works for agents that speak the Anthropic or OpenAI APIs. On an
agent whose wire format omni cannot decode it is an error naming the limitation.

Recording is off unless `--record` or `record.enabled` turns it on, and it
additionally needs a mode that intercepts at all — `--mode off --record`
records nothing, because there is no tee to record from. `--dry-run` says
which of the two is stopping it.

## Subcommands

### Sessions

| Command | What it does |
|---|---|
| `run <agent>` | Run an agent — the unambiguous form of `omni <agent>`. |
| `session` | List the daemon's sessions with their addresses. `session rename <session> <name>` renames one, and its old name and address keep working. `session search <words>` finds the sessions where every word was said or done, or is in the name, newest match first, with the line that holds it (`--limit` sets how many, 20 by default). `session compact <session>` has a native session replace what it has so far with a summary, at its next step if it's busy, and waits for that. `session delete <session> --yes` removes it and the sessions below it for good, and its address answers "gone" from then on. A session whose writer has stopped answering shows its PID under STUCK, and `session kill-writer <session>` ends that process after asking (`--yes` skips the question). The agent in that terminal dies with it. `session request <session> <exchange>` prints a recorded request exactly as it was sent, to stdout. WATCHING shows who follows a session through sharing now (`client:NAME`, `device:NAME`), and `session --device NAME` lists a paired device's sessions that it shares with this one. `session gc --yes` removes the sessions nothing has written to for longer than `sessions.retention_days` (90 days by default), with old checkpoints and stored content nothing refers to, and browser captures older than `sessions.capture_retention_days`; without `--yes` it lists them. The daemon does the same on its own at start and every hour, unless `sessions.retention_days` is 0; then gc needs `--older-than`. `session scrub <session> --yes` reads a secret from stdin and removes it from everything omni keeps of the session: each log entry that holds it keeps its place and a hash and loses its content, recorded bodies and task output that hold it go, and so do the session's checkpoints. `--json` is a [stable output](#stable-json). `omni sessions` is the old spelling: it still runs, with a warning. See [Recorded sessions](../../sessions/recorded-sessions/). |
| `chat <session>` | Talk to a session, one line at a time. `chat --new` starts a [native session](../../sessions/native-sessions/) in this folder, with `--model` to pick its model and `--attach <file>` to give it files. |
| `attach <session>` | Follow a session read-only until it ends. `attach <task>` follows a background command or child session, and sends your lines to it. |
| `ask <session> "<question>"` | Put a question to a native session on this device, and print its answer and nothing else. `--timeout` says how long to wait, 10 minutes unless you say. Exits 75 if no answer comes in time. The question stays with the session, and `omni attach` shows what it says later. |
| `stop <session>` | Stop what a session and the sessions it started are doing, without asking its model: a step under way is cut off, a question waiting is answered no, and the project's browser stops loading and forgets every step it was asked to take. The session stays. See [Permissions](../../configuration/permissions/#stopping-and-what-happened). |
| `revert <session>` | Undo what a native session did to your files: its latest turn, or with `--to <turn>` everything after that turn. Only what the session changed goes back. If something else changed a file the session did too, it stops before changing anything and lists them, and `--force` goes ahead, keeping a copy. `--dry-run` says what would happen, and `--list` shows the checkpoints. Secrets such as `.env`, what `.gitignore` names, `node_modules` and files over 16 MiB aren't kept, so they can't be put back, and it says if one changed. A file the session made goes to your Trash. See [Undo and the Trash](../../sessions/undo/). Exits 1 if it stopped at a conflict. |
| `tasks` | What is running in the background, or ran: the commands and child sessions native sessions started, with what each cost. `omni attach <task>` follows one. For what a model *plans* to do, see `todo`. |
| `todo <session>` | One native session's checklist of the steps its model planned: where each step has got to, the background task it links to and what the model calls made while it was in progress have cost. It says when a list has work left and hasn't changed in a while. `--json` prints what the daemon sent. |
| `schedule` | Run a prompt later in a native session: once with `--at` or `--in`, or again and again with `--cron`. `list`, `create`, `pause`, `resume`, `extend` and `delete`. A schedule fires only while the daemon is running on an awake machine, and a daemon restart holds every one, so that it runs nothing until you `resume` it. Creating and extending one take a person's own terminal or app: a session's commands are refused, and a session asks for a schedule through its own tools, which ask you. A session's commands can resume only a schedule that session wrote and paused itself. A run still going after `--time-limit` (1 hour by default) is stopped, one waiting for an approval included. A schedule never runs with more folders than it could reach when a person last approved it. A recurring schedule ends after 7 days unless `--expires` says otherwise, and pauses itself at a spending limit or after 3 failures in a row. With `--check` it is a watch: a command runs at each time in the session's sandbox, with no model call, and the prompt only goes in when `--wake` says, by default when its exit code or output changes. A tainted session's watch stops. |

### Waiting on you, and what happened

| Command | What it does |
|---|---|
| `approve [<id>]` | List what sessions are waiting on, or answer one: yes, once, unless `--reject`, `--stop` or `--always` says otherwise. See [Permissions](../../configuration/permissions/). |
| `inbox` | List the messages sessions have received and not read yet, and say how many approvals are waiting. Omni vouches for who sent each one and how they stand to the session, and anything after `they say` is the sender's. `--session` narrows it to one session, and `--json` prints what the daemon sent. |
| `escalation`, `escalation dismiss <id>` | List or dismiss the notifications sessions sent you. `omni escalations` is the old spelling: it still runs, with a warning. |
| `activity <session>` | What a session's browser steps did, and those of the sessions it started, one line each in plain words. `--json` prints the log's entries. |
| `breaker` | List the sessions a circuit breaker stopped: the cap, its limit, what was reached, and since when. |
| `breaker clear <session> --allow <n>` or `--limit <n>` | Let a session a breaker stopped go on, with a one-off allowance on top of its limit or a new limit for the rest of the session, in the cap's unit. `--cap` names another cap than the one it tripped on. It needs a terminal, and the session's log records who cleared it. See [Budgets and circuit breakers](../../configuration/configuration-file/#budgets-and-circuit-breakers). |
| `unlock <session>` | Give a session the password of a PDF it can't open. It asks at your terminal and never takes one as an argument. See [Documents](../../sessions/documents/#pdfs). |
| `report [--since <duration> \| --session <id>] [--json] [--reward-hacks]` | Model costs, token counts, cache hit rates and miss causes ranked by extra dollars. Defaults to calls in the last 7 days. `--reward-hacks` adds flags for sessions that may have gamed their task. See [Model cost reports](../report/). |

### Setup and settings

| Command | What it does |
|---|---|
| `init` | Create or repair `~/.omni`. Idempotent; never overwrites an existing file. |
| `setup [status\|documents\|browser\|chrome]` | Install the document engine, the browser driver or, on macOS, omni's Chrome for Testing, which real sites need there. It says what it downloads and asks first (`--yes` skips the question), and `--archive <file>` installs from a file instead. The desktop app installs the first two itself, and offers Chrome for Testing when it's needed. |
| `status [--json]` | Say whether a session would run, which browser levels are allowed, and what omni keeps. `--json` is a [stable output](#stable-json). |
| `key` | Your own API keys for native sessions: `add <provider>`, `enable`, `disable`, `remove`, and `cap <dollars>` for a daily spend cap. `add` asks for the key at a terminal without showing it, never takes it as an argument or from a pipe, and keeps it in your OS keychain. A key covers the projects you enable it for. See [Your own API key](../../configuration/credentials/#your-own-api-key-for-native-sessions). |
| `models [--json]` | List models. `models set <model>` sets the default for new native sessions, and `models refresh [<provider>]` asks providers what they offer. |
| `gateway` | Connect omni's own sessions to an inference gateway: `add`, `change`, `key`, `certs`, `test`, `use`, `remove`. The key is asked for or read from stdin, and never an argument. `certs` gives a gateway its own CA bundle or client certificate. See [Inference gateways](../../configuration/gateways/). |
| `agents [--json]` | Show whether Claude Code and Codex are installed and signed in. `agents link <agent>` and `unlink` say whether omni's clients offer them. omni never signs in for you. |
| `config path` | Print the home directory. |
| `config show [--agent X] [-c key=value] [--json]` | Effective configuration, annotated with the layer that set each value. `config` refuses an argument it doesn't know. |
| `config check [--agent X]` | Validate configuration and exit. Binds nothing, launches nothing. |
| `project config` | Settings for every session in a project, by default the project of the folder you're in, or `--project NAME`: `get [KEY] [--all]` shows each value and the layer that set it, `set KEY VALUE`, `unset KEY`, `edit`, `import FILE`, `export [FILE]` and `history`. A change that loosens what sessions may do asks first unless `--yes`, and is logged. See [Project settings](../../configuration/project-settings/). |
| `mcp` | Credentials for MCP servers: `login`, `token`, `secret`, `list`, `logout`, `unset`. See [MCP servers](../../sessions/mcp-servers/#credentials). |
| `memory` | The notes a project's sessions keep for later sessions, shared by every session in the project. `list`, `show`, `edit`, `forget`, `purge`, `accept` and `reject`. A note a session wrote while it held outside content is pending: in no session's context until you accept it, archived after 14 days if nobody does. `list --pending` shows what tainted each one and which session wrote it. Changing a note is yours, from a terminal of your own: a process a session started can't. |
| `serve` | Run the omni daemon in the foreground, until `SIGTERM` or ctrl-C. There is one per machine; `init` and the commands that talk to it start it in the background if it isn't running. Agents don't need it. |
| `serve --install` | Write a launchd agent (macOS) or systemd user unit (Linux), and print the command that loads it. |
| `daemon [status]` | Say which version of the daemon is running, and any service installed for it. |
| `daemon restart`, `daemon stop` | Restart or stop the daemon. Refused while it would cut something off, unless `--force`. See [Upgrade](../../getting-started/installation/#upgrade). |
| `daemon uninstall` | Stop the daemon, remove its service, and say what is left to delete. See [Uninstall](../../getting-started/installation/#uninstall). |

### Tools

| Command | What it does |
|---|---|
| `browser signin [<url>]` | Take a project's [browser](../../sessions/browser/#signing-in-to-a-site) over and sign in to a site yourself; `browser done` hands it back. Needs the `signed_in` level. |
| `browser signins` | List the sites the browser keeps cookies or storage for. `browser signout <site>` removes one. |
| `doc <verb> <file>` | Read, edit, draw, compare and check Office files and PDFs, from inside a native session's commands. See [omni doc](../omni-doc/). |
| `acp` | Serve editors over ACP on stdin and stdout. See [Editors with ACP](../../sessions/editors-acp/). |
| `help [command]` | omni's help, or one command's. |
| `version` | Same as `--version`. |

### Experimental

These aren't part of this release. They are left out of `omni --help`, may change or be
removed, and run only with `OMNI_EXPERIMENTAL=1` set. The sections below on device keys,
pairing and remote control are about them.

| Command | What it does |
|---|---|
| `eval fork <session> --at <turn> --variant <setting> [--baseline] [--runs 5]` | Fork a recorded native session after one of its turns, run variants of what it was given next at least 5 times each in scratch folders, paired against a re-run of the original, and report success rates and cost deltas with confidence intervals and what the sample size can and cannot show. Refuses to start without a per-session budget cap, and says how many model calls it could make first. See [Replay as eval](../eval/). |
| `eval route add <report.json> --arm <name>`, `eval route list`, `eval route remove <receipt>` | Run a session's fresh children (no fork, no model named) on a cheaper model, only on an `eval fork --baseline` report from turn 0 that shows the cheaper model did as well for less. A session never changes its own model. Experimental, like `eval`: both need `OMNI_EXPERIMENTAL=1`. See [Segment routing](../routing/). |
| `device [<person-device>]` | Show this device's name, or set it, once. It's the first part of every session's address, like `priya-mac/shop-api/backend-orders`. |
| `whoami [--json]` | Show this device's name and its key's fingerprint. See [Device key](#device-key). |
| `device rotate-key [--yes]` | Replace this device's key with a new one, after asking. See [Device key](#device-key). |
| `peers` | The devices this one is paired with: `pair [CODE]`, `show`, `rename`, `revoke`, `renew`, `allow`, `deny`, `mine`, `notmine`, `pause`, `resume`, `vouch`, `vouches`, `accept`, `reject`; `--json` lists them as JSON. See [Pairing](#pairing) and [Remote control](#remote-control). |
| `skill` | Record a browser task and replay it. |
| `ocr` | The OCR model that reads scanned PDF pages on this machine. |

## Device key

*Experimental: see [above](#experimental).*

Each device has an Ed25519 key, which later lets peers know it is the same device.
The daemon's first start makes it, or the first `omni whoami`, whichever comes first.
Its private half is in `~/.omni/identity/device.key`, a file only you can read (0600)
in a directory only you can open (0700), and it never leaves the machine: it isn't
printed, logged, given to a session, or recorded. Sessions can't read it (see
[Permissions](../../configuration/permissions/#how-far-sessions-can-reach-omnis-own-files)).

omni refuses a key file, or a directory, that your group or anyone else can read or
change, or that belongs to another user, and the daemon won't start until it's fixed.
The error says the command that fixes it, such as `chmod 0600 ~/.omni/identity/device.key`.
If someone else could have read the key, rotate it afterwards.

`omni whoami` prints a line for each of these, a name, a colon, a space, and a value:

```
device: priya-mac
fingerprint: SHA256:3zZ6c9Wq0r0xQe7xJmK3m0v8qYlA2u5gPp1bH4dRk9E
previous: SHA256:Jb1… retired 2026-11-07T10:00:00Z
```

Until the device is named, the first line is `device: not named yet, going by <host>`.
The fingerprint is `SHA256:` followed by the SHA-256 of the key's 32 raw public bytes in
standard base64 without padding. It is not the fingerprint `ssh-keygen` would print for
the same key, which hashes an SSH key blob. There is a `previous` line for each key the
device had before, oldest first. `--json` prints `schema_version`, `device`, `named`, `algorithm`
(`ed25519`), `fingerprint`, `public_key` (standard base64) and `previous`, a list of
`fingerprint`, `public_key`, `retired_at`, `replaced_by` and `succession`.

`omni device rotate-key` makes a new key and keeps the old one's public half and
fingerprint, with the time, in `~/.omni/identity/rotations`. It asks first, at a
terminal; `--yes` skips the question. If it fails partway, the device keeps a key
that works: the old one, or the new one. The old private key is not kept. With each
rotation omni records a succession statement, the old key's fingerprint, the new
public key and the time, signed by both keys (`succession` in `whoami --json`, in
standard base64). A peer that pinned the old key, and hasn't revoked it, re-pins to
the new one on that statement. Messages the old key signed before the rotation are
still taken while they may be in flight. Rotations from before statements existed
have none, and peers pin the new key by pairing again. A rotation also makes a new
envelope key (below), since the old ones were kept beside the key being retired.

### Envelope keys and messages between devices

Messages between devices are sealed end to end, so a relay carrying them can see
which device one is for and nothing else: not who sent it, nor what it says. Each
device also has an *envelope key* that peers seal messages to. It is a hybrid
post-quantum key, ML-KEM-768 combined with X25519 (X-Wing, used through HPKE with
HKDF-SHA256 and ChaCha20-Poly1305), so a message stays sealed unless both are broken.
That is the only kind of key omni seals to or opens with. A new one is
made every week and is valid to seal to for two weeks. The device's Ed25519 key signs
each one. Each envelope key is kept in `~/.omni/identity/envelope/` until the last
message sealed to it can no longer arrive: the two weeks, plus the 7 days a message
may wait for delivery, plus 5 minutes for clock differences. Then it is deleted, so
that what was sealed to it can't be opened even by whoever later takes the device.

The hybrid key makes each envelope bigger. The cleartext header is 1,167 bytes, of
which 1,120 are the key exchange. The message inside is padded so that its size shows
only roughly how long it is: up to 4 KiB it is rounded up to a multiple of 256 bytes,
and past that to the next power of two, up to 1 MiB. Then there is a 16-byte tag. So
the smallest envelope is 1,439 bytes, and a 3,000-byte message travels as about 4.5 KB. A key
bundle, which a device publishes for each envelope key, is about 1,300 bytes.

The state that stops a message being replayed or delivered twice is kept in
`~/.omni/identity/peers/`: a sequence counter for each peer this device sends to,
and a record of what each peer has sent. That record stays a few megabytes per peer
however busy the peer is: it remembers a message's id for 8 days or the last 65,536
messages from that peer, whichever is shorter. Only one omni process at a time can hold
the send counters; a second is refused rather than allowed to reuse a number. The files there follow the same rules as the
device key: 0600 files in a 0700 directory, refused if anyone else could change them,
and out of every session's reach. They are part of what makes a device itself, so
don't copy `~/.omni/identity` to another machine. A restored backup running alongside
the device it was taken from reuses that device's sequence numbers. Peers notice and
refuse everything from that key until it is paired again.

### Pairing

*Experimental: needs `OMNI_EXPERIMENTAL=1`.*

Devices trust each other only once they are paired. On one, run `omni peers pair`.
It shows a code like `7KQ3-M9XD-2RTV` and waits up to ten minutes. On the other,
run `omni peers pair 7KQ3-M9XD-2RTV`. The two meet through the first relay in
`omni.conf`'s `[relay] urls` (or `--relay`), signed in with a key made for the
pairing alone, and run a password-authenticated key exchange (CPace) on the code,
so the relay learns nothing it could test a guess against. Each then pins the
other's key.

A code works once. A wrong code, or a second try with the same code, burns it,
and you start again: that is what keeps a 40-bit secret safe from guessing. Both
devices then print the same *safety number*, five groups of four digits made from
the two keys. Read it to each other over a call if you want to be sure nobody
stood in the middle.

You name your peers. `pair` and `accept` need a name for the other device:
`--name NAME`, or, at a terminal, omni asks for one before it does anything else.
Without a terminal and without `--name` it is an error. What a device calls itself
is shown, but it is never used as a name here and never matched by policy. The
names `parent`, `child` and `person` can't be used. A pairing trusts the other device for 7
days, or as long as `--for` says (like `12h` or `30d`, at most `365d`).
`omni peers renew NAME` extends it.

`omni peers rename NAME NEW-NAME` changes the name. Policy rules written for the
old name stop matching; rules by key (`peer key:SHA256:...`) keep matching. Policy
rules name a peer by its local name (`peer ana-laptop ...`) or by its pinned key's
fingerprint (`peer key:SHA256:...`, exact, no patterns). Nothing a peer says about
itself is matched.

`omni peers show NAME [--json]` (NAME may also be a fingerprint) prints the name,
what the device calls itself, the pinned key's fingerprint, the safety number of
the pair, its state and grant, who vouched for it, and the key's history: pairings,
key rotations, refused key changes, renames and revokes.

`omni peers pause` is a kill switch. From then on nothing from any paired device is
opened or stored, a running daemon included. It takes effect at the next envelope,
with no restart. The daemon logs it, and `omni status` says so. Messages wait at the
relay. `omni peers resume` undoes it; what waited arrives through the usual checks,
so a device revoked in between is still refused. Sending is not affected. While it
is on, `omni peers` shows a PAUSED line.

`omni peers revoke NAME` stops trusting a device at once, in a running daemon too;
pair again to undo it. A device accepted on another's vouch records who vouched,
by name and key. Revoking the device that vouched lists the devices it vouched for.
They stay trusted unless you add `--vouched`, which revokes them with it.

If a paired device comes back with a different key, omni refuses it and says so
loudly (exit code 65), unless it shows a succession statement signed by its old
key, which `omni device rotate-key` writes; then omni re-pins it and shows the
change. `omni peers` keeps a note of both. Messages that name a paired device but
come from another key are refused and only counted on its pin: their signatures
can't be checked, so they say nothing certain about the device, and they never
push out its history. Pairing again with a device whose key was caught sending
from two machines at once lets it in again.

`omni peers vouch DEVICE --to PEER` tells PEER that DEVICE, which is paired with
this device too, belongs to the same person. Nothing changes on PEER until its
person runs `omni peers vouches` and `omni peers accept ID` there.

### Remote control

*Experimental: needs `OMNI_EXPERIMENTAL=1`.*

A person on one paired device can watch and drive a session on another, through
the relay. Nothing is allowed by default: the device that owns the session says,
per peer, what that peer may do as a remote client of it.

    omni peers allow NAME WHAT...
    omni peers deny NAME [WHAT...]

WHAT is one or more of:

| Word | Grant | Lets the peer |
|---|---|---|
| `attach` | `session.observe` | list and watch sessions (`omni attach`) |
| `chat` | `session.prompt` | send a session prompts (`omni chat`) |
| `approve` | `approval.decide` | list and answer approvals (`omni approve`) |
| `control` | `session.manage` | stop, interrupt, compact, rename or resume a session, or start one in a project |

The grant names work in place of the words. `allow` adds to what the peer may
already do; `deny` removes the ones named, or every one if none is named.
`omni peers`, and `omni peers show NAME` with its `--json` (key `remote`), say what
each peer may do. Pairing again clears it.

What you allow is a ceiling, not access of its own. A device sees sessions only
once you mark it as yours with `omni peers mine NAME` (`notmine` unmarks it; pairing
again clears it, a key rotation keeps it), and then only those whose project's (or
session's own) [sharing](../../configuration/project-settings/#sharing-with-named-clients-and-devices)
lists `my-devices`, or that device by name as `peer:NAME`. On each it gets no more
than the level shared and no more than you allowed. A device nothing is shared with,
or not marked as yours, sees nothing, not even that a project exists. What it sees
goes through the same allow-list and redaction as for a named client, with the
session's folders and model added, and its messages don't taint the session.
`omni session --device NAME` lists what a paired device shares with this one.

From the other device, address a session by your name for the device it is on:
`laptop/shop-api/backend-orders`, or `laptop/backend-orders` if it has no
project. `omni attach`, `omni chat` and `omni approve --session` take such an
address. An address that names no device, or this one, is local. The local
daemon opens the connection to the other daemon, which does its own checks: it
answers only what the peer has been allowed. `remote.connect`, the call that
does this, is for the local owner only.

Approvals keep their rule. A yes to the approval of a tainted session (one that
took in outside content) can only come from a terminal of your own on the device
that owns the session, so from a remote device only a no works there. `approve`
for a peer therefore lets it say no to those, and yes to the rest.

`omni peers pause` and `omni peers revoke` cut a remote client off at once, and so
does `deny` of what it was using, or any change to sharing; the client is told why
and its connection closes. Everything between the devices is end-to-end encrypted: the relay sees
routing metadata only, not what is watched, sent or answered.

## Stable JSON

These four outputs, and `config show`, are the ones to script against. Each is one
JSON object with a `schema_version`, now `1`. New fields may appear without the number
changing; a field that goes or changes meaning changes it.

| Command | The object |
|---|---|
| `omni report --json` | See [Model cost reports](../report/). |
| `omni status --json` | `schema_version`, `status` and `settings`: what the daemon's `daemon.status` and `daemon.settings` send. |
| `omni session --json` | `schema_version` and `sessions`, each as the daemon's `session.list` sends it. |
| `omni session search --json` | `schema_version` and the daemon's `session.search` answer: `hits`, `more` and `unread`. |
| `omni whoami --json` | `schema_version` and the fields under [Device key](#device-key). Experimental, as `whoami` is. |
| `omni config show --json` | `schema_version`, `agent` and `settings`, each a `key`, its `value` as the table shows it, its `source`, and `experimental` if it is. `tightened` lists project settings a tighter layer kept from applying. |

The `status`, `settings` and session fields are the [client protocol](../protocol/)'s,
and change as it allows. Other commands' `--json` prints the daemon's answers or log
entries as they are, and `omni doc --json` has its own
[envelope](../omni-doc/#json-answers).

## Exit codes

**When the agent ran, omni exits with the agent's exit code.** A script
wrapping `omni claude` sees exactly what bare `claude` would give it.

When omni itself fails before or instead of the agent, it uses `sysexits.h`
codes, which are unlikely to collide with an agent's own:

| Code | Name | Cause |
|---|---|---|
| `0` | Done | |
| `1` | The answer is no | The command ran, and found a conflict (`revert`), a difference (`doc diff`) or a problem (`doc check`). |
| `2` | `omni doc` failed | An `omni doc` call that failed. See [omni doc](../omni-doc/#exit-codes). |
| `64` | `EX_USAGE` | Bad flags or arguments, unknown agent, a malformed invocation of any command. |
| `65` | `EX_DATAERR` | `omni peers` refused a paired device's changed key. |
| `66` | `EX_NOINPUT` | A referenced config file is unreadable. |
| `69` | `EX_UNAVAILABLE` | Agent binary not on `PATH`, the proxy could not bind, or a daemon is already running. |
| `70` | `EX_SOFTWARE` | Internal error — a bug in omni. |
| `75` | `EX_TEMPFAIL` | `omni ask` didn't get an answer in time. |
| `78` | `EX_CONFIG` | Configuration invalid, syntactically or semantically. |

Collisions are still possible in principle. The disambiguator is that every
omni-originated failure prints to stderr prefixed `omni: `, and the agent's
output never is.

## Output discipline

omni writes nothing to stdout that the agent did not write. Diagnostics,
warnings, and errors go to stderr; there is no banner. `omni <agent>
2>/dev/null` gives you byte-identical stdout to running the agent directly.

That holds on both sides of the process. The launcher copies PTY bytes
through without interpreting them, and the proxy's tests assert that request
and response bodies arrive byte-identical, streaming frames included. If you
see something on stdout that the agent did not print, that is a bug worth
reporting.

Next: [Configuration schema](../config-schema/) for every key the flags
override, or [Troubleshooting](../troubleshooting/) when an invocation does
something you did not ask for.
