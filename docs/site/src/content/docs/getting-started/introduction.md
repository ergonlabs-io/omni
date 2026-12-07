---
title: Introduction
summary: What omni is, the two kinds of session it runs, and what it does not
  do.
last_updated: 2026-12-07
related:
  - ../getting-started/installation/
  - ../configuration/configuration-file/
---

# Introduction

omni is a daemon on your machine and a command line that is its client. It runs
two kinds of session.

A **wrapped session** is a coding agent CLI (Claude Code, Codex, anything with a
profile) run in a PTY, with its model API traffic pointed at a proxy omni starts
on loopback. The agent behaves as it does unwrapped, on its own sign-in.

```sh
omni claude
```

Everything after the agent name is the agent's. `omni claude --help` prints
Claude Code's help; `omni --help` prints omni's. This rule does not bend:
scripts and muscle memory are built on it.

A **native session** is omni's own agent loop, on your own Anthropic or OpenAI
API key or a gateway, running its commands in a sandbox.

```sh
omni key add anthropic
omni chat --new
```

Around both, omni gives you one list of sessions, messages between them,
approvals a person answers, spending reports and limits, tools for Word, Excel
and PowerPoint files, and a browser an agent can drive.

## Why a proxy for wrapped agents

Agents pin their model names and validate them client-side, so configuration
overrides cannot reach the cases that matter. A proxy can: the agent emits a
name it approves of, and the substitution happens on the wire.

The same argument applies to everything else omni does. A wrapper that
reimplements each agent's config format breaks on every upstream release. One
proxy speaking the provider's API works across agents that share no code, and
keeps working when those agents change.

## What omni does not do

- **It does not install a CA into your system trust store.** Full-MITM mode
  scopes trust with environment variables, to the processes omni launches and
  nothing else.
- **Its proxy does not bind anything but loopback.** It holds live
  credentials; a non-loopback bind is refused rather than warned about.
- **It does not read config from parent directories.** Project config comes
  from the working directory only, so what omni will do is visible in one
  place.

## Platforms

macOS and Linux, amd64 and arm64, from the command line. The desktop app is for
macOS. There is no Windows build.

Next: [Installation](../installation/), then a first session in the
[Quickstart](../quickstart/). For what sits between a wrapped agent and the
API, see [How interception works](../../interception/how-it-works/).
