---
title: The desktop app
summary: Install omni's macOS app, start a session and answer what needs you.
last_updated: 2026-12-12
related:
  - ../native-sessions/
  - ../../getting-started/upgrade-uninstall/
---

# The desktop app

The desktop app shows several sessions at once and which one needs you. It is for **macOS
only**, on Apple silicon and Intel. On Linux, use the command line.

## Install

1. Download the `.dmg` for your Mac from
   the newest **omni app** release on
   [omni's releases page](https://github.com/ergonlabs-io/omni/releases).
2. Open it and drag omni to **Applications**.
3. Open omni from Applications, not from the disk image.

The app is not yet signed with an Apple Developer ID or notarized, so the first time you
open it macOS says it can't check it for malicious software and won't open it. Allow it
once:

1. Click **Done** in that message.
2. Open **System Settings > Privacy & Security**, scroll down to Security, and click
   **Open Anyway** beside the line about omni. The button is there for about an hour
   after you tried to open the app.
3. Confirm when macOS asks, with your password or Touch ID.

After that, omni opens like any other app. To check the download first, compare it with
the `SHA256SUMS` file on the same release page:
`shasum -a 256 -c SHA256SUMS --ignore-missing`, run in the folder that holds both.

You don't need the command line. The app carries its own omni daemon, and installs the
document engine and the browser driver itself.

If you also installed the command line, both use the same daemon and `~/.omni`, so a
session started in one shows in the other.

## First session

1. Open **Settings > API providers** and add an Anthropic or OpenAI API key. This is
   the same key as [`omni key add`](../native-sessions/#add-a-key).
2. Choose **New session**, or click one of the example tasks on the first screen, and
   pick a folder.
3. Type what you want done, or change the example to fit. Nothing starts until you
   choose **Create**.

[Your first task](../../getting-started/first-task/) walks through one from start to
finish.

The model menu beside the message box shows the session's model and the others it can
switch to, grouped by provider, with the reasoning effort omni.conf sets for it. A new
model applies from your next message. See
[Change a session's model](../native-sessions/#change-a-sessions-model). For a Claude Code
or Codex session the menu only says which agent chooses its model.

The home screen lists sessions that need you first. Approvals appear in the session, where
you can say yes or no. The side panes show what changed, documents and the browser.

To have a task run by itself at set times, choose **Schedules** in the sidebar. See
[Schedules](../schedules/).

## Find an earlier session

Press **⌘K**, or click **Search** in the sidebar, and type a few words you remember, such
as `invoice spreadsheet`. Sessions whose name matches are listed first. Under **Said or
done** are the sessions where every word was said or done: in a message, a command and
what it printed, or a change to a file. The newest comes first, with the line that matched.
Choose one and the session opens at that line. If the
line is very far back in a long session, the app says so and loads it when you ask.

From a terminal:

```bash
omni session search invoice spreadsheet
```

A word matches inside a longer one, in any case, so `fix` finds `fixed`. All the words
have to be somewhere in the session, not necessarily on one line. A single letter or
symbol is ignored. A search that takes more than 20 seconds stops there and says that
some sessions weren't read.

Search finds only what you could read by opening the session. A secret omni
[redacted](../redaction/) can't be found, and a client you shared one project with finds
nothing from your others. It reads the session logs on this Mac each time: there is no
separate index, and nothing is sent anywhere. Sessions removed by
[retention](../recorded-sessions/) are no longer found.

## Saying yes after a session read something from outside

A yes in a session that has read untrusted content, such as an email or a web page, has
to come from you and not from the session. Press Allow in the app, and omni shows you a
system dialog with exactly what you're agreeing to: the session, the command or the site
and the whole address it goes to. Choose Allow there to say yes. "Don't Allow" is the
dialog's default, and No in the app still takes one click. A request a dialog can't
show all of is answered in Terminal instead. See
[Tainted sessions](../../configuration/permissions/#tainted-sessions).

A step in omni's browser takes one press: Allow in the app is the yes, with no dialog
after it. omni takes that press only from its own app, signed by Ergon Labs and opened
the usual way, checked by the app's code signature and not by where it is installed:
the daemon looks at which program is at the other end of its connection, and accepts
the yes only if that program is the omni app beside it, signed with omni's Developer
ID, launched with nothing added, with no debugger attached and nothing that lets another
program run code inside it. The app counts a press only when it comes from a real click
or key on that step's Allow button in its window, after the step was shown there, and
only once, for that step and that answer. The app has to be installed where you can't
change it, such as by an installer that leaves it owned by the system, in a folder you
can't change either. Otherwise a program you run could change the app and put it back,
so omni asks in its dialog too. A
page the browser shows can't press for you, and neither can a program a session runs.
Anything omni can't confirm is its signed app, such as a copy of the app built from
source or one not signed with a Developer ID, gets the system dialog as well.
Commands, file changes and everything else still take both.

Where omni can't show that dialog (on Linux, or when the app runs from source), the app
shows a command for Terminal instead, naming the app's own copy of omni, so it works
without omni on your `PATH`.

Claude Code and Codex sessions you start with `omni claude` or `omni codex` show in the
app too, and keep their own interface in your terminal.

## Updates and removal

Updates are manual for now. The app doesn't check for updates, and makes no update
request: **omni > Check for Updates…** says updates are off and why. To update, quit the
app, download the new `.dmg` from
the newest **omni app** release on
[omni's releases page](https://github.com/ergonlabs-io/omni/releases), and drag
omni to **Applications** again, replacing the old one. Your sessions and settings stay in
`~/.omni`. A signed build that updates itself is coming.

To remove it, see [Upgrade and uninstall](../../getting-started/upgrade-uninstall/#the-desktop-app).
