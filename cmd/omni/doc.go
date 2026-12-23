package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

const docHelp = `omni doc — make, read and edit Office files from a session's commands

Before the first call on a kind of file, run omni doc help word, deck, workbook or
pdf: a page of what that kind takes, with recipes and what can't be done.

USAGE
    omni doc help word|deck|workbook|pdf
    omni doc new <file.xlsx|file.docx> [--json]
    omni doc read <file> [--offset <n>] [--json]
    omni doc read <file.pdf> [--pages <list>] [--offset <n>] [--json]
    omni doc edit <file> --hash <hash> --edit '<json>'... [--out <file> [--replace]] [--json]
    omni doc edit <file> --hash <hash> --edits <file|-> [--out <file> [--replace]] [--json]
    omni doc edit <form.pdf> --hash <hash> --out <new.pdf> --edit '{"op":"fill","fields":{...}}'
    omni doc render <file> [--pages <list>] [--out <dir>] [--json]
    omni doc look <file.pdf> [--pages <list>]
    omni doc diff <before> <after> [--json]
    omni doc diff --turn <id|current> [--json]
    omni doc check <file> [--json]
    omni doc check <file.pdf> [--pages <list>] [--json]

EXAMPLES
    omni doc new bills.xlsx                      an empty workbook, to fill with edit
    omni doc read report.docx                    a page of its view, with anchors and its hash
    omni doc read model.xlsx --offset 100        the page that starts at item 100
    omni doc read paper.pdf --pages 40-60        a PDF's pages 40 to 60, a view at a time
    omni doc edit report.docx --hash sha256:... --edit '{"op":"replace","at":"p12","find":"2025","with":"2026"}'
    omni doc edit deck.pptx --hash sha256:... --edits edits.json
    omni doc edit form.pdf --hash sha256:... --out filled.pdf --edit '{"op":"fill","fields":{"Name":"Maren","Agree":true}}'
    omni doc render deck.pptx --pages 1,3        draw slides 1 and 3 as PNG files
    omni doc look scan.pdf --pages 1-4           read the pages of a scan, which have no text
    omni doc diff old.docx report.docx           what changed, item by item
    omni doc diff --turn current                 what completed calls in this turn changed
    omni doc check model.xlsx                    opens? formulas cached and calculating?
    omni doc check invoice.pdf --pages 1-2       do the pages as drawn show their text?

It works only in a command an omni session runs, on the files that session can
reach, and it opens every document in omni's sandboxed document worker. Use it for
.docx, .xlsx and .pptx files instead of saving them with python-docx, openpyxl or
python-pptx, which drop comments, tables and protections and leave every formula's
value empty. Read a PDF with it instead of pdftotext or pypdf: it says what the file
holds besides text, and which pages' text can't be trusted.

new makes an empty workbook (one sheet, Sheet1) or Word document (one empty
paragraph, p1), says its hash, and never replaces a file that is there. Fill it
with edit, which saves over it: don't build a blank file by hand, and don't keep
numbered copies of each step.

read shows a document as text: Word as paragraphs (p1, p2...), a workbook as rows
of cells, a deck as slides (s1) and their shapes (s1.sp4). What a person can't see,
such as hidden or white text, comments and speaker notes, is quoted after a
[label]. The first line names the file's hash, which an edit must give.

A PDF is read a page at a time (page1, page2...), and only the pages a view shows
are read. Its header lists the facts: pages, tagging, encryption, signatures (never
verified), form fields and their values, XFA, JavaScript, actions, attached files
and links out, and says what --pages the next view starts at. A page whose text may
not be what it shows, such as a scan's OCR layer or a font with no Unicode map, is
quoted after an [unreliable text] label: look at it to read it.

look reads the pages of a PDF whose text can't be trusted, such as a scan's, and
only those. Pictures of the pages are shown to you with the command's result,
once the person has agreed to send them, as they leave this machine; a turn shows
at most a few. What you read in them isn't the PDF's
text: say so when you use it.

check on a PDF compares its pages as drawn with their text: omni renders each page,
reads the render with OCR (tesseract, where it is installed), and labels text the
page doesn't show [hidden: …] and text it shows differently [mismatch: …]. A PDF
from outside the project is compared this way by default, in the background: its
view says "Visibility unchecked" until it is done, so read it again for the result.

EDITS
    {"op":"replace","at":"p12","find":"old","with":"new"}       Word: keeps the text's formatting
        add "tracked":true to make it a tracked change, and "author" to sign it
    {"op":"insert","after":"p12","text":"...","style":"Heading 2"} Word: a paragraph after p12,
        one per line of text, looking like its neighbours: an item of the list beside it,
        its bullet included, or p12's style. "like":"p8" gives it p8's look instead of a
        style; "tracked":true and "author" make it a tracked insertion
    {"op":"delete","at":"p12"}                                   Word: remove a paragraph
    {"op":"comment","at":"p12","find":"words","text":"..."}     Word: a comment on those words
        add "author" to sign it
    {"op":"set","at":"Sheet1!B2","value":42}                     a workbook's cells; also
        "values":[[1,2],[3,4]] for a range, "formula":"=B2*2", "formulas":[["=A1"]]
    {"op":"format","at":"Sheet1!B2:B9","number":"#,##0.00"}      a workbook's number format;
        also "0", "0.0%", "yyyy-mm-dd" or "General". Values and other styling stay
    {"op":"add-chart","at":"Sheet1!A1:C7","type":"column","title":"..."} a workbook: a chart of
        the cells, the first column its labels and the first row its series' names;
        "type" is column, bar, line or pie
    {"op":"add-sheet","name":"Summary","after":"Sheet1"}         a workbook: an empty sheet;
        "after":"start" for first, last with no "after". Set its cells in the same call
    {"op":"recalculate"}                                         a workbook: calculate every formula
    {"op":"insert-rows","at":"Sheet1!5:7"}                       a workbook: three empty rows that
        become rows 5 to 7, formatted as row 4; "at":"Sheet1!5" for one
    {"op":"delete-rows","at":"Sheet1!5:7"}
    {"op":"insert-columns","at":"Sheet1!C:D"}                    formatted as column B
    {"op":"delete-columns","at":"Sheet1!C"}
        What points at the cells moves with them, as in Excel: formulas, names,
        charts, the filter, colour rules, validation, comments, drawings and tables
    {"op":"replace","at":"s3.sp5","find":"old","with":"new"}     a deck: text in one shape, or
        "at":"s3" for whichever shape on the slide holds it
    {"op":"set-text","at":"s3.sp5","text":"line\nline"}          a deck: all of a shape's text, a line
        a paragraph; fills a new slide's empty placeholders
    {"op":"chart","at":"s3.sp6","categories":["Jul","Aug"],"series":[{"name":"Signups","values":[1,2]}]}
        a deck: a chart's data, every series in order; "name" is optional
    {"op":"add-slide","after":"s3","layout":"Title Only"}        a deck; "after":"start" for first.
        With no layout it takes s3's. It comes with its layout's placeholders
    {"op":"delete-slide","at":"s3"}
    {"op":"move-slide","at":"s1","after":"s5"}

Every edit names an anchor from the view, and the find must be there exactly once.
"after" is a paragraph for insert, a sheet or "start" for add-sheet, and a slide
or "start" for add-slide and move-slide. A key an edit doesn't take is refused, and so is one spelt in another
case: "op" and every key are lower case.
Edits apply in order, and all or none of them are saved. Anchors, slide numbers,
rows and columns all mean the view's places, before any edit of the call: after
deleting s2, s3 is still the slide the view showed as s3, and a slide the call adds
can't be named. So it is with rows: set the cells of rows the call inserts in
another call, and a set or format after a row or column edit is refused.
An edit whose place an earlier edit of the call changed or removed is refused: a
replace or comment in a paragraph or shape whose text an earlier edit changed, or
any edit of, or after, a slide the call deleted. Make those in separate calls.
Inserts or slides added after the same place keep the order given. A workbook is saved with
every formula calculated. The file is saved over the original only if it still has
the hash, checked again as it is saved; otherwise read it again. --out never saves
over a file already there unless --replace is given, and then only if that file
hasn't changed since the edit was asked for. A document that is a link stays one:
the file it leads to is saved.

FLAGS
    --turn <id|current> compare checkpoint snapshots of a turn (diff)
    --offset <n>      the view's page that starts at item n (read); for a PDF, counted
                      from the first page --pages names
    --hash <hash>     the hash of the view the edits were made from (edit)
    --edit '<json>'   one edit; repeatable (edit)
    --edits <file>    a JSON list of edits, or - for stdin (edit)
    --out <path>      save to this file instead (edit), or draw into this directory
                      (render; default: a directory in the session's scratch)
    --replace         let --out save over a file already there (edit)
    --pages <list>    pages or slides to draw, such as 1,3-5 (render; default: up to 100),
                      or a PDF's pages to read (read; default: from page 1), look at
                      (look; default: up to 100) or compare (check; default: up to 12)
    --json            print omni's answer as JSON: {"version":1,"verb":"read","result":{...}},
                      the same envelope for every verb but look, which shows pictures
                      and takes no --json. A call that fails prints
                      {"version":1,"verb":"read","error":{"kind":"...","message":"..."}}
                      as well as saying why, and exits as it would without --json.
                      kind is usage, unavailable, invalid, stale, unreadable, refused,
                      limit or failed

After a turn that changed an Office document, omni checks it again: it reopens, its
formulas calculate, nothing it had is gone. That check reports what it found; it
puts nothing back. A file a command damaged is recovered from the turn's checkpoint,
with omni revert.

EXIT STATUS
    0 done; 1 diff found a difference, or check found a problem; 2 the call failed;
    64 usage: a flag, a verb or an edit omni doc doesn't take; 69 not in a session, or
    something the call needs isn't here, such as the document engine. The same for
    every verb.
`

// docArgs is what `omni doc` was asked, before a session sees it.
type docArgs = docwire.Args

func runDoc(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, docHelp)
		return exitUsage
	}
	a, err := parseDocArgs(args)
	if err != nil {
		if slices.Contains(args, "--json") {
			fmt.Fprint(os.Stdout, docwire.ErrorJSON(args[0], docwire.KindUsage, err.Error()))
		}
		errorf("%v", err)
		hint("see: omni doc help word, deck, workbook or pdf")
		return exitUsage
	}
	if a.Help {
		if a.HelpFor != "" {
			fmt.Fprint(os.Stdout, docKindHelp[a.HelpFor])
			return exitOK
		}
		fmt.Fprint(os.Stdout, docHelp)
		return exitOK
	}
	// failed prints what --json prints of a call that failed before a session saw it.
	failed := func(kind, message string) {
		if a.Req.JSON {
			fmt.Fprint(os.Stdout, docwire.ErrorJSON(a.Req.Verb, kind, message))
		}
		errorf("%s", message)
	}
	if err := loadEdits(a, os.Stdin); err != nil {
		failed(docwire.KindUsage, err.Error())
		return exitUsage
	}
	if cwd, err := os.Getwd(); err == nil {
		a.Req.Cwd = cwd
	}
	reply, err := docwire.Call(a.Req)
	switch {
	case errors.Is(err, docwire.ErrNoSession):
		failed(docwire.KindUnavailable, "omni doc works only in a command an omni session runs")
		hint("it reaches documents through the session, whose sandboxed worker opens them,")
		hint("and only the files that session can reach.")
		hint("run it from a native session's bash tool, in the foreground")
		return exitUnavailable
	case err != nil:
		failed(docwire.KindUnavailable, "the session didn't answer omni doc")
		hint("a command answers only while the call that started it lasts: run it in the foreground")
		return exitUnavailable
	}
	if reply.Stdout != "" {
		fmt.Fprint(os.Stdout, reply.Stdout)
	}
	if reply.Error != "" {
		errorf("%s", reply.Error)
	}
	return reply.Exit
}

// parseDocArgs reads `omni doc`'s arguments, as the daemon reads them too when it
// previews a plain `omni doc edit` from bash.
func parseDocArgs(args []string) (*docArgs, error) { return docwire.ParseArgs(args) }

// loadEdits reads --edit and --edits into the request: --edits from its file, or
// from stdin for -.
func loadEdits(a *docArgs, stdin io.Reader) error {
	var from io.Reader = stdin
	if a.From != "" && a.From != "-" {
		f, err := os.Open(a.From)
		if err != nil {
			return fmt.Errorf("--edits: can't read %s", a.From)
		}
		defer f.Close()
		from = f
	}
	return a.LoadEdits(from)
}
