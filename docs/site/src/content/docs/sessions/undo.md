---
title: Undo and the Trash
summary: Put back what a turn changed, one file or the whole turn, and find what omni
  deleted in your Trash.
last_updated: 2026-12-19
related:
  - ../native-sessions/
  - ../desktop-app/
  - ../documents/
---

# Undo and the Trash

omni keeps a copy of your files before and after everything a native session does, so you
can put back what it changed. When omni deletes a file, the file goes to your Trash, not
away for good.

## Put back what a turn changed

In the desktop app, each turn that changed files ends with a list of them.

- **Put back what this turn changed** takes every file on the list back to how it was
  before that turn. What other turns did to other files stays as it is.
- **Put back this file**, beside each file, does the same for that file alone.

Before anything changes, the app shows what will happen:

- the files that go back to how they were before the turn
- the files the turn moved, which move back to where they were
- the files the turn made, which go to your Trash
- the files a later turn changed too, whose later changes go as well
- the files that stay as they are, and why

Nothing happens until you choose **Put back**. Afterwards the app says what it did, and
what it couldn't put back and why. **Undo** returns the files to how they were just before
you put them back.

A file you put back is marked **put back** in the turn's list and in **Changes**, and the
counts say what is still changed. If the turn changed a document, the document view says
it was put back and no longer counts what omni's check found in the turn's version.

If you ask omni in words to undo what it did, it's told to point you to **Put back what
this turn changed** rather than move files back by hand.

From the command line, `omni revert <session>` undoes the latest turn, and runs again to
undo the one before. See [the CLI reference](../../reference/cli/).

### What stops a put back

omni only puts back what the session changed. If you or another program changed a file
after the turn, putting it back would lose that work. Then nothing changes at all, and the
app names those files. **Put back anyway** overwrites them, and first keeps a copy of what
it overwrites, so **Undo** still brings your version back.

A put back waits for the session: while a turn is running, the buttons wait until it ends.
Stop the turn first if you don't want to wait.

### What omni keeps copies of

omni keeps copies of the session's folder: the first folder you gave it to write in. It
keeps every file and link there, and empty folders, with these exceptions:

- secrets, by their names, such as `.env` and key files
- anything your `.gitignore` names
- `node_modules`, `.git`, virtual environments and build caches
- files over 16 MB
- other folders the session was given later

omni can't put these back. If one changed, the app says so. omni keeps the copies until the
session is deleted, or for 30 days after the session last changed anything
(`sessions.retention_days` in [the configuration file](../../configuration/configuration-file/)).

## Deleted files go to the Trash

When omni's own file tool deletes a file, omni moves it to your Trash. A file a put back
takes away goes there too. If omni can't move a file to the Trash, it doesn't delete it.

- **macOS:** the file is in the Trash in the Dock. omni asks macOS to move it there, so
  this works without giving omni Full Disk Access (macOS 15 and later; on an older macOS
  omni needs Full Disk Access to reach the Trash). Finder's **Put Back** doesn't know
  where it came from, because only Finder records that. Drag the file out, or put back the
  turn in omni.
- **Linux:** the file is in the desktop's Trash (`~/.local/share/Trash`, or under
  `$XDG_DATA_HOME`). Your file manager's **Restore** puts it back where it was.

If the file is on another disk than your Trash, omni copies it into the Trash first, then
removes it. A file already in the Trash with the same name keeps its name, and the new one
gets a number, such as `notes 2.txt`.

A file the turn moved, say into a new folder while tidying up, doesn't go to the Trash when
you put the turn back: omni moves it back to where it was. If the disk can't move it
safely, omni brings back its own copy and moves the turn's to the Trash. If neither works,
the file stays where the turn put it, and the app says so. A put back never leaves two
copies of a file.

### Commands that delete files

Before omni's own agent deletes your files, it asks you, and names them. That covers
`rm`, `find -delete`, moving files out of your folders, and commands such as `git clean`
whose files omni can't tell in advance. Files the agent made itself in the same turn, and
files in its scratch folder, go without asking. A file the turn only renamed is still
yours.

The agent deletes your files with `trash`, which omni runs itself, so they go to your
Trash. When a command deletes a file, such as `rm notes.txt`, the file doesn't go to the
Trash: commands run in omni's sandbox, which can't reach it. omni still has its copy, so
putting back the turn brings the file back, with the exceptions in
[What omni keeps copies of](#what-omni-keeps-copies-of).

omni reads what a command says it deletes. A program that removes files on its own isn't
seen in advance, but the put back still has its copies. Claude Code and Codex sessions
are asked about by their own rules, not by this one.

A command that keeps running in the background after its turn is different. omni sees its
changes as changes from outside the session, so a put back leaves them alone.

### The Trash is closed to commands

No command a session runs can read, change or add to your Trash, even when you give the
session your whole home folder or allow a command full access. Only omni itself, outside
the sandbox, moves files into it, and only you empty it.
