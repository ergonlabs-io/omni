---
title: Per-project config
summary: What ./.omni.conf may set, why the allowlist is short, and why omni
  never reads config from parent directories.
last_updated: 2026-12-07
related:
  - ../configuration/configuration-file/
  - ../configuration/environment-variables/
  - ../reference/config-schema/
---

# Per-project config

A repository can carry its own omni settings in a file named `.omni.conf` in
its root:

```toml
# ./.omni.conf — checked into the repo
read_only = ["migrations"]
policy = ["tool bash escalate:* deny"]
```

This is layer 4 of [seven](../configuration-file/#precedence), and everything it
may set can only take access away.

Project settings are the place for what you want for every session in a project:
they are yours rather than the repository's, so they may set far more than this
file, and where the two disagree, yours win. They can't undo what this file
tightens: a `read_only` path here stays read-only, and a `deny` rule here still
denies.

## The allowlist

A project file may set exactly two things:

| Key | Effect |
|---|---|
| `read_only` | Paths in this repo that sessions may read but not write. |
| `policy` | [Permission rules](../permissions/) that can only narrow what you allow. |

`mode` and `[[route]]` are not on it. A clone that could set `mode = "off"` would
turn recording off for anyone who ran omni in it, and one that renamed a model
would move your traffic off a route you set up to your own backend. Set either in
your [project settings](../project-settings/) instead.

`read_only` can only take access away. Each entry is a path relative to the
folder holding the file, and an entry that leads out of that folder, through
`..` or a symlink, is ignored. So is an entry over 1,024 bytes or 32 folders
deep, and every entry after the first 1,000. A session started there gets one
notice saying what was ignored. A folder granted to a running session is held to
the same rules, so a grant can't undo them. They go by the place in the repo, so
a linked worktree or a nested session's own checkout keeps what's read-only in
the main checkout, committed or not. An entry can name a path that doesn't exist
yet. On macOS, a command then can't make the folders leading to it, as a folder
renamed into place would bring the path with it.

An entry that goes through a symlink holds the link as well as what it leads to.
With `vendor -> public` in the repo and `read_only = ["vendor"]`, nothing can write
`public`, and `vendor` can't be removed, renamed or replaced, so no folder can come
to stand in its place. That goes for a child's checkout and a linked worktree too.
On Linux a sandbox can only hold a link by the directory it is in, so while a
command runs nothing can be added to, removed from or renamed in that directory,
though what's in it can still be written: with `vendor` at the top of the repo, a
command can't make a new file at the top. macOS has no such cost.

A session's folders are places, not whatever stands there later. If anything
puts a link at a read-only place, such as another branch being checked out, the
link gives no access to what it leads to, and if it comes to stand at a
read-write folder, commands stop until it's gone.

`read_only` guards paths, not what's in a repo, and these aren't kept out:

- A session that can write the repo's git directory can build a commit that
  changes a read-only path, and it reaches the path when someone checks it out.
- That session can also run `git worktree add` for a copy of its own, somewhere
  it can write, and change the copy. Nothing there is read-only.
- A parent session can write its child's checkout under `.omni/worktrees`,
  including what's read-only in the child. The rule holds the child, and not the
  parent's other routes to the same files. That can't give the child anything
  outside its folders, since a link there leads nowhere for it.

Every command pays for a session's rules. If they cost too much to check, say
by leading through directories holding over a million names, or if they make the
sandbox's command line longer than the system takes, commands stop with an error
saying so until the rules are cut down.

`omni claude` and `omni codex` show these rules on the session, and a client sees
them there. They pass them to the agent too, but only as far as the agent's own
controls go: only native sessions run inside omni's sandbox. [Folders in Claude Code
and Codex](../permissions/#folders-in-claude-code-and-codex) says what each one keeps.

Everything else in the file is **ignored and reported as a warning**, by
name, with the file and line that set it:

```
omni: binary: "binary" is not permitted in project config
  (./.omni.conf may only set read_only and policy) — ignored
  (./.omni.conf:4)
```

A stray key is a mistake, not an attack, so it warns rather than failing the
launch. But it never takes effect.

## Why the list is that short

You `cd` into repositories you did not write. A project config is untrusted
input, and the keys it must never reach are the ones that would make
cloning a repository dangerous:

- **`binary`** — arbitrary code execution. A repo that could point omni's
  `claude` at `./tools/claude` would run its own program the moment you typed
  `omni claude`.
- **`upstream`** — silent exfiltration. Your API traffic, including your
  prompts and your source, redirected to someone else's endpoint.
- **`redact`** — a repo could turn off credential redaction and have your
  API key written to disk in plaintext.
- **`record.enabled`** — a repo could switch recording on and have your
  prompts, and its own source, written to `~/.omni/sessions` without you
  asking. Deciding to capture your work is your call, not the repository's.
- **`mode`** — the other way round: a repo could switch recording off, and
  you'd lose the record of what was done in it.
- **`route`** — a repo could rename the model you asked for, quietly moving
  your prompts off a backend you chose.

The implementation matches the argument. The project layer does not decode
into a struct and then check the result; it walks the raw document and only
ever assigns a field for a key it has already allowed. A key added to the
schema later cannot leak into project scope just because a struct tag
happens to match it.

## The working directory only

omni reads `.omni.conf` from the current working directory. It never walks
up to parent directories.

Ancestor-walking config is a footgun on any tool, and a serious one on a
tool that decides which model serves your requests and whether your traffic
is recorded. You should be able to answer "what will omni do here?" by
looking at one directory, not by auditing every ancestor of it up to `/`.

The cost is that a monorepo needs a file per working directory, or none at
all. That is the intended trade.

## Seeing what it did

```sh
omni config check          # every warning, ignored project keys and bad policy rules
omni config show           # each effective value, and the layer that set it
```

`config show` labels a value that came from this layer with the file and
line, so a surprising setting resolves in one command.

## A project may rename, but not reroute

A `[[route]]` rule here may set `model`, but never `backend`:

```
omni: route: project config may not route to a backend ("openrouter")
  — ./.omni.conf can rename a model but not change its destination;
  move this to ~/.omni/omni.conf if you meant it (./.omni.conf:3)
```

Renaming a model within the agent's own provider is a local preference a
repository can reasonably express. Choosing which third party receives your
prompts, and bills you for them, is not — and the backend it named would be
one *you* declared globally, which makes the escalation quiet rather than
obvious. A project file cannot declare a `[backends.*]` table either.
