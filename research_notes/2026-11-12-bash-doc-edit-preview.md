# Previewing `omni doc edit` run from bash

2026-11-12. Follow-up to `ba26f25c`, which gave `mcp_script`'s `_doc.edit` a before-and-after
diff in its approval. This note covers the same edit made through a native session's bash tool.

## The problem

A bash call is judged by policy as a shell string, in `loop.AuthorizeCall`, before anything runs.
`omni doc edit` reaches `docs.Service` over the call's socket only after that, once the command is
running. So the question a person got showed the command line and nothing of the change.

## Options

**(a) The daemon reads the command before it asks.** If the bash call is one plain
`omni doc edit …` and nothing more, the daemon parses it, previews the edit with
`Service.PreviewEdit` and puts the diff on the question.

**(b) `omni doc edit` asks from inside the command.** `Service.Serve` would preview the edit when
the CLI calls in, and put a second question through the session's gate.

## Choice: (a)

- **One question, not two.** Under (b), a session whose policy asks before bash asks twice: once
  for the command, with no diff, then again for the edit. To skip the first question, the daemon
  would have to know the command is only an edit, which is the parsing (a) does anyway.
- **(a) asks the question that already exists.** The diff goes on the policy question
  (`Subject.Document`), so whatever policy says (ask, person, allow with a budget) decides as it
  did before. (b) would need a policy for the inner question, and a way to tell which rule asked.
- **Compound commands stay as they are.** Under (b), `omni doc edit … && something` would preview
  the edit but approve the rest unseen. Under (a), a compound command isn't parsed, so it is asked
  about as a command, exactly as before.

## Time of check, time of use

What the person saw must be what gets written. Re-running the command after a yes would re-read the
document, re-read `--edits`, re-resolve `omni` on PATH and re-run the edit, so each of those could
differ from what was previewed. (a) does not re-run the command:

- **On a yes, the shell never runs.** The loop calls `Bash.RunPreviewed`, which calls the
  preview's `Commit`. That installs exactly the previewed bytes, checked by hash, and only if the
  target still has the hash it had at preview time (or is still absent, for `--out`). A document
  changed in between is refused as stale. The call's result reads like the command's would:
  `omni doc`'s reply as output, exit 0 or 1. Its note says the command itself didn't run.
- **`--edits <file>` is read once, at preview time.** The daemon reads it after
  `Sandbox.CheckRead`, opening it as a regular file (`openRegular` and `checkOpened`, as the read
  tool does). A change to the file after the question doesn't matter, because the yes installs the
  bytes made from what was read. `--edits -` isn't previewed, since bash closes the command's
  stdin.
- **A no, or a failed `permit`, discards the copy.** `run` defers `Discard` too, which does nothing
  once the copy is committed.

## What counts as "plain"

`tools.plainWords` is strict on purpose. Anything it can't read for certain gets no preview and is
asked about as before, which is never less safe than today. It accepts:

- **Unquoted words:** only `[A-Za-z0-9-_./:=,@%+]`.
- **Single quotes:** taken literally. This covers the usual `--edit '{"op":…}'`.
- **Double quotes:** only when they contain none of `` $ ` \ ! ``.

Anything else refuses the whole line. That includes `; | & < > ( ) $ ` * ? [ { } ~ #`, a
backslash, a newline, and any non-ASCII byte outside quotes.

The words must then be exactly `omni doc edit …`: no `VAR=` prefix and no path to `omni`. The rest
goes through `docwire.ParseArgs`, which is the CLI's own parser, moved out of `cmd/omni` so the two
can't read the same words differently. The bash call must also be an ordinary one: no
`background`, `tty`, `escalate`, `task`, `watch`, `stdin`, `signal` or `offset`. `Cwd` is the
workspace, which is where bash runs a command.

## When a preview is made

- **Only when the verdict asks** (`Decision.Asks()`, or allow with a budget) and there is a gate.
  An allow runs the command as it is, and a deny runs nothing, so neither pays for a worker run.
  This differs from `_doc.edit`, which previews before the verdict.
- **Only on the session's own path** (`Session.authorize`, and only for the `*tools.Bash` tool).
  The exported `AuthorizeCall`, which other fronts such as the bridge use, never previews. A front
  that then ran the command would make the edit again, not the one that was shown.
- **A preview that fails is not refused.** If the hash is wrong or the worker fails, the call is
  asked about as a command, with no diff, as before. A yes then runs it, and it fails as it would
  have. Only the context ending is an error.

## Accepted differences

- **`omni` on PATH, and shell start-up files, no longer matter for a previewed edit.** An `omni`
  earlier on PATH, or a function from `BASH_ENV`, would have run instead of the real CLI. Now the
  daemon makes the edit the person saw. That is the intent, and stricter than before.
- **The checkpoint still sees the change.** The commit happens inside the call, under the same
  `s.checkpoint(p)` the command would have run under.
- **Redaction still applies.** The reply goes through the same capture and secret redaction as
  bash output.

## Tests

- `internal/tools/docedit_test.go`: which lines are plain and which are not, and that the request
  matches what `omni doc` would send. Also checked: `--edits` read through the sandbox, and stdin,
  missing, unreadable and directory `--edits` refused.
- `internal/loop/docedit_test.go`, with a file-backed fake that previews and commits as
  `docs.Service` does:
  - a parsed command is asked about with its diff, and a yes writes it without running the shell;
  - a no changes nothing and discards the preview;
  - a document changed between the preview and the yes is refused, and the result is exit 1;
  - `--edits` rewritten after the question still writes what was shown;
  - a compound command gets no preview and runs as a command on a yes;
  - an allow verdict makes no preview.

The real stale check and the byte-exact install are covered against the document engine by
`internal/docs/preview_test.go`, from `ba26f25c`.
