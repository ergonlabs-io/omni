---
title: MCP servers
summary: How native sessions use the servers in a project's .mcp.json, what has to
  be approved, and what a server can and can't reach.
last_updated: 2026-11-01
related:
  - ../configuration/configuration-file/
  - ../configuration/credentials/
---

# MCP servers

Native sessions use the MCP servers a project already has configured for Claude
Code. There's nothing to import: omni reads `.mcp.json` from the workspace and the
directories above it, up to the top of the repository, and the nearest definition of
a name wins.

```json
{
  "mcpServers": {
    "search": { "command": "npx", "args": ["-y", "some-mcp-server"] },
    "docs": { "type": "http", "url": "https://docs.example.com/mcp" }
  }
}
```

Servers you've set up for yourself in `~/.claude.json` count too, both the ones for
everywhere and the ones for this project. A project's definition of a name wins.

A server started with `npx` or `uvx` fetches itself on first use, so that start needs
network, which is asked for like any other. Without it the server doesn't start, and
the session is told why. Each sandbox has its own cache, so a new one fetches again.

omni speaks every revision of the protocol, from `2024-11-05` to `2026-07-28`, and
settles on one with each server. Stdio, Streamable HTTP and the older HTTP+SSE
transport all work: name `"type": "sse"`, or let omni find it from an `http` entry. A
file that can't be read costs the session its servers, says so, and nothing else
happens.

An entry can also set:

| Key | Means |
|---|---|
| `timeout` | Milliseconds one request gets. Default 5 minutes |
| `startupTimeout` | Milliseconds a server gets to start. Default 30 seconds |
| `required` | A turn stops if the server can't be used, as when its entry is wrong. It doesn't start the server: that still takes an approval |

## Tools load when they're used

Every session has one fixed `mcp` tool, whatever servers exist. Servers can come and
go without changing the tool list or the prompt prefix, so they never cost a cache
rebuild. The session's context holds server names and, once a server has started,
the names of its tools and prompts and how many resources it has. A description and
a schema reach the model only when it asks for that tool. If a server's lists change,
only those names do.

The usage on a session's log records what each server's tools take up: all of its
definitions, and what the model really received.

## What a session can use

- **Tools**, including structured output.
- **Resources**, read by URI or from a template. A session can follow one, and is told
  when it has changed.
- **Prompts.** You invoke one by starting a message with `/mcp__<server>__<prompt>`.
  What comes back is the server's text, so it reaches the model as a tool result, with
  no more authority than any other.
- **Completion**, for suggestions as a prompt or template is filled in.
- **Tasks**, the official extension for long jobs. omni follows a task to its end, for
  up to an hour.
- **Logs and progress.** A server's log goes to the session's log for you to read, and
  never to the model, from its first call on: what it logs before that goes unread.
  Progress shows while a call runs.

A model that takes images sees a server's PNG, JPEG or still GIF images, up to 3.75 MB
each and eight a call. A request holds the newest 20, and the model is told about any
it can't see. Other images, audio and binary resources are saved to a file in the
session, and the result says what they are and where.

## What a server can ask for

A server only gets to ask while it's being used, and what it asks comes to you.

**Questions.** A server can ask you to fill in a form. The request says which server
it's from, and your answer goes to that server and not to the model. omni turns away
anything that looks like it's after a secret, such as a password, token or card
number, without showing it to you, and the session's log says it did. Forms that send
you to a web page aren't offered. The desktop app draws text, number, yes-or-no,
single-choice and multiple-choice fields, in the order the server listed them and
starting from any defaults it gave. It doesn't check that a field marked as an email,
address or date looks like one.

**A model's time.** A server can ask for a model to answer something, which spends your
budget on text it chose. You see the whole prompt and approve each one. The request
has nothing of the session in it and no tools, and the answer goes to the server. It
never joins the conversation. It takes its place in line with other model requests,
at most 4,096 tokens, and it's logged as a model call with its usage.

**Folders.** A server can ask for the session's folders, and that's all it hears of.

Waiting for you doesn't count against a request's time limit.

## What needs approval

A server is someone else's code, and `.mcp.json` is a file in a repository you may
have just cloned. Opening a session runs nothing.

| What | Approval |
|---|---|
| Starting a server | Every time, showing the exact command or URL, and whether your sign-in will be used |
| Network for a stdio server | Asked for in the start, with a reason |
| Calling a tool | Every call, showing the arguments |
| Reading or following a resource, getting a prompt, completion | Each use |
| A server's question, or a model's time | Each one |

Using a server offers **always allow**, until the session next stops. If a server
changes a tool's definition, that tool is asked about again. Hints a server gives
about its tools, such as calling one read-only, change nothing here: they're the
server's word about itself.

A call that was interrupted, or that got no answer, is reported as having an unknown
outcome, and the model is told to check before running it again. omni doesn't send a
tool call again by itself, even where the protocol says a client should, because it
may have run.

## What a server can reach

A **stdio server** runs in the session's sandbox, under the same rules as a command.
It can read the session's folders and the system, write the read-write folders, and
reach no network unless that was approved, and then only the hosts a command could:
see [Network for commands](/configuration/permissions/#network-for-commands). The
paths the sandbox always keeps shut stay shut. It stops when the session does.

An **HTTP server** is reached by omni itself, outside the sandbox, so connecting is
approved as network access to that URL. Anything the model sends it leaves this
machine. Redirects aren't followed, nothing goes to any other origin even if the server
says to, and a URL has to be `https` unless the server is on this machine. It gets a
credential only if [you bound one](#credentials) to that URL.

Whatever a server sends is checked before it's read, so a malformed message costs that
server its request and nothing else.

Sessions can't change `.mcp.json`: it's one of the files the sandbox locks in every
read-write folder.

## Credentials

Nothing in `.mcp.json` can give a server a credential:

- A stdio server's environment holds only ordinary settings, such as `PATH` and the
  language, plus whatever `env` in the file sets. Nothing else in omni's environment
  reaches it.
- A placeholder in the file, such as `${GITHUB_TOKEN}`, isn't filled in, and a server
  that needs one can't be used. `${VAR:-default}` takes its default.
- A setting that looks like a credential, such as an `Authorization` header or a
  `GITHUB_TOKEN` variable, makes a server unusable, even written out in the file.
- An HTTP server gets the `headers` in the file, as written.

That's because a file in a repository must not be able to pick a secret and send it
to a URL of its choosing. Instead, you bind a credential to one server's URL
yourself, outside the repository.

A stdio server gets a secret the same way: you bind it yourself, to that server's
exact command in one project. See [Giving a stdio server a secret](#giving-a-stdio-server-a-secret).

### Signing in to an HTTP server

```sh
omni mcp login https://docs.example.com/mcp
```

omni asks the server how to sign in, then shows you the host your browser will go
to and the access it will ask for. Nothing opens until you say yes. You sign in in
your browser, and omni keeps the tokens in the system keychain, renewing them as
they run out. This is OAuth 2.1 with PKCE, as the MCP specification sets out.

For a server without OAuth, give a token. It's read from stdin, or from a prompt that
doesn't echo, never from the command line:

```sh
omni mcp token https://internal.example.com/mcp
```

```sh
omni mcp list                  # what's bound, and its state
omni mcp logout <url>          # forget it, and revoke it where that's offered
```

If an authorization server can't register omni by itself, register a client there
and pass `--client-id`. omni is a public client, so one that also needs a client secret
can't be used. Neither can a server that signs in only the `2025-03-26` way, with no
protected resource metadata: omni says it doesn't offer a sign-in. If either takes a
token, `omni mcp token` is the way in.

### How a credential is used

- **One URL.** A credential goes only to the URL it was bound to, compared after
  normalising, so `HTTPS://Docs.Example.com:443/mcp` is the same URL as
  `https://docs.example.com/mcp`. A different path, query, host or port is a
  different URL and gets nothing. So a repository that changes a server's URL loses
  the sign-in, and it can't redirect one anywhere: redirects aren't followed.
- **You approve it.** The approval to connect says your sign-in will be used for that
  server. Anything the session does there, it does as you.
- **A session never sees it.** Tokens stay in omni's daemon, outside the sandbox.
  They're kept out of the session's log, its recordings, approvals, errors, the
  model's context and omni's own logs. If a server quotes a token back, it's taken
  out of the reply.

Everything a server says during sign-in is treated as untrusted. Addresses have to be
`https` unless both ends are on this machine. Metadata has to come from the server's
own site, and has to be about that server. A server on the internet can't send omni's
requests to a private address or to this machine, and nothing can send them to a
link-local address, where cloud metadata services live. A token that says it's for
another audience isn't kept.

Tokens are renewed at the address checked when you signed in, never at one a server
names later.

Provider credentials can't be bound. A provider's URL, a provider's sign-in page or a
provider's key is refused, so this is no way around
[the rule](../configuration/configuration-file/#native-sessions-run-on-a-key-you-add)
that native sessions call a provider only with a key you added. The check knows the
common shapes of keys, and the keys this machine holds, including those you added
with `omni key add`.

### Giving a stdio server a secret

```sh
cd ~/code/my-project
omni mcp secret github GITHUB_PERSONAL_ACCESS_TOKEN
```

omni finds the server called `github` the way a session in this folder would, and
shows you the project and the exact command it runs. Nothing is read until you say
yes. The secret is read from stdin, or from a prompt that doesn't echo, never from
the command line, and kept in the system keychain. `--project <dir>` names another
folder, and `--yes` skips the question when the secret comes from a pipe.

```sh
omni mcp list                  # stdio servers' secrets are listed by name, with an ID
omni mcp unset <id> [NAME]     # forget one, or all of that server's
```

How a secret for a stdio server is used:

- **One command in one project.** It's bound to the project's ID and to every word the
  server is launched with, its `env` included. Change the command, an argument or a
  variable and it isn't given. Another repository naming the same command gets
  nothing, and a project's worktrees share its secrets.
- **A credential's name.** It goes in a variable named like a credential, with `KEY`,
  `TOKEN`, `SECRET`, `PASSWORD`, `CREDENTIAL`, `PAT` or `AUTH` in it, so it can't change
  how a program loads or runs. Names starting `LD_`, `DYLD_`, `NODE_`, `PYTHON`, `NPM_`,
  `GIT_`, `BASH_` or `OMNI_` are refused too. A value can't have spaces, control
  characters or any of `" \ < > &` in it.
- **You approve it.** The approval to start the server names the variables it will get,
  never their values. Each start asks again.
- **On stdin, inside the sandbox.** omni starts the server under a short shell that reads
  the secret from its stdin and exports it, so it's never on a command line, in the
  process list or given to the sandbox's wrapper. A command of the session's runs in
  a sandbox of its own and can't read the server's environment. As with a server whose
  entry sets `env`, the sandbox then opens the shell rather than the server's program,
  so the program has to be somewhere the session can read, such as `/usr` or `/opt`.
- **Taken out of what the server says.** Its replies, errors and dying words have the
  secret taken out before anything reads them, and the session's other tools redact
  it too. That catches a server that prints its environment. It can't catch one that
  encodes the secret on purpose: the server has it.
- **Only a program the session can't change.** A server isn't started with a secret if
  its program, a link on the way to it, a folder on `PATH` before it, or a file named
  in its arguments is somewhere the session can write. A session could otherwise
  rewrite the server to hand the secret over.

What that last check can't see is what a program loads by itself. `npx some-server`
looks for the package under the working directory first, and Python imports from it,
so a session that can write the project could put its own code there. The approval
says so. Give a secret only to a server you trust, installed outside the project, and
don't approve a start you didn't expect.

Provider credentials can't be bound here either: a provider's key, or a variable a
provider's tools read one from, is refused.

### When a server needs you

A server that wants a sign-in doesn't hang a session or make it retry. The session
sees the server as `needs sign-in`, with the command to run, and further attempts stop
there without asking you anything or reaching the server. Once you've signed in, the
next attempt works, in the same session.

The desktop app shows the same thing in the session, with a **Sign in** button. It goes
through the same steps as `omni mcp login`: you see where the sign-in goes before a
browser opens, and nothing a model does can start one.

If a tool needs more access than your sign-in gave, the call is refused with a message
saying so. Run `omni mcp login` again, and omni asks for what you already had plus what
that tool wanted. If a server keeps asking after several sign-ins, omni tells the session
that signing in again won't help.

### Where tokens and secrets are kept

| System | Keychain |
|---|---|
| macOS | The login keychain, through the `security` tool |
| Linux | The Secret Service, through `secret-tool` from libsecret |

There's no fallback to a file. On a machine with no keychain, `omni mcp login` fails and
says so.

On macOS, an item is readable only through Apple's `security` tool, so no other app
gets at it silently through the keychain API, and a session in the sandbox can't use
the tool to open the keychain, at any grant. A program of yours running outside the
sandbox could ask `security` for it without a prompt, as it could for anything that
tool stored. Tying an item to omni alone would take a signed omni, and omni's builds
aren't signed: an unsigned program's identity changes with each upgrade, and macOS
would ask you about the keychain after every one.

On Linux the Secret Service has no per-app rule: an unlocked collection is open to
any program that reaches your session bus. Commands don't. Without a grant nothing
under `/run/user` is there at all. A command approved for full access, or one with a
folder over your runtime directory, has the bus socket and systemd's own socket
covered, so it can't ask for a secret or start a program outside the sandbox that
could. omni covers the paths it can find: `$XDG_RUNTIME_DIR/bus`,
`/run/user/<uid>/bus`, and a `unix:path=` in `DBUS_SESSION_BUS_ADDRESS`. Some things
it can't cover, and with full access a command still has them:

- A bus on an abstract socket or TCP, which older setups started by `dbus-launch`
  use. Nothing in the filesystem names it. The approval for full access says so on a
  machine where omni sees one.
- What a command can do as root, through `docker.sock`, or by logging in to this
  machine again, through an SSH agent whose key is allowed in.
- A file it writes that something outside runs later. omni locks the usual ones, such
  as your shell's startup files and systemd's user units, but full access writes
  anywhere else.
- A bus that starts while the command runs. Only a socket that's there when the
  command starts is covered.

## Servers omni ships

Everything above is about servers someone else wrote. omni's own are a separate
kind, and this is how they differ:

| | A server from a file | A server omni ships |
|---|---|---|
| Named by | `.mcp.json` or `~/.claude.json` | omni's build |
| Runs | In the sandbox, or elsewhere | Outside the sandbox, started by the daemon |
| Starting one | Approved each time | Turned on by you, in `~/.omni/omni.conf` |
| Reached over | Pipes, or HTTP | A Unix socket under `~/.omni/run` |
| A call | Approved | Approved |

```toml
[native]
first_party_servers = ["omni.browser"]  # off by default
```

That setting can only go in `~/.omni/omni.conf`. A repo's `.omni.conf`, an environment
variable, `-c` and a client can't set it. A policy rule can still stop one starting,
by denying `mcp:<name>/:start`, but no rule can turn one on. Names starting `omni.`
are reserved, so an entry in a file with one of those names can't be used, whether
or not the real server is turned on.

Turning a server on isn't always enough. Browser and computer-use servers come in
levels, from practice sites on your own computer up to real websites, your sign-ins, a
hosted model driving the browser, your own Chrome and your other apps. Each level
waits until omni has the safeguards it needs, such as limits on which addresses the
browser can reach, or an independent security review. Until then a server at that
level isn't offered, and a session on a hosted model is offered none at all. No
setting changes this, `native.allow_real_credentials` included: the safeguards come
with updates to omni. `omni status` lists each level, and what it's waiting for.

Where each level stands:

| Level | Today | Waiting for |
|---|---|---|
| Practice sites on this computer | Allowed | Nothing |
| Real websites | Allowed | Nothing. Its safeguards are all in place: see below |
| Websites you're signed in to | Refused | Sign-ins kept under a key your computer holds, and the independent security review of omni's browser, as a site's cookies are as good as a password |
| A hosted model driving the browser in a native session | Refused | The independent security review of omni's browser |
| Your own Chrome, and your other apps | Refused | All of the above, and reviews and safeguards of their own |

Real websites rest on seven safeguards, and omni has all of them: your rules, taint
tracking, the gate that asks you before a tainted session acts, rules that judge each
browser step by what it could do, limits on which addresses the browser can reach,
captures kept apart and removed on time, and old session records removed on a
schedule. A page's capture goes after a week with every stored request that carried
it, even while the session is open, and session records go after 90 days: see
[Retention](../../configuration/configuration-file/#retention).

What still waits, and why:

- **Your sign-ins.** omni's browser is signed out, and the code keeps it so: each time
  it starts, its profile is emptied, so nothing a site set, a sign-in included,
  outlives it, and nobody can take it over, so `omni browser signin` and the agent's
  request to hand it to you are refused. A profile signed in to a site waits for a
  person to measure that sign-ins are kept under a key your computer holds, listed
  and removed site by site, and for the independent security review of omni's
  browser. omni records each of these as a check, with the day it closed and where
  it was done, and not as a switch.
- **A hosted model in a native session.** Until the browser review, a native session
  drives the browser only with a model on your computer, or a scripted one. A
  provider's API on a key you added with `omni key add` is a hosted model too, as is
  one `native.allow_real_credentials` lets through, any gateway, and a backend that
  sets headers. omni takes any other backend on your computer that needs no key for
  a local model, but can't tell where it sends what it gets: a local proxy may pass
  it on to a hosted model. Claude Code and
  Codex can use the browser on your own plan with `--browser`.

Each start is its own launch:

- **The file is checked.** omni's build has a hash for it. The file is hashed as it's
  copied to a private directory, the copy is what runs, and a file that doesn't match
  doesn't run.
- **The socket is out of reach of commands.** It's in the omni home, which no command
  can reach at any grant, with `escalate: full` or a folder grant over the home
  included.
- **It has a secret of its own.** The daemon makes one for each launch and passes it
  down a pipe. It isn't in an environment variable, a command line or the session's
  log, and it stops working when the server stops.
- **It stops with the session's run, and with the daemon.** That holds if the daemon
  is killed.

None of this stops another process of yours running outside any sandbox, which can
read the daemon's memory.

### The browser

`omni.browser` gives a native session a browser of its own. It reaches real websites,
signed out: public addresses on ports 80 and 443, as its proxy decides each connection.
It never reaches your own computer, a private network or a cloud's metadata address.
In a native session it works only with a model on your computer. Claude Code and Codex can use
it on your own plan: see [below](#the-browser-in-claude-code-and-codex). It drives the Chrome or Edge you have installed, in
a profile of omni's under `~/.omni/browser`, so it has none of your own sign-ins.

```toml
[native]
first_party_servers = ["omni.browser"]
browser_headed = true                   # show it in a window; off by default
```

It has seven tools: open a page, read it, find something on it, click, type, take a
screenshot, and ask you to take over. Nothing else of the browser can be reached.
Until omni allows websites you're signed in to, a request to take over is refused
before you're asked, and the browser starts from an empty profile each time.

- **Each step is judged on what it would do.** Before a click or anything else, omni
  works out the site it acts on and what it brings about, such as going to a page,
  typing, submitting a form or signing in, and your rules and omni's floor decide on
  that. Signing in, deleting and paying need you, from your own terminal. A step that
  omni can't classify is refused.
- **A step runs only on the page it was approved for.** If the page or the button
  changed while you were deciding, it doesn't happen.
- **Some things it won't do.** It doesn't type into password, card or code fields, or
  click something you can't see: it asks you to take over instead. Takeover needs
  `browser_headed` and the signed-in level, and while you have the browser, the
  session sees nothing of it. Handing it back is yours to say, from your own terminal;
  the desktop app can only say you won't. The agent's reason is shown on one line,
  cut short, with any web address shortened.
- **The browser pane is yours.** Taking the browser over, typing into it, steering it
  and reading what it showed are refused to a command a session runs, and to anything
  on a session's terminal.
- **What it reads is trimmed.** Password and card values, and text you couldn't see on
  the page, are left out before the model gets it, and a long page is cut short. Treat
  what's left as untrusted all the same: a page can still try to talk the model into
  something.
- **Every connection goes through omni.** The browser reaches the network only
  through a proxy the daemon runs for it, which answers that browser alone. The proxy
  decides each connection on its own: a redirect, a page's own requests and a service
  worker's are checked the same as the page you opened. It looks names up itself and
  connects to the address it checked, so a name can't switch to another address in
  between. Anything it can't place is refused, and a refused request gets no answer.
  It refuses your own computer (`localhost`, `127.0.0.1` and names such as
  `.local` or `.internal`), private networks, cloud metadata addresses, a name that
  resolves to any of those even once, and any port but 80 and 443.
- **Its cookies are kept under your computer's key, and not for long.** A real
  website sets cookies, so the profile's are encrypted with a key your computer
  holds. On macOS, omni runs its own Chrome for Testing for real sites, installed by
  `omni setup chrome` (about 200 MB from Google's storage, after it asks), so the
  key is the login Keychain item "Chromium Safe Storage", never your Chrome's
  "Chrome Safe Storage": a browser an agent drives never holds the key to your own
  Chrome's cookies. If that item is already there and omni didn't make it, as a
  Chromium you run would, the browser doesn't start rather than share it. Chrome for
  Testing doesn't update itself: omni warns once it is 30 days old and stops keeping
  sign-ins in it at 90, until a newer omni pins a newer one. A project browser an
  older omni kept under your Chrome's key doesn't start: clear the project's
  browser and sign in again. Practice sites still use your own Chrome, with a mock
  keychain. On Linux the key is in your keyring (Secret Service), and if no keyring
  answers on the session bus, the browser doesn't start. Until the signed-in level,
  they go the next time the browser or omni starts. Only cookies are encrypted: what
  sites keep in localStorage, IndexedDB and Cache Storage, where many keep their
  sign-in, is not. `omni browser signins` lists both by site, and `omni browser
  signout` removes both, for the site and every name under it. Chrome's password
  manager and autofill are off, so the browser keeps no passwords, addresses or
  cards of its own.
- **What the browser shows is kept apart, for a week.** A page's text, a snapshot and
  a screenshot are captures. They are kept beside the session's log in omni's home,
  where commands can't read them, never in the session's folders, and the log holds a
  note in their place. After `sessions.capture_retention_days` (7 by default) they go,
  and so do the session's stored requests, which carried them to the model, even
  while the session runs or a client follows it. The session stays: its model is told
  the page is gone and can read it again, and anything that reads one of those
  requests later is told it was removed with the page. This is the one exception to
  omni keeping every request: what a page showed isn't kept for good.
- **Addresses are kept without their data.** Wherever omni writes down an address the
  browser went to, the query string and anything after `#` are left out, as tokens and
  codes travel there. The model's own words keep what it wrote.
- **Only you see what the browser showed.** A paired phone or any other client that
  isn't you on this computer gets the steps, never the page: no captures, no
  screenshots, and every address in the session without its data. A copy of a session
  doesn't get the browser's captures either.
- **One session at a time.** Until each project gets a browser of its own, a second
  session that wants the browser is told it's busy.

### The browser in Claude Code and Codex

You can let a Claude Code or Codex session drive omni's browser too, for one launch:

```sh
omni --browser claude
omni --browser codex
```

The agent keeps its own browser tools, if it has any, and gets omni's as an MCP server
beside them. It's off unless you type `--browser`: no project setting, config file,
environment variable, repository file or model can turn it on, and a session a client
or another session starts never has it. `omni.browser` has to be in
`native.first_party_servers`, as above.

- **What pages show goes to the agent's provider.** What the browser reads, finds and
  screenshots comes back to the agent as tool results, so it's sent to Anthropic or
  OpenAI as part of the conversation, under your own plan, the same as the agent's own
  browser tools' results are. omni keeps its copy apart and deletes it on time, but it
  can't take back what the agent has sent.
- **You answer in omni, never in the agent.** Every control above holds whoever calls
  the browser. A step that needs you is put to you in omni, with what it would do,
  where and with what, and only you can say yes, with `omni approve` from a terminal of
  your own. The agent's own permission prompt never decides a step: its bypass and
  auto modes, and tools you allow by name, only let the call reach omni, where it
  waits for you. omni allows the browser's tools in the agent by name for that reason,
  so you aren't asked twice. A program the agent runs can only say no.
- **Reading a page taints the session.** After that, omni's gate holds the agent's
  commands, edits and other tools until you say yes, as with the bridge.
- **It launches the way the bridge does.** omni refuses `--browser` with permission
  checks skipped or full access, keeps interactive shells and web search off for the
  whole session, and puts its gate in front of every tool, or doesn't start. It's
  refused in a recorded session too, as a recording would keep what pages showed for
  longer than a week: add `--no-record`. `--dry-run` says whether it would be on, and
  why not.
- **With the bridge on as well,** the agent's own browser and computer-use tools are
  off, as they are for any session with the bridge, and omni's browser is the one it
  uses. Without the bridge, the agent's own browser tools stay, and once the session
  is tainted they wait for you like any other tool that reaches the network.

## Limits

- Servers are read when a session starts running, and a change to `.mcp.json` applies
  from its next run.
- A server stopped with the session starts again on next use, with a new approval.
- If omni itself crashes, a stdio server is told by its stdin closing. One that
  ignores that keeps running, inside its sandbox, until it's stopped by hand.
- Tool results longer than a command's output limit keep their start and end, and the
  whole of them goes to a file the session can read.
- A task doesn't survive a restart of omni.
- A sign-in is bound to one URL, so a server on the older SSE transport, which posts to
  a second address, can't use one.
