---
title: Introduction
summary: What omni is, who it is for, what keeps it safe, and the two kinds of
  session it runs.
last_updated: 2026-12-11
related:
  - ../getting-started/first-task/
  - ../getting-started/installation/
  - ../configuration/configuration-file/
---

# Introduction

omni is an AI assistant that runs on your computer and works on your own files. It is
made for everyday office work: finance, admin, operations, and running a small business.
You give it a folder and say what you want done. It reads and edits spreadsheets, CSV
files, PDFs, Word documents and PowerPoint decks, and it stops to ask you before anything
risky.

It uses an AI model from Anthropic or OpenAI, on an API key of your own. A Claude or
ChatGPT subscription can't be used instead.

## What keeps it safe

- **Your files stay on your computer, but not private from your AI provider.** Nothing
  goes through a service of ours. What the assistant reads for a task is sent to the
  provider you chose, on your key, and their terms say what they keep:
  [Anthropic](https://privacy.anthropic.com/),
  [OpenAI](https://openai.com/enterprise-privacy/).
- **Its commands run in a sandbox.** They can change files only in the folders you gave
  it, and have no network unless you allow it.
- **After it reads something from outside, a person decides.** Once it has read a web
  page, a file you attached, a file from outside its folders, a downloaded Office
  document or PDF, or an answer from a connected service such as email, every change and
  every command waits for your yes. A program on your computer can't give that yes for
  you. See [Permissions](../../configuration/permissions/#tainted-sessions).
- **Office edits are checked.** After a turn that changes a Word, Excel or PowerPoint
  file, omni checks that it still opens and that nothing else in it was lost. The files a
  turn changed can be put back. See [Documents](../../sessions/documents/).
- **Costs are in dollars, with limits you set.** There is no limit until you set one.
  See
  [Receipts and limits](../../reference/receipts/).

On a Mac, start with the [desktop app](../../sessions/desktop-app/) and
[Your first task](../first-task/). On Linux, omni is a command line.

## Two kinds of session

Under the desktop app, omni is a daemon on your machine and a command line that is its
client. The rest of this page is about how it works, and is mostly for people who use
the command line or coding agents. omni runs two kinds of session.

A **wrapped session** is Claude Code or Codex run in your terminal, on its own
sign-in, with its model traffic pointed at a proxy omni starts on loopback.
([Codex needs one setting](../../agents/codex/) before omni sees its model
calls.) By default omni also adds its
[bridge and taint gate](../../agents/wrapped-protection/): the session can
message your other sessions, and once it has read something untrusted, it waits
for your yes before acting on it. Interactive shells and web search are off while
the bridge is on; `--no-bridge` turns it all off for one run.

```sh
omni claude
omni codex
```

Everything after the agent name is the agent's. `omni claude --help` prints
Claude Code's help; `omni --help` prints omni's. This rule does not bend:
scripts and muscle memory are built on it.

A **[native session](../../sessions/native-sessions/)** is omni's own agent loop,
on your own Anthropic or OpenAI API key or a gateway, running its commands in a
sandbox. A task you start in the [desktop app](../../sessions/desktop-app/) is a native
session, and so is one you start from the command line.

```sh
omni key add anthropic
omni chat --new --model claude-sonnet-5
```

Around both, omni gives you:

- one list of sessions, with [messages, questions and child
  sessions](../../sessions/messaging/) between the ones on your machine;
- approvals that reach a person (`omni approve`);
- [omni's browser](../../sessions/browser/), for agents to use on real websites;
- safe reading and editing of [Word, Excel and PowerPoint
  files](../../sessions/documents/);
- spending reports (`omni report`) and limits.

## Why a proxy for wrapped agents

Agents pin their model names and validate them client-side, so configuration
overrides cannot reach the cases that matter. A proxy can: the agent emits a
name it approves of, and the substitution happens on the wire.

The same argument applies to everything else omni does. A wrapper that
reimplements each agent's config format breaks on every upstream release. One
proxy speaking the provider's API works across agents that share no code, and
keeps working when those agents change.

## What omni does not do

- **It does not install a CA into your system trust store.** It sees a wrapped
  agent's model traffic through a base-URL setting, and
  [nothing else the agent sends](../../interception/all-traffic/).
- **Its proxy does not bind anything but loopback.** It holds live
  credentials; a non-loopback bind is refused rather than warned about.
- **It does not read config from parent directories.** Project config comes
  from the working directory only, so what omni will do is visible in one
  place.

## Platforms

macOS and Linux, amd64 and arm64, from the command line. The desktop app is for
macOS. There is no Windows build.

Next: [Installation](../installation/), then [Your first task](../first-task/) in the
desktop app, or a first session in the [command-line quickstart](../quickstart/). For
what sits between a wrapped agent and the API, see [How interception
works](../../interception/how-it-works/).
