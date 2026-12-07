---
title: omni doc
summary: The verbs, edit operations, JSON answer and exit codes of omni doc, as version 1 fixes them.
last_updated: 2026-12-07
related:
  - ../cli/
  - ../protocol/
---

# omni doc

`omni doc` reads, edits, draws and checks Word, Excel, PowerPoint and PDF files from
inside a native session. It runs only in a command an omni session runs, and opens
every document in omni's sandboxed document worker. `omni doc --help` has the full
text; this page is the part scripts and models depend on.

## Verbs

| Verb | What it does |
| --- | --- |
| `read <file>` | A page of the document's view as text, with anchors and the view's hash |
| `edit <file> --hash <hash>` | Applies edits made from that view, all or none |
| `render <file>` | Draws pages or slides as PNG files |
| `look <file.pdf>` | Reads pages that have no text, such as a scan |
| `diff <before> <after>` | What changed, item by item; `--turn` compares a turn's checkpoints |
| `check <file>` | Whether the file opens and its formulas calculate; for a PDF, whether the pages as drawn show their text |

## Edit operations

Each edit is a JSON object with an `op` and the keys below. The names and keys are
fixed for version 1. A key an edit doesn't take is refused, so a misspelt one can't
look as if it did something.

| `op` | Keys | For |
| --- | --- | --- |
| `replace` | `at`, `find`, `with`, `tracked`, `author` | Word paragraphs, or deck shapes (`s3.sp5`, or `s3` for whichever shape holds the text) |
| `insert` | `after`, `text`, `style` | Word: a paragraph after the one `after` names |
| `comment` | `at`, `find`, `text`, `author` | Word: a comment on those words |
| `set` | `at`, `value`, `values`, `formula`, `formulas` | Workbook cells, such as `Sheet1!B2`, or a range |
| `recalculate` | none | A workbook: calculate every formula |
| `add-slide` | `after`, `layout` | A deck: `after` is a slide such as `s3`, or `"start"`. With no `layout` the slide takes the layout of the one it follows |
| `delete-slide` | `at` | A deck |
| `move-slide` | `at`, `after` | A deck: `after` is a slide, or `"start"` |

`after` means a paragraph anchor for `insert`, and a slide or `"start"` for
`add-slide` and `move-slide`. Anchors always mean the view's places, before any edit
of the call.

## JSON answers

With `--json`, every verb prints the same envelope:

```json
{
  "version": 1,
  "verb": "read",
  "result": { }
}
```

`result` is the verb's own answer. Within version 1, fields are added and never
removed; a new `version` means the envelope or a result changed shape.

## Exit codes

The same for every verb:

| Code | Meaning |
| --- | --- |
| 0 | Done |
| 1 | `diff` found a difference, or `check` found a problem |
| 2 | The call failed |
| 64 | Usage: a missing argument or an unknown flag |
| 69 | Not in an omni session, or no document engine |

## Hidden content

`read` labels text a person can't see, such as white or hidden text, comments and
speaker notes. When none is found the view says "No hidden text was found". That
is what the checks found, not a promise: they don't cover text a shape clips, text
behind a picture, or custom XML parts.

## After a turn

When a turn changes an Office document, omni checks it again: that it reopens, that
its formulas calculate, and that nothing it had is gone. The check reports what it
found; it doesn't put anything back. A file a command damaged is recovered from the
turn's checkpoint with `omni revert`.

## Outside content

Reading a document taints the session when the document is from outside: a file
outside the project, one a browser or mail client saved (it carries a download
mark), or one the session changed after it had fetched something. A file in the
project with none of those marks is read as the project's own, like its source
files, whatever its history: one an earlier session brought in with `git clone`,
`curl` or `unzip` included. What a session fetches itself is tainted when it
fetches it.
