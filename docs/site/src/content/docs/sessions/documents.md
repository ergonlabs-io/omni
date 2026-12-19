---
title: Documents
summary: Have a native session read and edit Word, Excel and PowerPoint files,
  read PDFs, and check the result.
last_updated: 2026-12-07
related:
  - ../../reference/omni-doc/
  - ../native-sessions/
---

# Documents

A [native session](../native-sessions/) can read and edit Word, Excel and PowerPoint
files (`.docx`, `.xlsx`, `.pptx`) and read PDFs. It does this with `omni doc`, which opens
every document in a sandboxed worker.

## Set it up

The desktop app does this for you. With the command line:

```sh
omni setup documents
```

It says what it will download and asks first.

## Ask for an edit

Start a session in the folder that holds the file, and ask in plain words:

```sh
omni chat --new
```

> In budget.xlsx, add a column for next year at 5% growth and keep the formulas.

You can also attach a file from elsewhere. The session gets a read-only copy, and counts
as having read something untrusted:

```sh
omni chat --new --attach ~/Downloads/contract.docx
```

## What omni checks

- An edit applies only to the exact version the session read. If the file changed, it
  has to read it again.
- Edits are saved all together or not at all.
- Text you can't see, such as hidden or white text, comments and speaker notes, is
  labelled for the model.
- After a turn that changes an Office file, omni checks that it still opens, that
  formulas calculate and that nothing it had is gone. It reports what it finds. It doesn't
  put anything back.

## See and undo changes

The desktop app's document pane shows pages before and after, with the check's findings.
In a terminal, undo the session's latest turn with:

```sh
omni revert <session>
```

## PDFs

omni reads PDFs, and it can fill in a PDF form that has fields to type into: text
boxes, tick boxes, radio buttons, drop-downs and lists. The filled form is always a new
file, and your own copy is left as it is. Ask for what you want ("fill in the membership
form with these details") and omni asks you before it writes the new file. A scanned or
flat page with nothing to type into can't be filled: omni says so, and you can type onto
it in Preview. A form that is signed, protected by a password, or of the older XFA kind
is left alone too. Beyond forms, PDFs are read only. If one needs a password, the session waits, and you give it with
`omni unlock <session>` in a terminal. The model never sees the password.

## Claude Code and Codex

`omni doc` works only inside an omni session's commands. Claude Code and Codex use their
own tools for documents.

The verbs, edit operations and exit codes are in [omni doc](../../reference/omni-doc/).
