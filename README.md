<div align="center">

# omni

### An AI assistant for everyday work: it works on your own files and the web, and asks before anything risky.

[![CI](https://github.com/ergonlabs-io/omni/actions/workflows/ci.yml/badge.svg)](https://github.com/ergonlabs-io/omni/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
![Platform: macOS and Linux](https://img.shields.io/badge/platform-macOS%20%7C%20Linux-lightgrey.svg)

[**Download for Mac**](https://github.com/ergonlabs-io/omni/releases) · [Documentation](docs/site/src/content/docs/index.mdx) · [Your first task](docs/site/src/content/docs/getting-started/first-task.md)

</div>

omni is an open-source AI assistant for people who aren't developers: people in finance,
operations, legal, HR and research. It's a desktop app. You pick a folder, say what you want
done in plain words, and omni does it: it reads and edits your spreadsheets, documents, PDFs
and photos, looks things up on the web, and runs jobs on a schedule.

It runs on your own computer, with the AI model you choose, and nothing goes through a
service of ours. Everything it does is shown in plain words. Before anything that can't
easily be taken back, it stops and asks you.

## What you can ask it

- **"Match the bank CSV in this folder against the ledger, and list every line that doesn't
  match."** It reads both and writes the differences to a new sheet. Your files stay as
  they were.
- **"Read the invoice PDFs here and add each one's supplier, date and total to
  invoices.xlsx."** Formulas keep working, and omni checks the workbook still opens before
  it's done.
- **"What changed between contract-v1.docx and contract-v2.docx? Clause by clause, in plain
  words."**
- **"Sort these photos into a folder per year, and move the duplicates to the Trash."** It
  shows you which files would go and asks first. Anything it moved can be put back.
- **"Find the opening hours on the museum's website and put them in a table."** It uses
  its own browser, which is separate from yours.
- **"Every Monday at 9, summarise last week's new files in this folder."**

## What it does

| | |
|---|---|
| **Documents** | Word, Excel, PowerPoint and PDF. It reads them, edits them in place, adds sheets and charts, and fills PDF forms into a new copy. After each edit it checks the file still opens and nothing else in it changed. |
| **The web** | A browser of its own, built into the app. It reads public sites, fills forms and downloads files. It browses signed out, with none of your own browser's sign-ins, and asks before it submits, downloads or pays. |
| **Photos** | It looks at pictures, including iPhone HEIC photos, with models that can see. Pictures are scaled down before they're sent, to save cost. |
| **Schedules** | "Every Monday", "until the end of January". It runs jobs at the times you set, for up to 30 days, while your Mac is awake. |
| **Undo** | Every change a turn made can be put back with one button. Deleted files go to the Trash, never straight to gone, and Put back brings them back. |
| **Cost** | Each session shows what it cost in dollars, as it goes. |
| **Your tools** | Connect other services through [MCP servers](docs/site/src/content/docs/sessions/mcp-servers.md), and reuse the skills a team already wrote for Claude Code. |
| **Any model** | Anthropic and OpenAI on your own key, any model on OpenRouter, your company's inference gateway, or a model running on your own machine. |

## Built for work you can't afford to get wrong

- **It asks before it acts.** Deleting, overwriting, sending, submitting, paying and leaving
  its folder all wait for your yes. The question says what will happen in plain words, and
  quotes exactly what will be sent.
- **It's careful with content from outside.** Once it has read a web page, an email or a
  downloaded file, those instructions can't act for you. Before it changes a file or sends
  anything, it asks you in a dialog of omni's own that no web page can click.
- **Its commands run in a sandbox.** They can change files only in the folders you gave it,
  and have no network unless you allow it.
- **You can put back what it did.** Each turn's changes are saved before it makes them.
- **Your files stay where they are.** What the assistant reads for a task goes to the model
  provider you chose, under that provider's terms, and to no one else.

## For IT and security teams

- **Local first, no omni cloud.** omni is a desktop app with a local service. There's no
  account with us, and no telemetry. Prompts go only to the model endpoint you configure.
- **Your inference, your rules.** Point every session at your company's
  [inference gateway](docs/site/src/content/docs/configuration/gateways.md), with a
  short-lived key from your own key helper if you want one.
- **Policy users can't loosen.** An [organization policy](docs/site/src/content/docs/configuration/organization-policy.md),
  installed by MDM in `/etc/omni/org`, is applied last. No user, project or repository can
  override it, and an enrolled Mac with no valid policy runs nothing.
- **Credentials stay out of config and logs.** API keys live in the macOS Keychain, and
  gateway keys in a file only you can read. Session recordings are opt-in, and credential headers are [redacted](docs/site/src/content/docs/sessions/redaction.md)
  before anything is written.
- **Spending limits and receipts.** Per-day and per-session [spending caps](docs/site/src/content/docs/reference/receipts.md)
  stop a session when it reaches its limit. Every model call is counted in dollars.
- **Open source.** MIT-licensed. You can read and build every line you deploy.

## Get started

**On a Mac:** Apple silicon or Intel.

1. Download the `.dmg` from the newest **omni app** release on the
   [releases page](https://github.com/ergonlabs-io/omni/releases), open it, and drag omni
   to **Applications**.
2. Open omni. This build isn't signed by Apple yet, so the first time macOS won't open it.
   Click **Done**, then open **System Settings > Privacy & Security** and click
   **Open Anyway** beside omni.
3. Open **Settings > API providers** and add an Anthropic, OpenAI or OpenRouter key, or
   your company's gateway.
4. Choose **New session**, pick a folder, and say what you want done. The first screen has
   examples to start from.

[Your first task](docs/site/src/content/docs/getting-started/first-task.md) walks through
one from start to finish.

**On Linux,** use the [command line](#for-developers). There's no Linux desktop app, and no
Windows version.

### Known limits in 1.0

- The Mac app isn't signed or notarized yet, and you update it by hand.
- Schedules run only while the Mac is awake and omni is running. A schedule ends after 30
  days at most.
- In a session that has read outside content, a risky step needs two presses: one in the
  app, one in omni's own dialog.

---

## For developers

Under the app, omni is one Go binary: a local daemon, a command line, and its own agent
loop. It can also wrap [Claude Code](https://claude.com/claude-code) and
[Codex](https://openai.com/codex/), on your own sign-in, and put the same approvals,
browser and session list around them.

```sh
curl -fsSL https://raw.githubusercontent.com/ergonlabs-io/omni/main/install.sh | sh
```

The installer checks the download against the release's `checksums.txt` and installs to
`~/.local/bin`. It works on macOS and Linux, amd64 and arm64. On Linux, native sessions
sandbox their commands with [bubblewrap](https://github.com/containers/bubblewrap).

```sh
omni key add anthropic  # or openai; kept in your OS keychain
omni chat --new         # omni's own agent, in this directory
omni approve            # in another terminal, when it's waiting on you
omni claude             # Claude Code, through omni
omni --browser codex    # Codex, with omni's browser
omni session            # what's running, and what ran
omni report             # what it cost
```

- **One place for every session.** Follow one from another terminal (`omni attach`), ask
  it something (`omni ask`), stop it, or schedule a prompt.
- **Sessions that work together.** Sessions on one machine can message each other and
  start child sessions.
- **The wire, if you want it.** `omni --record` keeps every request and response byte for
  byte. Model routing can send a model name to another model or provider.
- **Editors.** omni speaks the [Agent Client Protocol](docs/site/src/content/docs/sessions/editors-acp.md),
  so ACP editors can drive its sessions.

Read more:
[installation](docs/site/src/content/docs/getting-started/installation.md) ·
[native sessions](docs/site/src/content/docs/sessions/native-sessions.md) ·
[Claude Code](docs/site/src/content/docs/agents/claude-code.md) and
[Codex](docs/site/src/content/docs/agents/codex.md) ·
[configuration](docs/site/src/content/docs/configuration/configuration-file.md) ·
[model routing](docs/site/src/content/docs/interception/model-routing.md) ·
[recorded sessions](docs/site/src/content/docs/sessions/recorded-sessions.md) ·
[CLI reference](docs/site/src/content/docs/reference/cli.md)

### Building from source

Needs Go 1.26+. The macOS app is in [desktop/](desktop/) (Electron, React and TypeScript).

```sh
make build          # bin/omni
make check          # format, vet, tests, and the sandbox tests on a Mac
make desktop-check  # the app's typecheck, tests and build
make docs-dev       # the documentation site at localhost:4321
```

Working across machines (device pairing and the `omni-relay` server), `omni eval` and the
benchmark tools are experimental. omni's commands for them run only with
`OMNI_EXPERIMENTAL=1`. `omni-relay` is a separate download in each release, and `install.sh`
doesn't install it: see
[Self-hosted relay](docs/site/src/content/docs/configuration/self-hosted-relay.md).

## License

[MIT](LICENSE).
