---
title: Project settings
summary: Settings you set once for a project and omni applies to every session in
  it, native and wrapped, in all its folders. Where they sit among the layers, what
  they may hold, and what they can never loosen.
last_updated: 2026-12-07
related:
  - ../configuration/configuration-file/
  - ../configuration/per-project-config/
  - ../configuration/permissions/
  - ../reference/cli/
---

# Project settings

A project groups sessions, and can span several folders. Project settings are the
things you'd otherwise set per session or per folder, set once for the project:

```sh
omni project config set native.model claude-sonnet-5
omni project config set budget.session_max_dollars 5
omni project config set read_only '["vendor", "docs/generated"]'
omni project config get
```

Every command works on the project of the folder you're in, or the one you name
with `--project NAME` (a name, an earlier name, or its `prj_` ID).

Unlike [`./.omni.conf`](../per-project-config/), which lives in the repository and
which anyone who can push to it can write, project settings are yours. omni keeps
them in the project's record under `~/.omni/projects`, with the same permissions as
the record (`0600`), and no repository, model or session can write them. That's why
they may say much more than a repo's file.

## Where they sit

From lowest to highest (see [precedence](../configuration-file/#precedence)):

| | Layer | |
|---|---|---|
| 1 | Built-in defaults | |
| 2 | `~/.omni/settings.d/` | saved by the app and omni's commands |
| 3 | `~/.omni/omni.conf` | global |
| 4 | `~/.omni/omni.conf` `[agents.X]` | per agent |
| 5 | `./.omni.conf` | the repo's file |
| 6 | **Project settings** | yours, for the project |
| 7 | `OMNI_*` | this shell |
| 8 | Command-line flags and `-c` | this command |

An [organization policy](../organization-policy/) is applied over all of them.

So where your project settings and a repo's file disagree, yours win: the choice
you made for the project beats a file someone checked in. `OMNI_*` and the command
line still beat both. A `[[route]]` list follows the usual rule: a layer that
declares rules replaces the whole list.

## Keys

Keys have the names they have in `omni.conf`, and go through the same checks. An
unknown key is refused, with what you might have meant:

```
omni: project: settings refused: project settings:
  unknown config key "native.modle" (did you mean: native.model?)
```

| Key | |
|---|---|
| `native.model`, `native.backend`, `native.subagent_model` | what native sessions run on. `native.backend` names a backend `omni.conf` declares |
| `native.max_depth`, `native.tree_max_tokens`, `native.tree_max_minutes`, `native.tree_max_tasks` | [child sessions](../configuration-file/#child-sessions) |
| `native.max_steps`, `native.compact_at_percent`, `native.max_skills`, `native.max_skill_bytes` | what one session may use |
| `[models.<glob>]` | context window, output tokens, reasoning effort, thinking, images |
| `budget.session_max_tokens`, `budget.session_max_dollars`, `budget.day_max_tokens`, `budget.day_max_dollars`, `budget.session_max_minutes` | [budgets](../configuration-file/#budgets-and-circuit-breakers) |
| `policy` | [permission rules](../permissions/), one string each |
| `read_only` | paths sessions may read and not write |
| `sandbox.network` | whether native sessions' commands start with the network on |
| `sandbox.writable` | folders outside the project's that its sessions start able to write |
| `sandbox.env.inherit`, `sandbox.env.exclude`, `[sandbox.env.set]` | [command environment](../configuration-file/#command-environment) |
| `[mcp.<server>]` | [MCP server limits](../configuration-file/#mcp-server-limits) |
| `mode`, `[[route]]` | interception and routing. A project's rules may name a backend |
| `sharing` | explicit audiences and levels; see [sharing](#sharing-with-named-clients-and-devices) |
| `bridge`, `nudge` | the bridge and nudging, for Claude Code and Codex in the project |
| `schedule.time_zone`, `schedule.on_missed`, `schedule.expires_in`, `schedule.max_tokens_per_firing`, `schedule.max_tokens_total` | what a schedule made in the project starts with, where its own settings say nothing |

A day budget in a project is checked against the day's spending of every native
session, as the global one is. Set it lower to stop this project's sessions sooner.

`read_only` entries are relative to each of the project's folders, or absolute and
inside one of them. `sandbox.writable` entries are absolute. The home folder, `/`,
anything holding either, `~/.config`, `~/.local`, `~/.cache`, `~/Library` and omni's
own home are refused: under any of those, every startup file and tool setting would be
writable. A folder inside one of them is fine. The same refusal holds for a project's
folders and for a folder granted to write while a session runs; any of them can still be
given to read. These are matched however they are spelled: through a link, in another
case on macOS, or through `/System/Volumes/Data`. A path through `/.vol`, which names a
file by number, is refused wherever omni takes one. omni started in one of them makes no
project there. A project or session from before this rule keeps such a folder, read-only,
and says so when it starts.

### What stays global

These are refused for a project, with where they live instead:

- **Backends.** They're declared in `omni.conf`'s `[backends]`. A project picks one
  with `native.backend` or a route.
- **What only `omni.conf` may turn on:** `native.allow_real_credentials`,
  `native.first_party_servers`, `native.browser_headed`, `native.local_ocr`, `native.local_ocr_gpu`, `native.mcp_script`, `native.recorded_skills`, `sandbox.external`.
- **What a provider account shares between projects:** `native.max_inflight` and
  `native.provider_max_inflight`.
- **Peer delivery limits:** `budget.message_max_hops`,
  `budget.channel_day_max_messages`, `budget.channel_day_max_tokens`,
  `budget.wake_day_max_wakes`, `budget.wake_day_max_tokens` and
  `budget.message_max_bytes`. Messages go between sessions in different projects.
- **The daemon's own settings, audit export (`[audit]`), retention
  (`[sessions]`) and relays (`[relay]`).**
- **Per-agent keys:** `binary`, `upstream`, `redact`, `record.enabled`,
  `listen_port`, `chatgpt_routing` and `env`, in `[agents.<name>]`.

## What they can't loosen

Some keys only ever tighten, whichever layer is higher. A project can add to them
and never take away:

- **`read_only`.** A project's paths are added to the repo's. A repo's read-only
  path stays read-only, even if the project lists it in `sandbox.writable`, and a
  folder granted later is held to both lists.
- **Denied tools.** A `deny` in your own `~/.omni/policy` holds against a project's
  `allow`. In `[mcp.<server>]`, `disabled_tools` from `omni.conf` are kept and the
  project's added, `enabled_tools` can only get shorter, and a server `omni.conf`
  turned off stays off.
- **The network.** If `omni.conf` says `sandbox.network = false`, a project can't
  turn it on.

When a project value loses to a tighter one, `omni project config get` and
`omni config show` say so:

```
project settings kept tighter (these only ever tighten):
  sandbox.network: project settings of shop (prj_…) asks for true, but
    ~/.omni/omni.conf:4 keeps false
```

And none of it reaches omni's floor. Project policy rules decide ahead of yours, but
behind your organization's, and the [floor](../permissions/) still holds: a sandbox
escalation, and what a tainted session does to the world, wait for a person whatever
a rule allows. The bridge is on unless `bridge = false` turns it off, and on it is the
same safe launch as `--bridge`. Real provider credentials stay held for native sessions unless
`omni.conf` lifts that.

## Loosening asks first

A change that gives sessions more than they had asks before it's made:

```
$ omni project config set bridge false
this change loosens what sessions in the project may do:
  bridge: true → false
go ahead? [y/N]
```

That covers the bridge going on or off (off takes the taint gate away from Claude Code
and Codex), the network going on, a folder more to write, a
`read_only` path taken away, a bigger cap or none (budgets and the child-session
limits), a policy rule that allows or the removal of one that denies or asks, more
of the environment reaching commands, and an MCP server or tool turned back on.
`--yes` answers for you. Without a terminal and without `--yes`, nothing changes.

Every change is logged, loosening or not, with who made it and what it loosened:

```sh
omni project config history
```

The log is `~/.omni/projects/<id>.settings.log`, next to the record, and goes when
the project does.

## Editing, importing and exporting

```sh
omni project config edit              # in $VISUAL or $EDITOR
omni project config export shop.toml  # the settings as TOML
omni project config import shop.toml  # replace them with a file
omni project config unset budget.session_max_dollars
```

The file is TOML in `omni.conf`'s names:

```toml
bridge = true
read_only = ["vendor"]
policy = ["tool bash * ask"]

[native]
model = "claude-sonnet-5"

[budget]
session_max_dollars = 5

[sandbox]
writable = ["/Users/me/scratch"]
```

`edit` and `import` keep the file as you wrote it, comments included. `set` and
`unset` rewrite it. A write that would land on a change someone else made since you
read the settings is refused, so `edit` never overwrites another client's change.
Writes replace the record in one step.

## When changes apply

Sharing changes apply immediately. Other settings apply at the next session start. A native session that's running picks up a new
`native.model`, if its model came from the project's settings, and a new budget, at
its next turn, and logs a `project_settings_applied` notice saying so. A session
whose model you named when you started it keeps it. Claude Code and Codex keep the
flags they were launched with, the bridge and nudging included, until you relaunch
them. `omni project config` says this after every change.

## Older projects

A project made before project settings kept a model, the bridge and nudging as its
`defaults`. Those become `native.model`, `bridge` and `nudge` when omni reads the
record, and the record is rewritten in the new shape the next time it changes.
`project.update`'s `defaults` still works: it sets those three keys, and turning the
bridge on through it needs `confirm` like any other loosening. Its `bridge` reads true
unless the project turns the bridge off, and `false` there leaves the project to the
default, which is on: turn it off with `bridge = false` in the settings.

## For clients

The daemon's protocol has `project.config.get` (every effective value with its
layer: `builtin`, `global`, `repo`, `project`, `env` or `command`, and its source),
`project.config.set`, `project.config.unset`, `project.config.replace` and
`project.config.history`. A write that loosens comes back as
`confirmation_required`, with what it loosens in `data.loosened`, until it's sent
again with `confirm`. `ifRev` guards against writing over a change made since the
settings were read: a stale one gets `settings_changed`.

## Sharing with named clients and devices

Projects start private: only clients on the owner's trusted local socket can see
sessions. Sharing is an explicit list of audiences and levels, never a public link:

```toml
sharing = [
  { audience = "client:reviewer", level = "view" },
  { audience = "my-devices", level = "control" },
  { audience = "peer:work-laptop", level = "chat" },
]
```

Sharing with paired devices (`my-devices` and `peer:`) is **experimental** and not
part of the 1.0 release. The `omni peers` commands need `OMNI_EXPERIMENTAL=1`.

`client:<name>` names an enrolled local client. `my-devices` is the person's own
paired devices: each paired device marked as theirs with `omni peers mine NAME`.
Nothing else marks one, not pairing and not `omni peers allow`; pairing again
clears the mark, and a key rotation keeps it. `peer:<name>` is one of those
devices, by this device's name for it. The prefixes distinguish clients from paired
devices with the same name. Unknown names, duplicate audiences, and unknown levels
are refused.

A `peer:` entry is bound to the device's pinned key when it is added: the daemon
writes it as `key` beside the entry, and the entry reaches only the device holding
that key, or the same device after a verified key rotation (the next write moves
the entry to the new key). A device paired again under the same name has a new key
and gets nothing from the old entry; writing the list again keeps the old key, and
raising the entry is refused. An entry written without a key reaches nobody either,
and raising it is refused with a message saying so. Take the entry out and add it
again to share with the device paired now. A `key` a client writes is never taken.
A session's own list written while it inherits binds its `peer:` entries to the
devices paired now, never to keys from the project's list.

`project.config.get` returns `sharingNotes` for entries that reach nobody now, and
`session.list` returns them for the listed sessions' projects and own lists (to
the owner only); `omni session` prints them. Each has the `audience` and a
`problem`: `unkeyed`, `stale` (no longer paired under that name with that key),
`not_yours` (not marked with `omni peers mine`) or `revoked`.

Sharing with another person's peer is off for now. A `peer:` entry for a paired
device that isn't marked as the person's own may name someone else's device, and is
refused with a message saying so; mark it first if it is yours.

A paired device reaches this daemon through the relay ([remote
control](../../reference/cli/#remote-control)) as a client scoped exactly like a
named client: it lists, resolves, watches, reads and drives only the sessions shared
with it, through the same allow-list of methods and the same checks on every call
and every streamed entry, and gets no escalations, projects or daemon settings. Each
grant it uses needs both the sharing level and what its pin allows; stopping,
interrupting and compacting need the pin's `control` too. A device not marked as the
person's own matches nothing, and a device nothing is shared with sees nothing, not
even that the project exists.

Entries, approvals and strings reach a device through the same allow-list and secret
redaction as a named client (see below). The person's own device differs only in
this: it sees a session's `folders` and `model`; its messages don't taint the
session; it may answer a form; and at `control`, with the pin's `control`, it may
send a message that interrupts the turn. No client from elsewhere may answer
`allow_always` or amend policy, which are this device's configuration, and none
gets an approval token.

| Level | Session access |
|---|---|
| `view` | List, read transcripts, subscribe and watch visible sessions (`session.observe`) |
| `chat` | View access plus `session.submit` (`session.prompt`) |
| `control` | Chat access plus approvals, create, resume, fork within the project, stop, interrupt, compact, rename, cancel, revert, and kill a stuck writer (`approval.decide`, `session.manage`). Folder, network and git-write grants stay the owner's |

Sharing never grants daemon configuration, project configuration, backend or key
management, browser captures, or access to other projects. It does share the model's
own words, and those can quote a page the browser showed: see [what the browser may
do](../../sessions/browser/#what-it-may-do). An approval always
records the enrolled client's identity. A shared client's message marks the session
as peer taint, with that client as its source, before the message enters the log.
Shared clients cannot obtain a terminal approval token. The usual taint gate still
refuses approvals that need one.

The owner enrolls a local client with `client.register` on `daemon.sock`, providing
`name`. The result contains its name and a credential returned once; keep that
credential private. The client connects to `run/sharing.sock` with
`daemon.hello`'s `client.name` and `credential`. That socket always requires an
enrolled credential and never falls back to owner access. `client.revoke` ends the
client's connections and invalidates its credential; enrolled names cannot be reused.
The registry stores hashes, with enrollment and revocation audit records.

The owner socket and the omni home remain trusted OS-user resources. Sharing
credentials scope API connections; they cannot isolate arbitrary processes that
already have unrestricted access to the owner's files and socket.

`session.sharing` replaces a session's sharing list. It takes `sessionId`, `entries`,
`clientMsgId`, and optional `confirm`. An empty `entries` array hides a session;
entries can share one session of a private project. `inherit: true` with empty
entries restores project sharing. Only the local owner can change these overrides.
Overrides are events in the session log. A named client or paired device opening a session is
recorded in `sharing-audit.jsonl` beside the client registry, at most once every ten
minutes per client and session, and never on the session's own log.

Adding an audience or raising its level requires the same
`confirmation_required` / `confirm` flow as other project loosenings. Session
loosening requires confirmation too. Project history records the sharing lists
before and after each change, including revocations. Sharing changes apply
immediately: active named-client and paired-device connections and their
subscriptions close, discarding queued data; a device is told `sharing_changed`.
Reconnect to discover the current scope. Revoking, pausing or unmarking a device
cuts it off the same way. While a change to sharing is being written, entries and
roster changes for shared clients wait for it, so none goes out under the list it
replaces.

Sessions as the owner's clients see them carry `watchers`: who follows the session
through sharing now, each once, as `{kind, name}` with kind `client` (a named
client) or `device` (a paired device, by this device's name for it). `omni session`
shows them under WATCHING, and `daemon.watch` sends a change when one comes or
goes. A shared client is never told who else is watching, nor when someone starts
or stops. Lists, pagination,
subscriptions, and roster updates are scoped before they are returned. A guessed
private session ID gives the same refusal as an unknown ID.

A session is never more visible than the session that started it: a subagent of a
hidden session is hidden with it, however deep. A copy of a session that has its own
sharing list (a fork from any point, or a session started to answer a peer from its
history) starts hidden, because it holds the source's transcript, and so is any copy
until its copying is done. Share it with `session.sharing` if you mean to. A sharing
entry for a client that was revoked since is stale rather than an error: it doesn't
stop other settings being changed, and it can be removed, but an entry that adds or
raises an audience must name an enrolled client.

### What a named client sees

A named client gets transcripts by an allow-list of item kinds: messages, reasoning,
tool calls, diffs, todos, tasks, approvals and decisions, compactions, and children
and results of sessions it may see. Anything else, including MCP server and sign-in
items, grants, model calls and any kind this daemon doesn't know, is replaced with a
`sharing_entry_omitted` notice. Usage keeps token counts and cost without provider
or model names; notices keep their level and code, and their text only for turn and
session lifecycle notices. Sessions come without `folders` or `model`, and any
session ID it may not see is blank. Every string, keys included, goes through the
usual secret redaction.

A named client answers an approval once: it can't answer a form (an approval with a
`response`), say `allow_always`, or amend policy.

On `daemon.sock` a client is the owner unless it presents a `credential`; the
registry is only read for one. Client names starting with `client:` are refused
there, as that is how named clients are identified, and a name an owner's client is
connected with can't be enrolled.
