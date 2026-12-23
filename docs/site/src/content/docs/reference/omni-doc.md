---
title: omni doc
summary: The verbs, edit operations, JSON answer and exit codes of omni doc, as version 1 fixes them.
last_updated: 2026-12-14
related:
  - ../cli/
  - ../protocol/
---

# omni doc

`omni doc` makes, reads, edits, draws and checks Word, Excel, PowerPoint and PDF files from
inside a native session. It runs only in a command an omni session runs, and opens
every document in omni's sandboxed document worker. `omni doc help word` (or `deck`,
`workbook`, `pdf`) has a page for one kind of file, and `omni doc --help` has the
full text; this page is the part scripts and models depend on.

## Verbs

| Verb | What it does |
| --- | --- |
| `new <file.xlsx\|file.docx>` | Makes an empty workbook (one sheet, `Sheet1`) or Word document (one empty paragraph, `p1`) and gives its hash. It never replaces a file |
| `read <file>` | A page of the document's view as text, with anchors and the view's hash |
| `edit <file> --hash <hash>` | Applies edits made from that view, all or none. On a PDF the one edit is `fill`, into a new file given by `--out` |
| `render <file>` | Draws pages or slides as PNG files |
| `look <file.pdf>` | Reads pages that have no text, such as a scan |
| `diff <before> <after>` | What changed, item by item; `--turn` compares a turn's checkpoints |
| `check <file>` | Whether the file opens and its formulas calculate; for a PDF, whether the pages as drawn show their text |

## Filling a PDF form

`read` lists a PDF form's fields with their names, kinds, values and, for a drop-down, list
box or radio group, their choices. `edit` fills them into a new file; a PDF is never changed
in place, so `--out` is required and names a file that isn't the form:

```sh
omni doc edit form.pdf --hash sha256:... --out "form filled.pdf" \
  --edit '{"op":"fill","fields":{"Full name":"Maren Holloway","Newsletter":true,"Branch":"Eastside"}}'
```

Text and choices take text, a check box takes `true` or `false`, a radio group, drop-down or
list box takes one of its choices (matched without regard to case), and `""` empties a field.
Names match exactly. Hidden and read-only fields are refused. If any field can't be filled,
nothing is written and the error names each one, with the choices of a field that has them.
A PDF with no fields (a scan, or a page whose blanks are only drawn), an XFA form, a signed
form and a password-protected one are refused in plain words. The form's own scripts and
submit buttons never run.

## Edit operations

Each edit is a JSON object with an `op` and the keys below. The names and keys are
fixed for version 1. A key an edit doesn't take is refused, so a misspelt one can't
look as if it did something. Keys are matched as they are spelt: `op` and every key
are lower case, and `Op` or `FIND` is refused.

| `op` | Keys | For |
| --- | --- | --- |
| `replace` | `at`, `find`, `with`, `tracked`, `author` | Word paragraphs, or deck shapes (`s3.sp5`, or `s3` for whichever shape holds the text) |
| `insert` | `after`, `text`, `style`, `like`, `tracked`, `author` | Word: a paragraph after the one `after` names, one for each line of `text`. It looks like its neighbours: beside a bulleted or numbered list it is an item of that list, and a bullet typed at its start is dropped. Where the document's bullets are typed characters rather than a Word list, it starts with the same ones. Text can hold tabs. `like` names a paragraph whose look it takes instead; `style` is one of the document's paragraph styles, by its name as Word shows it. With `tracked`, the paragraph is a tracked insertion, signed by `author`: rejecting it removes it whole |
| `delete` | `at` | Word: removes the paragraph `at` names |
| `comment` | `at`, `find`, `text`, `author` | Word: a comment on those words |
| `set` | `at`, `value`, `values`, `formula`, `formulas` | Workbook cells, such as `Sheet1!B2`, or a range |
| `format` | `at`, `number` | Workbook cells' number format: `number` is a pattern such as `#,##0.00`, `0.0%`, `yyyy-mm-dd`, or `General`. Values and the rest of each cell's style stay as they are; up to 100,000 cells at a time |
| `add-sheet` | `name`, `after` | A workbook: an empty sheet named `name`, after the sheet `after` names, first with `"start"`, or last with no `after`. A name the workbook has already (in any case), or one Excel can't keep, is refused, and so is a workbook whose structure is protected. Cells of the new sheet can be set later in the same call |
| `add-chart` | `at`, `type`, `title` | A workbook: a chart of the cells `at` names, such as `Sheet1!A1:C7`: the first column the labels, the first row the series' names. `type` is `column` (the default), `bar`, `line` or `pie`. It is placed beside the sheet's cells and keeps a copy of the values it shows, as Excel does. Every column after the first is a series on one scale, so chart columns in one unit. `omni doc read` lists a sheet's charts as `chart` items, and the app's document pane says a chart a turn added in a sentence |
| `recalculate` | none | A workbook: calculate every formula |
| `insert-rows` | `at` | A workbook: empty rows that become the rows `at` names, such as `Sheet1!5:7` (or `Sheet1!5` for one), formatted as the row above them. The rows there move down, and what points at them moves too, as in Excel: formulas on every sheet, names, charts, the filter, merges, conditional formats, data validation, comments, drawings and tables. A sheet protected against inserting rows is refused |
| `delete-rows` | `at` | A workbook: removes the rows `at` names, such as `Sheet1!5:7`. What points at them shrinks or becomes `#REF!`, as in Excel; their comments go with them. Deleting a table's header or totals row, or all of its rows, is refused |
| `insert-columns` | `at` | A workbook: empty columns that become the columns `at` names, such as `Sheet1!C:D`, formatted as the column to their left; otherwise as `insert-rows`. A column inside a table is refused |
| `delete-columns` | `at` | A workbook: removes the columns `at` names, such as `Sheet1!C`; otherwise as `delete-rows`. A table's column is refused |
| `set-text` | `at`, `text` | A deck: all the text of the shape `at` names, such as `s3.sp5`, one paragraph a line, in the shape's own formatting. A new slide's empty placeholders are filled this way |
| `chart` | `at`, `categories`, `series` | A deck: the data of the chart `at` names. `series` is every series the chart has, in order, each `{"name": ..., "values": [...]}` with a value for each category; `name` can be left out. The chart's own values and its embedded workbook both change. A chart whose data isn't one column a series is refused |
| `add-slide` | `after`, `layout` | A deck: `after` is a slide such as `s3`, or `"start"`. `layout` is a layout's name as PowerPoint shows it; with none the slide takes the layout of the one it follows. The slide comes with its layout's placeholders, empty |
| `delete-slide` | `at` | A deck |
| `move-slide` | `at`, `after` | A deck: `after` is a slide, or `"start"` |

`after` means a paragraph anchor for `insert`, and a slide or `"start"` for
`add-slide` and `move-slide`. Anchors always mean the view's places, before any edit
of the call, and so do the rows and columns of `insert-rows`, `delete-rows`,
`insert-columns` and `delete-columns`. The cells of rows or columns a call inserts are
set in another call, and a `set` or `format` after a row or column edit is refused.

## JSON answers

With `--json`, every verb but `look` prints the same envelope. `look` shows pictures
and takes no `--json`.

```json
{
  "version": 1,
  "verb": "read",
  "result": { }
}
```

`result` is the verb's own answer. Within version 1, fields are added and never
removed; a new `version` means the envelope or a result changed shape. A field with
nothing to say may be left out.

| Verb | Fields of `result` |
| --- | --- |
| `new` | `saved`, `hash` |
| `read` | `hash`, `offset`, `next`, `total`, `labelled`, `items`, `text`; for a PDF also `pageCount`, `firstPage`, `lastPage`, `nextPages`, `pageFacts` |
| `edit` | `saved`, `hash`, `applied`: one `op` and `changes` for each edit, with `op` as the edit named it; `added`: the anchors of paragraphs and placeholders the edits made, each `at` and, for a placeholder, its `name`, or for a paragraph, how its `text` starts as it was saved |
| `render` | `hash`, `pageCount`, `dir`, `pages` |
| `diff <before> <after>` | `changes`, `total`, `omitted`, `added`, `removed`, `patch` |
| `diff --turn` | `changes`: one for each file, with `path`, `change`, `from` (for a move or a copy), `oldHash`, `newHash`, `patch`, `added`, `removed`, `omitted`, `binary` |
| `check` on an Office file | `hash`, `check`, `macros`, `external` |
| `check` on a PDF | `hash`, `checks`, `view`: the same fields as `read` |

### A call that failed

A call that fails prints the envelope with `error` in place of `result`, on standard
output, and says the same sentence on standard error. It exits as it would without
`--json`.

```json
{
  "version": 1,
  "verb": "edit",
  "error": { "kind": "stale", "message": "report.docx has changed since the view this edit names was made, so nothing was changed. ..." }
}
```

`message` is for a person or a model to read, and its wording may change. `kind` is
one of these, and the list only grows:

| `kind` | Exit | Meaning |
| --- | --- | --- |
| `usage` | 64 | A flag, a verb or an edit `omni doc` doesn't take |
| `unavailable` | 69 | Not in an omni session, or something the call needs isn't here |
| `invalid` | 2 | The request can't be done to this document |
| `stale` | 2 | The document changed since the hash given: read it again |
| `unreadable` | 2 | It isn't a document omni can open |
| `refused` | 2 | The document breaks a rule for hostile files, and wasn't opened |
| `limit` | 2 | The call ran out of time, memory or size |
| `failed` | 2 | Anything else |

## Exit codes

The same for every verb:

| Code | Meaning |
| --- | --- |
| 0 | Done |
| 1 | `diff` found a difference, or `check` found a problem |
| 2 | The call failed |
| 64 | Usage: a flag, a verb or an edit `omni doc` doesn't take, or a missing argument |
| 69 | Not in an omni session, or something the call needs isn't here: the document engine, an OCR engine, a turn's checkpoints, or a session still answering |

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

An edit keeps a download mark. Saved over the document, the file keeps it; saved to
another name with `--out`, the new file takes the mark of the document it was made
from, and the save is refused if the new file can't be given it. A download of any
other type, such as a CSV, taints the same way when `read`, `search` or `edit` shows
it: see [Downloaded files](../../configuration/permissions/#downloaded-files).

`diff --turn` taints the session as reading each changed file would. A checkpoint
keeps no download marks, so it goes by what omni noted of each file before and after
the turn, and taints if it can't tell. A file that carried a mark at either end
taints, even if it was moved, replaced or deleted since.

That a mark-free file reads as the project's own in a later session is a
[known limit](../../configuration/permissions/#known-limit-a-taint-stays-with-its-session).
