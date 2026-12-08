---
title: The desktop app
summary: Install omni's macOS app, start a session and answer what needs you.
last_updated: 2026-12-07
related:
  - ../native-sessions/
  - ../../getting-started/upgrade-uninstall/
---

# The desktop app

The desktop app shows several sessions at once and which one needs you. It is for **macOS
only**, on Apple silicon and Intel. On Linux, use the command line.

## Install

1. Download the `.dmg` for your Mac from
   [omni-desktop's releases](https://github.com/ergonlabs-io/omni-desktop/releases).
2. Open it and drag omni to **Applications**.
3. Open omni from Applications, not from the disk image.

You don't need the command line. The app carries its own omni daemon, and installs the
document engine and the browser driver itself.

If you also installed the command line, both use the same daemon and `~/.omni`, so a
session started in one shows in the other.

## First session

1. Open **Settings > API providers** and add an Anthropic or OpenAI API key. This is
   the same key as [`omni key add`](../native-sessions/#add-a-key).
2. Choose **New session** and pick a folder.
3. Type what you want done.

The home screen lists sessions that need you first. Approvals appear in the session, where
you can say yes or no. The side panes show what changed, documents and the browser.

## What needs a terminal

Some answers have to come from a terminal of your own, such as a yes in a session that
has read untrusted content. The app shows the command to run, and you can always say no
in the app. See [Tainted sessions](../../configuration/permissions/#tainted-sessions).

Claude Code and Codex sessions you start with `omni claude` or `omni codex` show in the
app too, and keep their own interface in your terminal.

## Updates and removal

The app checks its GitHub releases for updates, downloads one, and installs it only when
you say yes. To remove it, see [Upgrade and uninstall](../../getting-started/upgrade-uninstall/#the-desktop-app).
