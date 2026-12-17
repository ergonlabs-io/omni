<div align="center">

# omni

### An AI assistant that works on your own files, and asks you before anything risky.

[![CI](https://github.com/ergonlabs-io/omni/actions/workflows/ci.yml/badge.svg)](https://github.com/ergonlabs-io/omni/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/github/go-mod/go-version/ergonlabs-io/omni)](go.mod)
![Platform: macOS and Linux](https://img.shields.io/badge/platform-macOS%20%7C%20Linux-lightgrey.svg)

</div>

omni is an AI assistant that runs on your computer. You point it at a folder and
say what you want done, in plain words. It reads and edits the files there:
spreadsheets, CSV files, PDFs, Word documents and PowerPoint decks. And it stops
to ask you before it does anything risky.

It uses an AI model from Anthropic or OpenAI, on an API key of your own. You pay
the provider for what you use. From the command line, `omni report` shows what
each task cost in dollars. The desktop app doesn't show spending yet.

## What you can ask it

- **Reconcile a bank statement.** "Match the bank CSV in this folder against the
  ledger spreadsheet, and list every line that doesn't match. Don't change either
  file."
- **Pull totals out of invoices.** "Read the invoice PDFs in this folder and add a
  sheet to invoices.xlsx with each one's supplier, date, number and total."
- **Compare two versions of a contract.** "What changed between contract-v1.docx
  and contract-v2.docx? List it clause by clause, in plain words."
- **Tidy a folder.** "Suggest clearer names and subfolders for the files here.
  Show me the plan before you move anything, and don't delete anything."
- **Update a budget.** "In budget.xlsx, add a column for next year at 5% growth,
  and keep the formulas."

## Why you can trust it with real work

- **It works on your computer, but it isn't private from your AI provider.**
  Your files stay where they are, and nothing goes through a service of ours.
  What the assistant reads for a task is sent to the provider you chose,
  Anthropic or OpenAI, on your own key. What they keep, and for how long, is in
  their own terms: [Anthropic](https://privacy.anthropic.com/),
  [OpenAI](https://openai.com/enterprise-privacy/).
- **Its commands run in a sandbox.** They can change files only in the folders
  you gave it, and they have no network unless you allow it. It asks you before it
  steps outside.
- **After it reads something from outside, you decide.** Once it has read a web
  page, a file you attached, a file from outside its folders, a downloaded Word,
  Excel, PowerPoint or PDF file, or an answer from a connected service such as
  email, it can't change a file or run a command until you say yes. That yes has
  to come from you, not from a program on your computer: the app shows you a
  line to paste into Terminal.
- **Office edits are checked, and can be put back.** After it changes a Word,
  Excel or PowerPoint file, omni checks that the file still opens, that formulas
  still calculate, and that nothing else in it was lost. You can put back the
  files a turn changed.
- **Costs are in real money, with limits you set.** omni counts what each task
  cost in dollars, and `omni report` shows it from the command line. There is no
  limit until you set one: set a daily limit in dollars first, and omni stops
  work when it is reached.

## Get started

**On a Mac, use the desktop app.** It works on Apple silicon and Intel Macs.

1. Download the `.dmg` from
   the newest **omni app** release on
   [omni's releases page](https://github.com/ergonlabs-io/omni/releases),
   open it, and drag omni to **Applications**.
2. Open omni from Applications. The app isn't signed by Apple yet, so the first
   time macOS won't open it. Click **Done**, then go to **System Settings >
   Privacy & Security**, scroll down, and click **Open Anyway** beside omni.
3. In omni, open **Settings > API providers** and add an Anthropic or OpenAI API
   key. Then set a daily spending limit in dollars when the app offers it: there
   is none until you do.
4. Choose **New session**, pick a folder, and say what you want done. The first
   screen has examples to start from.

The [first task guide](docs/site/src/content/docs/getting-started/first-task.md)
walks through one from start to finish.

**On Linux, use the command line.** There is no desktop app for Linux, and no
Windows version. See [Install the command line](#install-the-command-line).

## What 1.0 doesn't do

- **The browser is limited.** omni has a browser of its own for public websites,
  and it asks you before signing in, deleting or paying. In 1.0, omni's own
  assistant can use it only with a model that runs on your computer, or through
  Claude Code or Codex. It can't sign in to websites for you.
- **Schedules need an awake Mac.** A task you schedule runs only while your Mac is
  awake and omni is running, and after a restart you turn it on again. See
  [Schedules](docs/site/src/content/docs/sessions/schedules.md).
- **The desktop app doesn't show what tasks cost.** `omni report` does, from the
  command line.
- **The desktop app is for macOS only**, and you update it by hand.

## Learn more

- [Documentation](docs/site/src/content/docs/index.mdx): start here.
- [Documents](docs/site/src/content/docs/sessions/documents.md): what omni does
  with Word, Excel, PowerPoint and PDF files.
- [Permissions](docs/site/src/content/docs/configuration/permissions.md): what
  it may do without asking.
- [Receipts and limits](docs/site/src/content/docs/reference/receipts.md): what
  it cost, and how to cap it.

---

## For developers

The rest of this page is for people who use the command line, or who want omni
around the coding agents they already run.

Under the desktop app, omni is a local daemon and a command line. It runs two
kinds of session:

- **Wrapped sessions.** [Claude Code](https://claude.com/claude-code) or
  [Codex](https://openai.com/codex/), on your own sign-in, in your terminal as
  usual, with their model traffic going through a proxy on your machine.
- **Native sessions.** omni's own agent loop, on your own Anthropic or OpenAI
  API key or a gateway, running its commands in a sandbox.

```sh
omni claude             # Claude Code, through omni
omni --record claude    # same, and keep what crossed the wire
omni chat --new         # a native session in this directory
omni session           # what is running, and what ran
```

### What you get

- **One place for every session.** The daemon lists them, and you can follow one
  from another terminal (`omni attach`), ask it something (`omni ask`), stop it,
  or schedule a prompt for later.
- **Sessions that work together.** Sessions on one machine can message each
  other, ask questions and start child sessions. Claude Code and Codex get this
  through the bridge, which is on by default and puts omni's taint gate in front
  of their tools. `--no-bridge` or the project's `bridge = false` turns it off.
- **Approvals that reach a person.** A native session asks before it steps
  outside its sandbox, and once it has read something untrusted, before it acts
  on the outside world. `omni approve` lists and answers. A yes to such a
  session has to come from a terminal of your own.
- **Undo.** `omni revert` puts back the files a native session changed.
- **Office documents.** Sessions read and edit Word, Excel and PowerPoint files,
  and read PDFs, with `omni doc`. After a turn that changes an Office file, omni
  checks that it still opens and that nothing outside the edit changed.
- **A browser.** `--browser` lets a wrapped agent drive omni's browser on public
  websites, signed out, with the steps that matter asked of you. A native
  session gets it too, on a hosted model or one on your computer. Signing agents
  in to sites is not enabled in this build.
- **Costs and limits.** `omni report` shows spend and prompt cache misses.
  Spending caps you set, and loop detection, stop a session that runs away.
- **The wire, if you want it.** Record every request and response byte for byte,
  or route a model name to another model or provider.

## How a wrapped session works

```
your terminal ──PTY──▶ claude ──HTTP──▶ omni ──HTTPS──▶ api.anthropic.com
                                          │              or a routed backend
                                          └─ recorded if you asked, then forwarded
```

The terminal path is a byte pipe that omni never interprets. The network path is
one environment variable, scoped to one child process: no CA, no root, no system
changes. Arguments after the agent name are passed to it untouched, and its exit
code becomes omni's. Credential headers are replaced with `[REDACTED]` before
anything is written to disk.

## Install the command line

```sh
curl -fsSL https://raw.githubusercontent.com/ergonlabs-io/omni/main/install.sh | sh
```

Downloads the release for your platform, verifies it against the release
`checksums.txt`, installs to `~/.local/bin`, and runs `omni init` to create the
`~/.omni` tree. macOS and Linux, amd64 and arm64. Releases are not signed; the
checksums are what you verify them by.

omni itself is one binary. Two features need more, which `omni setup` downloads
after asking: the document engine and the browser driver, both on a pinned Node
runtime, each file checked against a hash compiled into omni. On Linux, native
sessions run their commands under [bubblewrap](https://github.com/containers/bubblewrap)
(`bwrap`), which your distribution packages.

The desktop app for macOS is in [desktop/](desktop/), released as `desktop-v*` tags
beside the command line's `v*` tags, and carries its own daemon: you don't need this
to use it. Linux gets the command line.

<details>
<summary>Installer options</summary>

```sh
sh install.sh --dir /usr/local/bin      # somewhere else (OMNI_INSTALL_DIR)
sh install.sh --version v1.0.0          # pin a release (OMNI_VERSION)
sh install.sh --no-init                 # binary only; run `omni init` later
```

| Flag | Environment | Meaning |
|---|---|---|
| `--version <tag>` | `OMNI_VERSION` | Release to install. Default: latest. |
| `--dir <path>` | `OMNI_INSTALL_DIR` | Install location. Default `~/.local/bin`. |
| `--no-init` | `OMNI_NO_INIT=1` | Skip creating `~/.omni`. |
| | `OMNI_HOME` | Relocate the config tree. |
| | `GITHUB_TOKEN` | Authenticate the release lookup. |

The installer is POSIX `sh` on purpose: it runs before anything is installed.
It verifies a SHA-256 checksum before installing and refuses to continue if the
release publishes none.

</details>

<details>
<summary>Build from source</summary>

Needs Go 1.26+.

```sh
git clone https://github.com/ergonlabs-io/omni.git
cd omni
make build          # -> bin/omni
make install        # -> $PREFIX/bin/omni (default /usr/local)
```

</details>

## Quick start (command line)

**1. Set up `~/.omni`.**

```sh
omni init
```

Creates the config tree. It is idempotent and never rewrites a file that
already exists, so anything you edit stays edited.

**2. Look before you launch.**

```sh
omni --dry-run claude
```

Prints the binary it resolved, the environment it would inject, and every
effective config value **with the file and line that set it**. Launches
nothing, binds nothing.

**3. Run your agent.**

```sh
omni claude
```

Claude Code, as it always behaves, with its model calls passing through omni.
The daemon starts in the background if it isn't running. Add `--record` to keep the traffic:

```sh
omni --record claude
```

Recording is off unless you ask for it, because a recording is your prompts —
and the source and secrets they carry — written to disk.

> [!TIP]
> Everything after the agent name belongs to the agent, verbatim. That means
> `omni claude --help` prints *Claude Code's* help — use `omni --help` for
> omni's. `omni run <agent>` is the always-unambiguous form.

**4. Or start a native session.**

```sh
omni key add anthropic   # or openai; asks at the terminal, keeps it in your OS keychain
omni models              # what it can run on
omni chat --new          # talk to it, in this directory
omni approve             # in another terminal, if it is waiting on you
```

`omni status` says whether a session would run and what omni keeps. `omni setup`
installs the document engine and the browser driver.

## Recorded sessions

omni keeps its sessions under `~/.omni/sessions`, and the daemon deletes ones
nothing has written to for 90 days (`sessions.retention_days`).

Recording is opt-in: `omni --record <agent>`, or `record.enabled = true` in
config. When it is on, you get one directory per session, named for when it
started and which agent ran:

```
~/.omni/sessions/2026-08-31T09-14-02-claude/
├── recording.json
├── exchanges.jsonl
├── usage.jsonl
├── 001.response.sse
├── ...
├── requests/main.delta
├── log/
└── meta.json
```

`exchanges.jsonl` is the index: one JSON line per request and per response, in
the order they happened, carrying method, URL, status, headers, time-to-first-byte,
and where the body is. Bodies are kept verbatim rather than reformatted or escaped —
a prettified copy answers a different question than the one you will be asking, and
a byte-identical copy is what makes a session replayable. Responses live in their
own files, and the extension is chosen from `Content-Type`, so streams and
non-streams are distinguishable without opening them.

Every request repeats the whole conversation, so requests are stored as deltas
against an earlier request, one file per thread under `requests/`, which keeps a
long session's size proportional to its length. The index's `body_ref` names a
record, which rebuilds byte for byte. `usage.jsonl` has one line per model
call: tokens by class, model and latency. `recording.json` carries the agent, omni
version, timings, exchange count, and a token summary. `log/` and `meta.json` are
the session log, with one `model_call` item per call that refers to those bodies.
Older recordings, with `NNN.request.json` files and the summary in `meta.json`,
stay readable.

```sh
jq -r 'select(.type=="response") | "\(.seq) \(.status) \(.ttfb_ms)ms"' exchanges.jsonl
```

> [!NOTE]
> Recorded sessions can contain source code and credentials from your working
> directory. Redaction covers credential *headers*; it does not sanitize
> request bodies. Treat `~/.omni/sessions` as sensitive.

## Configuration

TOML, at `~/.omni/omni.conf` — one file holding global defaults, backends,
and per-agent settings. A per-project `.omni.conf` adds a restricted
repo-local layer. Six precedence layers, and `omni config show` reports which
one won for every value.

```toml
# ~/.omni/omni.conf
[defaults]
mode   = "record"       # off | record — intercept and route
record.enabled = false  # write sessions to disk; off by default
redact = true           # strip Authorization / x-api-key / *-api-key
```

That is the whole of `[defaults]`. Anything omni cannot actually do yet has
no key: a setting exists here only if something reads it.

```sh
omni config show --agent claude   # effective values + provenance
omni config check                 # validate; non-zero on error
omni config path                  # where omni thinks its home is
```

### Routing a model somewhere else

Writing a rule turns routing on; there is no mode to remember. Rules are an
ordered list, first match wins; `match` is a glob against the model the agent
asked for. A rule sends
the request to a `backend`, renames the model in place with `model`, or both.
Anything unmatched goes to the agent's own upstream, untouched.

```toml
# ~/.omni/omni.conf — one file; backends are global, rules are per-agent
[backends.openrouter]
base_url    = "https://openrouter.ai/api"   # origin + prefix only; omni appends /v1/messages
api_key_env = "OPENROUTER_API_KEY"          # the name; never the key itself
api_style   = "anthropic"
model       = "minimax/minimax-m3:free"

[[agents.claude.route]]
match   = "claude-haiku-4-5*"               # alias and dated id, one rule
backend = "openrouter"

[[agents.claude.route]]
match = "claude-opus-*"
model = "claude-sonnet-5"                   # same provider, cheaper model
```

Rules are ordered because globs overlap, and a TOML table has no defined
iteration order — a map of patterns would resolve differently from run to
run. `omni config check` rejects a rule naming an unknown backend, warns
about one an earlier rule already covers, and warns when a `base_url`
already ends in the path the agent is going to send.

That last one is worth knowing before you hit it. omni forwards by
appending the agent's own request path to `base_url`, so the URL every
provider prints in its own docs — `https://openrouter.ai/api/v1` — is one
segment too long here and makes omni request `/api/v1/v1/messages`. The 404
that comes back is the provider's HTML website, not its API, so the agent
reports it as something unrelated: Claude Code calls it a missing model.
Give `base_url` the origin and any prefix, and let omni add the rest.

omni routes; it does not translate. A backend must speak the agent's own wire
format, so `api_style` is checked against the agent's and a mismatch is
rejected at load rather than forwarded and hoped over — point `base_url` at a
translating gateway if you need one.

`api_key_env` names a variable, never a key: omni resolves it from its own
environment and then from `~/.omni/credentials`, a `0600` file of
`NAME=value` lines that is the one place in the tree a key may be written
down. A credential-shaped value anywhere in config is refused at load. The
choice between the two decides who else sees the key — a variable you export
is inherited by the agent omni launches; one kept in the credentials file is
used by omni alone.

Before a request leaves for a backend, the agent's credential headers are
replaced with the backend's own — `Authorization`, `x-api-key`, `X-Auth-Token`
and the rest of those families, the same predicate the recorder redacts by —
and credentials in the query string are dropped. Those are the only things omni
removes; `anthropic-beta`, `anthropic-version`, client
telemetry and everything else are forwarded verbatim, because omni does not
get to decide which headers a backend wants. That replacement is made **by
host, not by name**: credentials are forwarded only when the backend resolves
to the same host the agent would have reached anyway, so a backend called
`anthropic` that points somewhere else cannot talk omni into leaking a token
there.

Codex routes too, within the OpenAI wire format — but omni cannot steer it by
environment the way it steers Claude Code, because Codex does not follow
`OPENAI_BASE_URL` for its model calls. Pin omni's port with `listen_port`, then
point Codex at it once in `~/.codex/config.toml`:

```toml
[model_providers.omni]
base_url = "http://127.0.0.1:8787"   # matches listen_port
env_key  = "OPENAI_API_KEY"
wire_api = "responses"
```

That is API-key auth. A Codex signed in through ChatGPT sends its model traffic
over a WebSocket to `chatgpt.com`, so omni sees none of it by default. To capture
it, opt in:

```toml
[agents.codex]
chatgpt_routing = true
```

omni then passes per-run `-c` overrides that send Codex through omni over plain
HTTP, up to the same ChatGPT backend with Codex's own login. `~/.codex/config.toml`
is not touched and API-key logins are unaffected. It is off by default because it
turns WebSockets off for the run and relies on a backend path Codex does not
document, so it may stop working after a Codex update. Codex stores those
sessions under the provider `omni_chatgpt` rather than `openai`. If `upstream` is
also set, the login goes there instead, and omni warns at launch and in
`omni config check` unless it is still `chatgpt.com`.

A project-local `./.omni.conf` may set only `read_only` and `policy`, which take
access away. It can't set `mode`, write a routing rule or declare a backend:
what is recorded, and who receives your prompts and bills you for them, are not
decisions a repository you cloned gets to make.

One thing is fatal rather than advisory: a credential-shaped value anywhere
in a config file. The proxy's loopback-only bind is not a config key at all —
it is simply what omni does.

## Experimental

Some of the source is not part of this release: working across machines (device
pairing, peers and the `omni-relay` server), recorded browser skills, `omni eval`
(including `omni eval route`), the benchmark tools, and the local OCR model. These commands
are left out of `omni --help` and run only with `OMNI_EXPERIMENTAL=1`. They may
change or be removed, and the pairing protocol has had no outside review.

## Docs

User documentation is an [Astro](https://astro.build) +
[Starlight](https://starlight.astro.build) site in [docs/site/](docs/site/).

```sh
make docs-dev      # dev server at localhost:4321
make docs-build    # production build to docs/site/dist/
```

## Development

```sh
make check         # gofmt, vet, tests, and the sandbox escape tests on a Mac
make test-race     # race detector
make smoke         # verify the CLI invariants
make dist          # cross-compiled release tarballs + checksums
```

`make dist` produces exactly the artifact names `install.sh` downloads
(`omni_<version>_<os>_<arch>.tar.gz` plus `checksums.txt`); the two change
together, and CI fails a release if they ever drift.

Unix only. omni launches agents in a PTY, so Windows is out of scope.

## License
