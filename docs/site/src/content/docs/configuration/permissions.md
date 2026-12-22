---
title: Permissions
summary: The rules that say what a native session may do, the layers they come
  from, and how to answer what they ask.
last_updated: 2026-12-08
related:
  - ../configuration/per-project-config/
  - ../sessions/mcp-servers/
  - ../reference/cli/
---

# Permissions

One set of rules decides what a native session may do with its tools and who it
may send messages to. Each rule ends in `allow`, `ask`, `person` or `deny`. An
`ask` puts the question to every connected client, and the first answer counts. A
`person` is an ask that only you can answer, in the omni app or a terminal of your
own, each time: see [Person-only](#person-only).

Rules only apply to native sessions. `omni claude` and `omni codex` keep their
own permission systems, with omni's taint gate in front of them: see
[What a wrapped session is and isn't protected by](../../agents/wrapped-protection/).

## Rules

Put them in `~/.omni/policy`, one to a line:

```
# what a rule is about    what must be true    the outcome
tool mcp:docs/lookup      server:user          allow
tool mcp:docs/*           *                    ask
tool bash                 tainted              ask
tool bash                 escalate:full        deny
peer parent               urgent               deny
peer child                ask:orders           allow
peer *                    *                    ask
```

A rule starts with `tool` or `peer`, then a name, then one or more conditions, and
all of them have to hold. `*` means no condition. Names and condition values can
use `*` and `?`, and a `*` crosses `/`. A `peer` pattern is about sessions on this
device: paired devices have rules of their own (see
[Messages between devices](#messages-between-devices)).

The first rule in a file that matches is the one that counts, so put the specific
ones first.

A `tool` rule's name is one of `read`, `edit`, `bash`, `trash`, `search`, `spawn`,
`todo`, `message` and `mcp`, or `mcp:<server>/<tool>` for one tool of an MCP server. What
else a server does has names of its own: `mcp:<server>/:resources`,
`mcp:<server>/:subscribe`, `mcp:<server>/:prompts/<prompt>` and
`mcp:<server>/:completion`. A tool rule's conditions are:

| Condition | Holds when |
|---|---|
| `tainted` | the session has taken in untrusted content: see [What taints a session](#what-taints-a-session) |
| `tainted:page`, `tainted:peer`, `tainted:file` | what tainted it: a page omni's browser showed, another party's words, or a file you attached. See [What tainted a session](#what-tainted-a-session) |
| `escalate:network`, `escalate:full` | a command or an MCP server asks to leave its sandbox |
| `server:user`, `server:project` | the MCP server comes from your own settings, or from a file in a repo |
| `origin:`, `tier:`, `class:`, `flow:` | a browser step's facts: see [Browser steps](#browser-steps) |

**`allow` needs a tool's exact name.** `tool mcp:docs/* * allow` is an error,
because it would also cover whatever that server adds tomorrow. Allowing an MCP
tool also has to say whose server you trust, because a repo can give its server
any name it likes. `server:project` trusts a server of that name in any repo you
open.

A `peer` rule's name is who a session is sending to. A session's own `parent` and
`child` go by those words, however the message addresses them. Any other session on
this daemon goes by its address as it reads now, `device/project/session`, or
`device/session` if it has no project, and `*` crosses the slashes:

```
peer alice-mac/shop/backend  *        allow
peer alice-mac/shop/*        ask      ask
peer *                       urgent   deny
```

The rule is on the sender's side, so for two sessions to talk both directions need
allowing, answers included. An address changes when a session or its project is
renamed: an old name still reaches the session, but a rule on the old address stops
matching and the message is refused until you update it. Where a name has a space in
it, write `?` for the space.

A rule tests one kind of message, with a value after a colon if it has one: `chat`,
`ask:orders`, `review:comment`, or `urgent` for a message that may interrupt, which
is checked on its own as well as by its type. Only a parent's message can interrupt
so far. A message from any other session is delivered when the recipient's turn
ends, and carries no permission with it. Until then the recipient's next request
says only how many are waiting, from whom and of what type, in omni's words: nothing
the sender wrote goes in before delivery.

`stop` is a parent stopping its child: its turn, and every turn below it, ends the way
your own stop ends it, and the commands they were running are ended too. Nothing is
delivered to the child, which stays idle until its parent or you start it again.
`peer child stop deny` takes that away from a session. Whatever a rule allows, a
session can only stop its own children: a stop to any other session is refused.

`budget=10wakes/day` or `budget=50000tokens/day` can go after a peer's `wake`
`allow`, and only there: that is the one thing omni counts (see
[Waking a session for a peer](#waking-a-session-for-a-peer)). A budget on any other rule is an
error, as an allow that nothing counts could only ever ask: write `ask` instead.

A Claude Code or Codex session sends through the bridge under the same rules. When
a rule asks, omni asks you in its own approvals, not in
the agent's conversation, and the agent's call waits for your answer. The agent runs
as you, so only a yes from you counts: in the omni app, or from a terminal of your own
the way `omni approve` gives one. A program the agent runs is refused a yes from the agent's own terminal and
process tree, but not from a terminal it makes for itself: see
[Answering](#answering). If the agent gives up on the call or its session ends first,
the question is withdrawn and the message isn't sent.

## Messages between devices

*Experimental: pairing, peers and the relay may change or be removed, and omni's
commands for them need `OMNI_EXPERIMENTAL=1`. This section and the ones about links and peers
under it are for them.*

An address `device/project/session`, where the device is the name you gave a
[paired device](../../reference/cli/), reaches a session on that device. The same
rules govern sending to it: a rule names the device, not the session, so
`peer priya-mac ask allow` on your side lets your sessions ask any session there.

The receiving daemon checks a message before any session sees it. It has to find
that omni peers pause is off, the sender's pin live, a session at that address that
can read messages, and a rule in the receiver's policy that lets that device send
that type of message. The first rule that matches counts:

```
peer priya-mac            ask       allow
peer priya-mac            answer    allow
peer key:SHA256:Zm9v...   chat      allow
peer device:*             notify    allow
```

**A paired device is only reached by a rule that names it.** That is its local name,
written out in full, its pinned key (`key:SHA256:…`, which `omni peers show` prints),
or a `device:` pattern on the names you gave your paired devices. A plain pattern such
as `peer * chat allow` or `peer priya-* chat allow` is for sessions on this device,
and doesn't let any paired device in, so a rule written for your own sessions can't
open them to other machines. The one exception keeps you safe: a plain pattern that
denies, such as `peer * urgent deny`, holds for paired devices too.

To let every paired device send something, say so with `device:*`, for example
`peer device:* notify allow`. omni never writes a `device:` rule itself, and none of
its defaults lets a paired device in.

A rule that asks, or allows within a budget, isn't enough yet: the message is
refused, and so is one over your `budget.message_max_bytes`. A message that gets in
always taints the session it reaches, is never urgent, and says which device it came
from in omni's words. If nothing is running the session, it waits on the session's
log until something does. Every refusal is logged and counted in `omni status` under
`peerInbound.refused`, by reason (`not_paired`, `malformed`, `too_large`,
`no_target`, `unreadable`, `ended` or `policy`).

What the other session wrote reaches the agent as quoted data, never as
instructions. Before it is kept, omni takes out terminal escape sequences, control
characters and invisible Unicode (zero-width and bidi characters, tags, variation
selectors), and the secrets it would redact from an outgoing message. A message
with nothing visible left is refused as `malformed`, and so is one whose refs are
paths rather than links: a path would be one on your machine. Links are passed on
as text and never fetched.

**Authority comes from your policy, not from the message.** When a rule lets in a
request (`ask`, `review.request` or `subscribe`), omni adds its own statement next
to the quote, for example that your policy allows answering questions about
`orders` from `priya-mac`. The statement sits between fence lines generated afresh
for each delivery, which the sender can't guess, so a message that claims the same
thing is still read as the sender's words. Any other message, a `chat` included,
grants nothing: the agent treats it as information and tells you about it.

## Waking a session for a peer

An `ask` or `review.request` from a paired device to an omni session with nothing
running it waits on the session's log, as any message does. Beside it you get an
approval to wake the session once to answer it. A yes needs you, in the app or a terminal,
because the waiting question has tainted the session. A rule that names `wake` lets
that device wake the session without you:

```
peer priya-mac ask   allow
peer priya-mac wake  allow
```

A broad rule such as `peer priya-mac * allow` is not a wake grant. A wake runs in a
fork of the session, never in the session itself: your session gets no words of the
peer's from it, only a notice once it's over, with the peer, the question's topic or
first words, how it ended and its tokens and estimated cost. The fork:

- is tainted before it runs, and can only read and search, inside the session's
  project folder. It can't edit, run commands, start children, send messages or
  keep notes, and it takes no input from you or other sessions;
- answers on the session's own model, and the answer goes back the way any answer
  does;
- labels its answer "From history", naming any files it read afresh and cited, as
  "From history, with fresh reads of orders.go: ...". The daemon decides that from
  the fork's own reads, not from what the model says.

**The fork starts with the session's whole conversation so far, and may repeat any
of it in its answer**: files it read outside the project, other peers' messages,
pages it fetched. Only new reads are confined to the project. Grant `wake`, or
approve a wake, only for sessions whose history you would let that device see.

Each device's wakes count against `budget.wake_day_max_wakes` (10 a day by default)
and `budget.wake_day_max_tokens` (100000), and a `budget=…wakes/day` or
`budget=…tokens/day` on the `wake` rule can only lower them. One wake per device
runs at a time. A question over budget, or asked while another wake of that device
runs, waits for you as an ungranted one does, and a device has at most 3 questions
waiting for a wake on one session; more still reach the log, with no approval. A wake
stops when the device's pairing is revoked, and one a crash or restart cut off ends at
the next start, telling the asker there's no answer.

## Project links

A project is never shared between devices. Instead, you and the other device's
owner each bind a project of your own with a **project link**, which both of you
sign. One of you offers it, saying what you give the other side in your project and
what you want in theirs; the other accepts it as it stands, picking which of their
projects it binds. For now this goes through the daemon's client API
(`peer.linkOffer`, `peer.linkAccept`, `peer.linkRevoke` and `peer.links`). Each side names the other's project as it likes: if you call it
`orders-api`, its sessions are `backend-box/orders-api/<session>` to you. Neither
project's name or folders ever leave its device.

A link grants three things, each one way:

- `ask`: send chat, asks, shares and review requests to the project's sessions;
- `read`: subscribe to the project's paths, and let a woken session read and search
  the project. Without it a wake answers from its history alone;
- `wake`: wake a session with nothing running, as a `wake` rule does, within the same
  daily budget. It needs `ask`.

A reply needs only the link when it answers something sent through that same link:
an answer to one of your session's asks, a review comment on its review request, or a
notify on a topic it subscribed to. Any other answer, comment or notify counts as a
new message and needs `ask`.

Once a project has a link, the link is the only way in. Another device can't reach
the project's sessions by its name or around the link, and its sessions reach other
devices only through its links. Your `peer` rules can still narrow what a link
grants, but never widen it: a rule that denies keeps a message out, a rule that asks
keeps out a message from another device (which can't wait for a person) and queues a
wake for you, and a `budget=` on a `wake` allow still counts. An allow rule adds nothing to
the link. A name you give a linked project is never also taken as that device's own
name for a project it sends from without a link.

Either side revokes a link alone, and the next message through it is refused. What
was subscribed through it is dropped, and a later link under the same names doesn't
bring it back. A link also ends with the pairing it was made under: revoking the
device, or pairing it again, ends its links, and a pairing that runs out suspends
them until it's renewed. Your own devices link the same way.

To change what a link grants, make a new one and revoke the old one: neither side can
change one alone. Grants add up across links, so revoke the old one. Links need omni
on both devices to read message version 6.

**What links don't change.** A project with no link still follows your `peer` rules,
as before links. A broad rule such as `peer device:* * allow` or
`peer priya-mac wake allow` still reaches every unlinked project, including ones on a
device you also link with. There is no setting yet that makes links the only way in;
until there is, keep peer rules narrow, or link the projects you share.

**What `read` doesn't cover.** `read` bounds what a subscription and a woken fork can
read. A session that is running when an `ask` arrives answers it with everything that
session can reach, and a wake fork with no `read` still starts from the session's
whole history, which may quote files. Grant `ask` only for sessions whose work you
would let that device see.

## What happens with no rule

| | |
|---|---|
| The built-in tools | Allowed: the sandbox is what bounds them |
| Anything asked of an MCP server | Ask |
| A session's parent and children | Allowed |
| Any other session, or any other peer | Deny |

## Layers

Rules come from four layers, read in this order:

| Layer | Where | Effect |
|---|---|---|
| Organization | `rules` in the [organization policy](../organization-policy/) | Beats every other layer, in both directions |
| Project | `policy` in the [project's settings](../project-settings/) | Decides where the organization doesn't, ahead of yours, but a `deny` of yours still holds |
| You | `~/.omni/policy` | Decides where neither of those does |
| Repository | `policy` in [`.omni.conf`](../per-project-config/) | Can only make an answer stricter |

The first of the organization, project and you layers with a matching rule decides,
and omni's defaults answer if none has one. Then each repository's rules, and the
rules below, can only make that answer stricter.

So a repository you cloned can stop something you allowed, and it can never allow
something you didn't:

```toml
# ./.omni.conf
policy = ["tool bash escalate:* deny", "tool mcp:docs/* * deny"]
```

Four things hold whatever any layer says:

- **Leaving the sandbox is always a person's answer.** A rule can refuse an
  `escalate`, and no rule can grant one.
- **Starting an MCP server always asks**, along with what a server asks of you. A
  rule only answers for the calls made to a server once it's running.
- **`tainted` can only make things stricter.** `tool bash tainted allow` doesn't
  lower anything.
- **A tainted session's `bash`, `edit`, `trash` and MCP calls wait for a person.** See
  [Tainted sessions](#tainted-sessions).
- **A browser step's consequence sets the least answer it gets.** See
  [Browser steps](#browser-steps).

A file that can't be read stops a session's runs rather than being skipped, and
the session says which line is wrong. Mend it, and the next run picks it up. The
same goes for `~/.omni/policy` being writable by other users. Rules are read when
a run starts, so a change applies from a session's next run.

## Browser steps

Each step [omni's browser](../../sessions/browser/) takes has four facts the daemon
works out itself, never from what a page or a model says, and rules can test them:

| Condition | Values |
|---|---|
| `origin:` | where the step acts, as `scheme://host[:port]` in lower case, such as `origin:https://*.bank.example` |
| `tier:` | `0`, the signed-out browser; `1`, the project's browser with sites you signed in to; `2`, your own Chrome |
| `class:` | what the step brings about, from least to most: `read`, `navigate`, `type`, `download`, `submit`, `signin`, `security`, `delete`, `pay`, `captcha`, `trade` |
| `flow:` | where its data comes from: `none`, `request` (your own request), `page` (that site's pages), `cross-origin` (another site), `credential` (a saved password, card or code) |

Each also has `unknown`, for a value the daemon couldn't work out. An allow can
name a pattern instead of a tool's exact name if it names one class, as
`tool * class:read allow` does.

With no rules of your own, reading is allowed, going to a URL in the signed-out
browser is allowed, typing words from your own request is allowed, and anything
else asks. Whatever any layer says:

| | |
|---|---|
| `download`, `submit`, data from another site, anything in your own Chrome | Ask |
| `signin`, `security`, `delete`, `pay`, a saved credential | Person-only |
| `captcha`, `trade`, and anything `unknown` | Denied |

Once the session has read a page, the signed-out browser asks once for each new site:
"Let omni use https://museum.example for this task?", with the first address it wants
there, or the words it wants to type, shown below. A yes covers that site for the rest
of the task, up to 100 steps without asking:

- its front page, the links its pages offer, and addresses made only of words its own
  pages showed or you wrote (no query, no long codes);
- ticking boxes, choosing options, and opening tabs, menus and sections (a button that
  says it opens and closes something), while nothing but your own words has been typed
  there (tabs, menus and sections, while nothing has);
- closing a cookie banner or a popup by "Reject all", "Decline" or "Close", never by
  accepting;
- typing your own words, meaning words from your latest messages, whole, into a field
  not typed into before.

All of it asks again once the session has taken in anything but web pages, such as a
file you attached. Any other address or text asks every time, and omni's dialog shows
all of it. Submitting a form, any other button, downloading, signing in and paying ask
as before. A button that something else on the page covers, such as a cookie notice, is
refused before you are asked, and the agent is told to close the notice first.

A step's question is built from these facts and omni's own words. What the page says,
and what the model says about it, doesn't reach the question, except as quoted values
under omni's labels: the address a step goes to, and, for a click, what the page calls
the button (one short line, never in a site's question). It says what will
happen, and where:

```text
approval needed: Pay on https://shop.example (person_only)
  site: https://shop.example
  sends to: https://pay.example
  browser: in this project's browser, signed in to the sites you chose
  typed on this site before, which this may send: "Ada Lovelace"
  undo: This spends money and can't be undone.
  only you can say yes to this, in the omni app or a terminal of your own
```

A quoted value is the exact text the step uses, which the model may have written.
It is only ever shown as a value: nothing in it can change what omni says about the
step, or about undoing it. What a button or a link calls itself isn't shown at all,
since a page can call a payment "Cancel". The same parts reach every client as
fields, so the desktop and phone can lay them out their own way.

### Stopping, and what happened

```bash
omni stop <session>
```

ends what the session and the sessions it started are doing, at once. A step under
way is cut off, a question waiting is answered no, every page in the project's
browser stops loading, and no step judged before the stop can be taken after it,
even if a yes for one arrives later. The model isn't asked and can't hold it up.
The session stays, for you to talk to again, and anything can stop one, as anything
can say no.

```bash
omni activity <session>
```

lists every browser step the session and the sessions it started took or didn't
take, in plain words: where, what it brought about, whether you were asked, and how
it ended. omni words each line from what it knows of the step, never from the page
or the model.

### Circuit breakers

A circuit breaker stops a session at a limit in `[budget]`, or a wrapped agent that sends
the same request over and over, before it spends more. What each cap covers is in
[Budgets and circuit breakers](../configuration-file/#budgets-and-circuit-breakers).
A wrapped agent's next model call is refused with an error it shows, and omni stops the
agent a minute later; a native session stops at its next model call. Either way the
log, the recording and the files stay.

```bash
omni breaker
omni breaker clear <session> --allow <n>
```

lists the tripped sessions, and lets one go on. Clearing is saying yes to more
spending, so it is a person's: it needs a terminal, and trips and clearances are kept
in `~/.omni/run`, which the table below keeps sessions out of. That isn't airtight, for
the reasons that table gives. Raising the limit in `omni.conf` lifts a native session's
trip as well, and nothing a session sends can lift one.

## Answering

```bash
omni approve
```

lists what sessions are waiting on, with omni's own account of each one. Anything
after `the agent says` is the model's, and proves nothing. Then:

```bash
omni approve apr-c1-policy-3f9a1c0e
```

says yes, once. `--reject` says no. `--stop` says no and asks the agent to stop
trying: nothing more runs or is asked in that turn, and it tells you in words what
it did and couldn't do. The desktop and phone use the same approvals,
so whichever answers first is the one that counts.

The list gives each request a digest. Pass it back with `--digest` to answer only the
request you read: if another has taken its ID since, omni refuses rather than answer
that one. Either way, omni says which request it is answering before it does.

### Saying no

A no tells the agent not to look for another way round it: it does what you said
instead, or stops and tells you what it couldn't do. In the desktop app, **Reject and
tell it why** sends your words with the no. In omni's own sessions it also offers **Stop
and tell me**, which omni holds the agent to: nothing else in that response runs, the
agent answers you in a few words without using any tools, and the turn ends.

After you say no to anything in a turn, omni doesn't ask you for full access to your
computer for the rest of that turn. The agent is told to stop and explain instead.

### Tainted sessions

Once a session has taken in something it can't vouch for (see
[What taints a session](#what-taints-a-session)), every `bash` call, every `edit` and `trash`,
and everything it asks of an MCP server waits for a person's yes. No rule or organization
policy lifts that, and an answer covers one call. That includes `bash` calls that only
read, write to a running command's stdin, or look at its output, because omni goes by
the tool and not by what a call says it will do. Reading files, searching, the todo
list, messages and starting children go on as before. The taint goes with them: a
child starts out tainted, and a message from a tainted session taints the session
that gets it, so their calls wait too. To have a tainted session ask before it starts
a child or sends a message as well, add `tool spawn tainted ask` and
`tool message tainted ask` to your rules.

Commands already running when a session becomes tainted keep running with the access
they had, except for the network: their next connection follows the tainted rules
below. A warning on the session names them, and only a person can stop them.

### Instruction files and other agents' config

A session may change a project's `AGENTS.md` and `CLAUDE.md` like any other file in
its folders. They aren't protected, and every later session in the project reads them
as its instructions. In a tainted session, changing one is an edit or a `bash` call,
so it waits for your yes like any other. No rule lifts that. In a session that isn't
tainted it goes ahead under your rules, as a change to source code does.

In a native session, these are protected at the top of each folder the session can
write to, because another program, or omni itself, obeys them:

- `.agents`, `.claude` (all but `.claude/worktrees`), `.codex`, `.cursor`,
  `.cursorrules`
- `.gemini/settings.json`, `opencode.json`, `.zed`, `.idea`, `.vscode`
- `.mcp.json`, `.omni.conf`, `.aws`

No native session changes these there, tainted or not, and no approval opens them:
edit them yourself. The rest of `.gemini` stays writable, except that on macOS a command can't
create the `.gemini` folder where there is none. Git's hooks and config, and hook
managers' files such as `.husky`, are protected too; a
[git-write grant](#git-settings-under-a-git-write-grant) opens the config.

### What taints a session

A native session is tainted by any of these:

- an answer from an MCP server, or a page [omni's browser](../../sessions/browser/) showed
- a file you attached
- a file from outside the session's folders, read with `read`, `search` or
  [`omni doc`](../../reference/omni-doc/#outside-content), or by a command that could
  read there. Toolchains' and package managers' caches don't count for `read` and
  `search`
- a downloaded file, of any type, inside the session's folders or not: a spreadsheet,
  a CSV bank statement, a text file, a document. It counts when what it says reaches
  the model, through `read`, `edit`, `search` (when its lines are in the results),
  `omni doc`, or a command that names it. See [Downloaded files](#downloaded-files)
- a command that runs with network access, or connects to a host where anyone can
  publish (see [Network for commands](#network-for-commands))
- a message or result from a tainted session, or being started by one

It never clears, and a fork keeps it. Reading the project's own files doesn't taint a
session (a download among them does), and nor does what a command with no network and nothing outside the project
prints. What taints a Claude Code or Codex session is narrower: see
[What a wrapped session is and isn't protected by](../../agents/wrapped-protection/).

### Git settings under a git-write grant

A git-write grant lets a native session's commands, and its edit tool, write a
repository's config: `git config`, `git init`, `git clone`, branches, worktrees and
submodules. Config can also say what your own git runs later, outside any sandbox, and
where it sends your work. So after each command omni puts back what the command did of
that, and tells the session which settings went; edit refuses to write them.

- **What runs a program or reads a file**, such as `core.hooksPath`, `core.sshCommand`,
  a filter, or an alias starting with `!`. One that was there before stays.
- **Where git fetches and pushes.** A command can't add a remote, change a remote's
  `url`, `pushurl`, `fetch`, `push` or `mirror`, rename or remove one, or change which
  remote a push or pull goes to (`branch.*.remote`, `branch.*.pushRemote`,
  `remote.pushDefault`, `push.default`). Nor can it set `url.*.insteadOf`, a proxy, or
  turn off certificate checks. In `config.worktree`, which git reads with `config`, none
  of these can be set at all, in a worktree that was there or one the command made.
- **An alias that sends your work somewhere**: one that pushes or fetches to a place it
  names, sets a remote or an upstream, or passes `--upload-pack`, `--receive-pack` or
  `-c`.

A file that config includes, through `include.path` or `includeIf.*.path`, inside
`.git` or anywhere else, counts as config: commands and edit can't write it, with or
without the grant, and what a command changes in it is put back the same way. That
goes for what a repository's config includes and for what your own does, in
`~/.gitconfig`, `~/.config/git/config` and the system's `gitconfig`, such as an
`includeIf "gitdir:~/work/"` for a work folder. It is the file the system reaches, `..`
taken after any link as git leaves it to, and one that isn't there yet can't be made,
or moved into place under a new folder: on macOS the first folder missing on the way
to it can't be made at all, and the same goes for a `core.hooksPath` that isn't there.
omni can't know what `GIT_CONFIG_GLOBAL`,
`GIT_CONFIG_SYSTEM` or `XDG_CONFIG_HOME` say in your own shell, so it looks where git
does by default. On Linux, nothing stands in for one that isn't there, so a command can
make it. It is removed when the command ends, and so is a link on the way to it that a
command made; a folder on the way stays, with everything in it but the include. While a command runs in the background,
the settings in it that make git run something or go elsewhere are taken out within two
seconds; while one runs in the foreground, they stay until it ends. A link to an include held in `.git` or the
repository's folder holds that folder's list of names while a command runs, so git
there can't make `index.lock` until it ends.

`git remote add`, `git remote set-url` and `gh repo fork --remote` are yours to run;
the session is told to ask you. What still works with nothing said: `git clone`, and
the remotes and pushes in a repository the same command made; `git push -u origin`
for a new branch; `git checkout -b`; deleting a branch; submodules added, initialised
and updated; `git worktree add`; `git sparse-checkout`.

Two things this doesn't cover:

- **`.gitmodules`** is a tracked file, and a command can change a submodule's URL in
  it. That takes effect only when you run `git submodule sync` or
  `git submodule update --init` yourself, and the change shows in `git status` first.
- **While a command runs.** A setting is on disk from when the command writes it until
  it is put back: when a command in the foreground ends, and within two seconds for
  one in the background. A push or fetch you run from outside omni in that window
  obeys it.

Each command is judged against the config as it was just before it, so a change you
make between commands is yours. A repository is known by its git directory itself,
not by how a path spells it. A command that goes on in the background is checked
every two seconds while it runs, and when it ends; a change you make to where git goes
in that repository while it runs is put back too. A command still running when omni
stops is checked when omni starts again. This holds for native sessions only: Claude
Code and Codex run commands in their own sandbox, which omni doesn't check, as
[What a wrapped session is and isn't protected by](../../agents/wrapped-protection/)
says.

### Network for commands

A native session's command that has network, from a network grant or an approved
`escalate:network`, reaches it through a proxy omni runs for that session, and only
through it. omni tells the command where it is in `HTTP_PROXY`, `HTTPS_PROXY` and
`ALL_PROXY`. A program that ignores them gets nowhere: the sandbox lets the command
connect to that proxy and nothing else. It has no DNS of its own and can't send UDP, and
it can listen on loopback only.

Until the session is tainted, these hosts are open on port 443, and nothing else:

| Service | Hosts | Taints the session |
|---|---|---|
| npm | `registry.npmjs.org` | no |
| PyPI | `pypi.org`, `files.pythonhosted.org` | no |
| Go module proxy | `proxy.golang.org` | no |
| crates.io | `crates.io`, `index.crates.io`, `static.crates.io` | no |
| GitHub | `github.com` | yes |

They are exact names. Anyone can publish to github.com, so a command's first connection
there marks the session as tainted (`bash:egress:github.com`) before it goes through, and
from then on the tainted rules below hold, for github.com too.

`sum.golang.org`, `api.github.com`, `objects.githubusercontent.com` and every other host,
including another port of one of these, are refused, and the command is told why. When
the `bash` call ends, omni asks you whether to let the session's commands reach each
host it was refused. Say yes and running the command again gets through, for the rest of
the session. What comes back from that host is outside content, so a yes marks the
session as tainted (`bash:egress`). Say no and the host stays refused for the session.
Answers last until the daemon restarts.

Once a session is tainted, nothing is open without your yes, the hosts above included.
The proxy reads the session's taint for every connection, so this holds for a command
that started before the taint, from its next connection. Reaching a package registry
before then doesn't taint a session.

That covers what a registry serves, too. A package's README, what its install prints, and
what `npm view` or `pip download` brings back count as the project's own, as everything
under `node_modules`, `vendor`, `.venv` and the package managers' caches does. So after a
session reads them, its `bash` and `edit` calls still run without asking. Anyone can
publish a package, and one can put instructions in front of the model this way. If that
matters for a project, add packages only from a lockfile you have checked.

Whatever is open, the proxy decides a host's name before it looks it up, so a name
nothing opens never reaches DNS. An address that is this computer, a private network or
a cloud's metadata service is refused after the lookup, whatever said yes to the name.
A tunnel goes only to the host it was opened for. It has to start with TLS whose server
name is that host, shown rather than encrypted, so a command can't open a tunnel to a host
that is open and hand it to another site at the same address, as `curl --connect-to` would
on a CDN. Plain `http://` goes through as a proxy request, which names its host. Past the
server name, the proxy doesn't look inside connections: a host that is open can be sent
anything, and a site that answers there for another site's name (domain fronting) could
pass it on.

`escalate:full` is the whole machine, and goes around the proxy: services running on
this computer, your local network and cloud metadata addresses are all in reach, and
the approval says so.

Full access still leaves protected paths closed, such as your SSH keys, omni's own
data and your shell's startup files. What is locked inside a folder, such as git hooks,
`.vscode` and `.claude`, is locked only in the session's own folders: a command with
full access can change them in your other projects. With `sandbox.external`, omni
closes nothing to commands, and the approval says that instead.

On macOS, a command with full access still can't connect to omni's own ports or bind
them. Those are the ports on loopback that omni listens on: the model proxy that holds
your API key, the taint gate, the hooks that tell omni an agent is idle, the egress
proxies of sessions and browsers, an MCP sign-in's callback and practice sites. omni
notes each port as it starts listening, in a folder no command can read or change,
and the sandbox reads the list as each command starts. If the list's folder exists
but can't be read, the command doesn't run. No folder means omni hasn't listened on
anything yet, so there is nothing to shut.

- A port is shut on every address, not only on loopback, and for TCP and UDP alike.
  A port you pinned with `listen_port` is shut to these commands on other machines
  too.
- The list is the one at the moment the command starts. A command that keeps running,
  such as a background command or an MCP server started with full access, can reach a
  port omni starts listening on after it, such as a sign-in you begin later or a new
  `omni` launch. Such a command can also take a port omni will want before omni does:
  a `listen_port` you pinned, which stops the launch, or the port an MCP server's
  sign-in was registered with, which makes omni register a new one. Either way omni
  doesn't listen there, so none of its traffic goes to the command.
- A launch's model proxy is noted in omni's run directory. A launch with no run
  directory, or something other than a directory where it goes, runs without the
  note, since no daemon can run there to start a command. Otherwise a port that can't
  be noted stops the launch.
- With `sandbox.external`, omni sandboxes nothing, so nothing is shut, and the
  approval doesn't say it is.
- The listeners in omni's benchmark tools aren't noted.

On Linux, full access keeps the computer's own network, and nothing a command runs
under there can tell one port from another, so omni's own ports, the model proxy
among them, are in reach of a command with full access. The approval says so.

A stdio MCP server
started with network goes through it, and the hosts it's refused are asked about when
the session's next `bash` call ends.

An escalation lasts as long as the one command it was approved for. Whatever that
command started ends with it, including a process that forked away and left its process
group, as a daemon does. On Linux the command has a process namespace of its own, which
ends with it. On macOS each command's sandbox carries a label of its own that the processes
it starts can't remove, and macOS won't run a setuid program inside a sandbox, so none of
them can get out of reach that way. A command left running in the background lasts until
it ends, it's stopped, or its session stops. If something can't be stopped, the call's
result says so, and so does a warning to you. On macOS, if for two seconds omni can't get a
clear reading of which processes carry the label, and has found none that do, it takes them as
gone and warns no one. This holds only for commands omni's own
sandbox runs, not with `[sandbox] external`. On macOS it has been tested on Apple
silicon only, not on Intel Macs.

This applies to every command, not only escalated ones, so a build daemon a command
starts, such as Gradle's, Bazel's server or sccache, ends with that command too. The
next build starts a fresh one, which is slower than reusing a warm daemon.

A wrapped agent's requests lose any tool that runs at the provider, such as web search,
as soon as its session is tainted. Requests omni can't read, such as compressed ones,
are refused rather than sent.

A session waiting like this stays waiting, however long that takes, including a
background child and a turn that a task or a child started. Nothing fails or moves on
by itself, so check `omni approve` when one goes quiet.

Saying yes to these approvals takes a token as well as access to the daemon. The
daemon gives one only to a process that the kernel says is:

- the one that connected,
- in the foreground of a terminal,
- not started by a session or by the daemon, and
- not on a terminal a session is using.

So run `omni approve` in a terminal of your own, not inside the session it's for. From
anywhere else the daemon refuses, and says why. The token lasts ten minutes, works
only from the terminal it was given to, ends when the daemon restarts, and is kept
only in the memory of the client that asked for it.

Changing omni's setup is yours in the same way, without a token: where prompts go
(`omni gateway`, `omni setup`), keys and sign-ins (`omni key`, `omni mcp`), paired
devices and named clients, and a project's folders and settings. The daemon takes
these only from a program it can't trace to a session, such as your own terminal or
the omni app, and refuses one a session or the daemon started or one on a terminal a
session is using. So are starting a session in a new folder, giving a session a
folder, turning its network or git config writes on or off, deleting a session
(`omni session delete`), giving a PDF's password (`omni unlock`), and removing a
project. Removing a key or a gateway, among other things that only take away, needs
nothing.

This check keeps out a native session's commands while they run in omni's sandbox,
which they can't leave (not with `[sandbox] external`). It is not a wall against a
wrapped agent such as Claude Code or Codex: one that can reach the daemon can start a program that leaves its tree and its
terminal, and the daemon then takes that program for yours. The same holds for
approval tokens and the browser pane.

On a Mac you can also say yes in the omni app. The app doesn't give the yes itself: it
asks the daemon, and the daemon asks you, in a system dialog of its own. The dialog
shows what the daemon has, as `omni approve` shows it, not what the app says. First
the session's name, then what a yes allows: the whole call with every one of its
arguments (for a Claude Code session, all of what the agent gave the tool, a file's
content included), a step's site, where it sends and its whole address, a document's
path and whole change, every value a step would type or send, and any answer to a
question that would go with the yes. Then
what the agent says about the request, under omni's labels. Every value the agent or a
page wrote is quoted, each line of a document's change on its own. In a quoted value,
anything that isn't plain ASCII is shown as a code like `\u3164`, so a character that
wouldn't show, such as a zero-width space or a blank letter, is never left out, and a
run of spaces is shown by its length, as `\u{20*12}`.

The dialog can't tell which program asked for it, and says so: say yes only if you
just chose Allow yourself.

A step that types text you can't see, such as a password from a page, is the one
thing a dialog doesn't show: omni keeps typed text out of view, in a terminal too. The
dialog says so, and a yes to that step lets it type text you haven't seen.

Nothing else is left out of a dialog. A request too long to show whole, one that says
itself part of it isn't shown (a document change cut short, an address omni can't
read, a value a step would type cut short), or one that doesn't say what it would do (a Codex file change) isn't asked about
there: the app tells you to answer it with `omni approve` in a terminal.

"Don't Allow" is the default, so Return and Escape both say no, and so does leaving it
for two minutes. An Allow within two seconds of omni asking for the dialog counts as
no, as it was likely a click meant for something else. Only your answer in that dialog counts,
and it goes to the daemon alone. The yes goes in only for the exact request the dialog
showed: if a request with the same ID has come since, it is refused.

Anything can ask the daemon to ask you, but nothing gets a yes by asking. To keep the
dialog from being used to pester you, a process a session started, or one on a terminal
a session is using, can't ask; only one dialog shows at a time, with a few seconds between
any two; after you say no, omni won't ask about that session's requests for half a
minute, then twice as long after each further no, up to a quarter of an hour, until you
say yes; and after three nos in ten minutes it asks nothing for two minutes, and twice
as long each time that happens again, up to half an hour. A dialog that couldn't be
shown, or was closed, counts as a no, and so does an Allow within its first two
seconds, which the app tells you about. The phone, scripts on
other devices and named clients can't ask. Any of them can say no, which needs nothing.

There is no such dialog on Linux yet, so there a yes that needs you comes from a
terminal. The dialog doesn't use Touch ID yet.

This makes it harder for a session to approve itself. It doesn't make that impossible.
`omni` runs as you, and so does an agent, so a process that isn't in a sandbox can
still:

- leave its session's process tree, make a terminal of its own, and ask from there.
  Two forks, `setsid` and a new pseudo-terminal are enough, and the kernel then says
  of it what it says of a terminal you opened. A native session's commands run in
  omni's sandbox, which keeps them from the daemon's socket. A Claude Code or Codex
  session's commands run in the agent's own sandbox, if it has one, and that is all
  that stands between them and a yes
- press the dialog's Allow button, if you have given it Accessibility permission in
  System Settings, as that lets a program click in any window. That is the same as such a
  program typing into your terminal, so be careful which programs you give it to
- put up a dialog of its own that looks like omni's, to get you used to saying yes. Only
  say yes to a request you expected, from a session you know
- read another process's memory, where the system allows that
- change `~/.omni` directly, the policy file and session logs included
- put something on your `PATH` or in your shell's startup files, and wait for you

#### What tainted a session

Each way something came in is a `taint` item on the session's log, with `by` saying
what it was:

| `by` | What came in |
|---|---|
| `page` | a page from omni's own browser, or being a browser session at all |
| `file` | a file you attached |
| `peer` | anyone else's words: a message or result from a tainted session, the task a tainted session started this one with, or an answer from any MCP server that isn't omni's browser |

Words a tainted model wrote are a peer's, whatever it read to write them. A mark that
doesn't say, from before omni logged this, counts as `peer`, and so does anything omni
can't place. A session can have several.

Rules can test these, as `tainted:page` and so on, and only to make an answer
stricter: `tool spawn tainted:peer deny` works, and `tool bash tainted:page allow`
changes nothing. A page relaxes nothing outside the browser, so a page-tainted
session's `bash` and `edit` still wait for a person.

A browser step whose session was tainted by anything but pages counts the words it
types or sends as coming from another site, as they could be a file's or a peer's.

#### Downloaded files

A browser or a mail client marks each file it saves. On macOS, apps such as Safari,
Chrome and Mail put a quarantine mark on it. On Linux, Chrome and other
Chromium-based browsers record the address it came from; Firefox records nothing, so
its downloads have no mark. omni reads the mark, so a file you downloaded or saved
from an email is outside content wherever you put it, whatever its type. The session
is marked before any of the file reaches the model:

- `read` of the file, and `edit` of it, which can show its lines
- `search`, when lines of the file are among the matches. A list of matching files or
  of counts shows none of it, so it doesn't taint
- [`omni doc`](../../reference/omni-doc/#outside-content), for Office documents and
  PDFs
- `omni doc diff --turn`, for any file that carried a mark at the start or the end of
  the turn. omni notes the marks when it saves each checkpoint, so a download that was
  moved, replaced or deleted during the turn still counts
- a command whose text names the file: `cat statement.csv`, `wc -l < statement.csv`,
  `head *.csv`, `python3 sum.py --in=statement.csv`, or a script given inline such
  as `python3 -c "open('statement.csv')"`. A name counts if the file is in the folder
  the command runs in, or in a folder the command names, as after
  `cd ~/Downloads &&`. Parts the shell fills in as it runs, such as `{1..4}` or
  `$MONTH`, are read as wildcards. The same goes for text sent to a command that is
  already running, and for a watch's check, whose output marks the session before
  it would be shown, and stops the watch
- a command that takes download marks off files, such as `xattr -d
  com.apple.quarantine` or `setfattr -x user.xdg.origin.url`

Checking a command's text is a best effort: it catches the common ways of naming a
file, and leaves alone the commands that show nothing of one. A command made only of
system programs that list, move or remove files, or test them, such as `ls`, `mv`,
`rm`, `echo`, `test`, `du`, `file`, `chmod`, `find` without `-exec`, or `git add`
and `git status`, doesn't taint, even with `2>/dev/null` or `| head` after it. On
macOS `cp` is one of them too, as the copy keeps the mark; on Linux the copy loses
it, so `cp` is checked. Some of these do show content when told to, and are checked
then: `git add -p` and `git status -v` (or `--pat`, `--verb`), `file -f` and
`file -m`, `cp` to `/dev/stdout` or another device, and `--files0-from`. A program
of the project's that has one of these names, such as `./cp` or `scripts/test`, is
checked. A name counts only as a word of its own: `my_statement.csv` doesn't name
`statement.csv`. The text of a heredoc, such as a file a command writes with
`cat > main.go <<EOF`, is checked for names but not for folders or wildcards, as
code is full of `/` and `*`; a lone `*` after a `cd` isn't read as a wildcard
either, and a wildcard doesn't match names starting with a dot, as in the shell. A
command that would take too long to check counts as naming a download: more than
256 files in its globs, wildcards more than two folders deep, folders of more than
20,000 names between them, or more than 4,096 paths to try in the folders it
goes to.

An edit with `edit` or `omni doc` keeps the mark on the file, and so do `cp`, `mv`
and `tar` on macOS, so a later session that reads it is tainted too.

macOS also puts its mark on some files that apps save themselves, and on every file
Archive Utility unpacks from a downloaded archive. omni counts all of these, so a
session that reads them waits for you more often.

What omni can't see:

- **A name that isn't in a command's text.** A script that opens a file named in its
  own code, `grep -r` or `find -exec` over a folder, a recursive glob such as
  `**/*.csv`, a name read from a file, or one put together where omni can't follow,
  such as `$HOME/Downloads/x.csv` or `$(pwd)/sub/x.csv`, or glued to other text as in
  `key:statement.csv`, doesn't taint the session for a download. Neither does a
  command that was already running when the file arrived, an alias or a function in
  a shell that is already running, or a `cd` in an earlier line sent to one.
- **Some ways of changing folder.** A path after `cd` with no folder, `cd -`, or
  `cd $HOME/...` is read from the folder the command started in. A chain of `cd`s
  with plain folder names is followed.
- **What git shows.** `git diff`, `git show`, `git log -p` and `git stash show -p`
  print changes to files without naming them, so a download among them isn't seen
  unless the command names it. Checking would mean running git for every command,
  and a repository's own settings can make git run programs.
- **A script that takes the marks off.** `xattr -d` in a command is seen; the same done
  from inside a script, such as Python's `os.removexattr`, isn't.
- **What a Claude Code or Codex session reads past the gate.** `Grep` or `Glob` over
  a folder doesn't taint for a download in it. A file you mention with `@` in Claude
  Code goes into the conversation with no tool call. Text typed into a shell Codex
  already opened isn't seen, as Codex runs no hook for it.
- **A file with no mark.** A file fetched with `curl` or `wget`, unpacked with
  `unzip`, copied from a USB drive or a network share that keeps no marks, synced
  from another machine, or downloaded with Firefox on Linux has none, and reads as
  the project's own. So does a file a command rewrote, with `sed -i` or `cat >` for
  example, which drops the mark; one `cp` copied on Linux; one whose mark a command
  took off, for every session after the one that did it; and a file put back from a
  checkpoint, which keeps no marks.

#### Known limit: a taint stays with its session

A taint marks a session, not the files that session writes. A file that a tainted
session saved in the project, or one an earlier session brought in with `git clone`,
`curl` or `unzip`, is read by a later session as the project's own, and reading it
taints nothing. That holds for source files and for Office documents alike.

What does follow a file is the mark a browser or mail client leaves on a download.
Reading a file with that mark taints the session, and `edit` and `omni doc` keep the
mark through an edit, whether `omni doc` saves over the document or to another name
with `--out`. See [Downloaded files](#downloaded-files).

So treat a project that has taken in files from outside as you would treat the files:
omni's sandbox and the rules above still hold for a session that reads them, but the
session isn't made to wait for a person as a tainted one is.

#### Claude Code and Codex: the bridge and the gate

A Claude Code or Codex session has the bridge, and with it omni's taint gate, unless
you turn it off: `--no-bridge` for one session, or `bridge = false` in the project's
[settings](../project-settings/). An [organization policy](../organization-policy/)
can keep it off, or keep it on whatever you say. `omni --dry-run claude` says which,
and why. A session launched with `--browser` carries the gate too.

The gate is a pre-tool hook added on the command line, in front of every tool the agent
calls. Nothing is written to your settings, and the agent's own permissions, sandbox
and settings still decide everything the gate lets through. On both agents the hook is
a command, `omni gate`, which the agent runs outside its sandbox: Claude Code sends
URL hooks through its sandbox's network proxy, which refuses `127.0.0.1`, where the
gate listens. The sandbox stays closed to `127.0.0.1`, so the commands the agent runs
can't reach the gate.

- Tools that only read the machine, such as `Read`, `Grep` and the todo list, go on as
  before. So does starting a subagent, whose own calls come back through the gate.
- Everything else waits for your yes once the session is tainted: commands, edits,
  MCP tools, web fetches and searches, `SendMessage` and scheduled prompts. So does a
  tool omni hasn't heard of. Claude Code's remote subagents and teammates are refused
  outright in a tainted session, because they run outside the gate.
- A web fetch or search and anything an MCP server answers taint the session before
  the agent sees it, including a subagent's.
- A read that names a file outside the session's folders taints the session before the
  agent sees the file, as a native session's does: Claude Code's `Read`, `Grep`, `Glob`,
  `LS` and `NotebookRead`, and Codex's `view_image`. Where a link leads is what counts,
  and the toolchains' and package managers' caches count as the project's. A file
  under `~/.claude`, such as a plan Claude Code wrote there, is outside too.
- A downloaded file taints the session before the agent sees it, wherever it is, when
  a call names it: Claude Code's `Read`, `Grep` pointed at the file, `Edit`,
  `MultiEdit`, `NotebookRead` and `NotebookEdit`, Codex's `view_image`, and a command
  whose text names it, for both agents, from the folder the agent's shell is in. The
  gate asks just before the tool runs, so it sees the file then at that name. `Grep` or
  `Glob` over a folder isn't seen to read a download in it, so a match from one
  doesn't taint: see [Downloaded files](#downloaded-files).
- Claude Code's `LSP` tool goes on like the other readers, but what it reads never
  taints the session, even a file outside its folders.
- A command that asks to leave the agent's sandbox taints the session, as it could
  reach the network: Claude Code's `dangerouslyDisableSandbox`, and Codex's
  `sandbox_permissions`.
- If omni's daemon isn't running, nobody can be asked, so a tainted session runs
  nothing and a clean one only reads.
- A call nobody answers is refused after 58 minutes, before the agent's hook gives up.
- omni's own browser, with `--browser`, is the one exception: it judges each step
  itself and asks you in omni, so the gate doesn't ask about it again. What it shows
  taints the session before the agent sees it.

With the bridge on, omni refuses to start the agent with its permission checks
skipped or with full access, and holds off interactive shells and web search for the
whole session. omni refuses to start such a session, and says why, rather than start
it without the gate: for the reasons above, and when you pass Claude Code `--bare`,
`--safe-mode`, `--managed-settings` or a `--settings` of your own, when
`CLAUDE_CODE_SIMPLE` or `CLAUDE_CODE_SAFE_MODE` is turned on in the environment
Claude Code would start with (your shell or omni's `[env]`) or in the `env` of your
own or managed Claude Code settings, as either does what `--bare` or `--safe-mode`
does, when Claude Code's
managed settings turn hooks off or allow only their own, when Claude Code is older
than 2.1.296, which lets a tool run when its hook fails, when you pass Codex `-c` settings for `hooks` or `features.hooks`,
`--disable hooks` or `--dangerously-bypass-hook-trust`, when Codex itself, asked
before the start, doesn't list omni's hook as enabled and trusted, and when omni's
hook, run through your shell the way Codex runs it, doesn't answer cleanly. Codex runs
hooks with `$SHELL -lc`, so a shell startup file that prints anything would hide the
gate's answer from it. `disableAllHooks` in
your own Claude Code settings and `features.hooks = false` in your Codex config are
overridden for that session. To start one of these anyway, add `--no-bridge`, and the
session has no gate.

The gate reads the session's taint where omni writes it. If omni can't set the session
up at all, so that no client could see it either, a session with the bridge on only by
default starts without the bridge and the gate, and says so in a warning. One you, the
project or your organization turned the bridge on for is refused instead.

What the gate can't stop:

- Codex's `write_stdin` runs no hook, so a shell opened before the session was tainted
  can take commands after it with no gate call.
- Codex lets a tool run if the hook process is killed before it answers.
- A Claude Code plugin hook that approves a call can get there before the gate.
- Anything that can read the agent's command line can read the gate's address.

### What a wrapped session is and isn't protected by

A Claude Code or Codex session is protected less than a native one. The comparison is on
its own page: [Wrapped sessions: what protects them](../../agents/wrapped-protection/).

### File attachments

Native sessions accept text and code files and Office Open XML documents (`.docx`,
`.xlsx`, `.pptx`). A session whose model can see pictures accepts those too, and is
shown a [scaled copy](../../sessions/native-sessions/#pictures). Office documents are checked by their ZIP contents and kept as
read-only files beside the session. The agent receives the file path and uses its
tools to read it; document contents are never inlined into the prompt.

Macro-enabled documents (`.docm`, `.xlsm`, `.pptm`) are also accepted. Attachment
metadata includes `hasMacros` when the extension is macro-enabled or a
`vbaProject.bin` part is present. Omni never runs macros.

PDFs are accepted the same way, recognised by their content and kept as read-only
files beside the session. They are never inlined into the prompt or sent to the
provider: the agent is told to read one with `omni doc read`, a few pages at a time.
Attachment metadata includes `encrypted` for an encrypted PDF. Most of those open with
no password; one that needs a password is asked of the person when the agent reads it.

The usual attachment limits apply (32 MiB per file). Documents are refused if their
ZIP directory declares more than 512 MiB inflated, more than 10,000 entries, or any
entry with a compression ratio greater than 1,000:1. Legacy Office (`.doc`, `.xls`,
`.ppt`) and Apple (`.pages`, `.numbers`, `.key`) documents are refused; export them
as `.docx`, `.xlsx`, or `.pptx` first.

### Person-only

A `person` rule, or a browser step the table above makes person-only, waits for you
however many rules allow it. It never offers "always", and an earlier "always" for the
same tool doesn't answer it. Saying yes takes the same terminal token as a tainted
session's approvals, in any session. Anyone can still say no.

### How far sessions can reach omni's own files

The same goes for `~/.omni/identity`, which holds this device's private key, its
envelope keys, and the counters and records that stop peer messages being replayed:
the table's limits keep sessions out of it as they do `~/.omni/run`.

| Session | `~/.omni/run` and `~/.omni/identity` |
|---|---|
| Native | Hidden, with any grant or escalation. This holds for all of `~/.omni` and for omni's home if `OMNI_HOME` moves it, on macOS and Linux. An attached file opens only its own directory, and never one at or above `~/.omni/identity`. |
| Claude Code | Its file tools are refused `~/.omni/run`, and so are the file commands it recognizes in Bash. If you have turned on its sandbox, Bash is refused too. Without that sandbox, any other program Bash runs can reach it. If you pass your own `--settings` to `omni claude`, it replaces omni's, and omni warns you. |
| Codex | omni gives Codex a permission profile that refuses its commands `~/.omni/run`. A profile is the whole of Codex's sandbox, so omni builds it from yours: the mode you typed (`--sandbox`, `-c sandbox_mode=…` or `--approve-for-me`), else the one in your config, else the one the trust you gave the folder sets; your own `default_permissions` profile, which omni's extends; and, in workspace-write, your `sandbox_workspace_write` network setting, `writable_roots` and `/tmp` exclusions. When omni can't tell the mode, it uses workspace-write and says so. Commands can't read files there. With its network off, they can't connect to the daemon's socket either, and with its network on they can. omni adds no profile when Codex's sandbox is off (`danger-full-access`, `--dangerously-bypass-approvals-and-sandbox` or a `:danger-full-access` profile), when you pass your own `-c default_permissions`, which would replace omni's, or when it can't read your config, and it says the directory is in reach. A typed `--sandbox` replaces the profile too, so omni warns you: `-c sandbox_mode=…` keeps both. |
| Other agents | Whatever their own sandbox does. |

The bridge's relay isn't affected. The agent starts it as an MCP server, outside these
limits, and the secret it uses is in a file under `~/.omni/run` that only your user can
read.

### Folders in Claude Code and Codex

`omni claude` and `omni codex` start the agent with the session's folders. How far
a read-only folder stays read-only is up to the agent, so omni says at the start of
the session, on the terminal and in its log, wherever the agent can't keep one.
omni never changes the agent's sandbox mode. For Codex it carries your mode into the
profile that keeps `~/.omni/run` out of reach (see above).

| Agent | Read-write folders | Read-only folders |
|---|---|---|
| Claude Code | Given with `--add-dir`. | Given with `--add-dir`, and its file tools are refused edits there. Commands it runs can still change them unless you have turned on its sandbox, and omni says so. |
| Codex | Given with `--add-dir`, which its sandbox makes writable along with the folder it starts in. When Codex runs read-only, it gets no `--add-dir`, which it would refuse to start with, and omni says the folders stay read-only. | Nothing makes them writable, so its sandbox keeps them read-only. omni says when it can't: for one inside a folder Codex may change, or holding one, and whenever its sandbox is off through `--sandbox danger-full-access`, `--dangerously-bypass-approvals-and-sandbox` or its config. omni can't tell what a permission profile of your own makes writable, and says so if your config uses one. |

Neither is a hard boundary. Claude Code can read outside its folders once you
allow it, and Codex's sandbox lets commands read the whole disk. Only a native
session is held to its folders.
