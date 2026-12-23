package main

// docKindHelp is `omni doc help <kind>`: one page for one kind of file, short
// enough to read before the first call on it. A model given the whole help
// guesses at shapes; given a page of the edits it can make, and a plain list of
// what can't be done, it neither guesses nor goes looking for another program.
var docKindHelp = map[string]string{
	"word": `omni doc help word — a Word document (.docx)

    omni doc read cv.docx                    paragraphs p1, p2..., and the hash
    omni doc edit cv.docx --hash <hash> --edit '<json>' [--edit '<json>'...]
    omni doc render cv.docx                  the pages as PNG: the only way to look

EDITS
    {"op":"replace","at":"p12","find":"old words","with":"new words"}
        keeps the words' formatting; "with":"" removes them, and a paragraph
        left with no text goes. "tracked":true makes it a tracked change, and
        "author":"..." signs it, on replace, insert and comment
    {"op":"insert","after":"p12","text":"one line\nanother line"}
        each line a paragraph after p12. It looks like its neighbours: beside
        a bulleted list it is an item of that list. "like":"p3" gives it p3's
        look and its bullet; "style":"Heading 2" a style of the document's.
        Give the words alone: omni adds the bullet, whether Word draws it or
        it is typed, as where read shows "•" in the text
    {"op":"delete","at":"p12"}               removes the paragraph
    {"op":"comment","at":"p12","find":"words","text":"..."}

RECIPES
    a new bullet:     insert after the last item of the list
    a new job:        its title and its bullets in one call, both after the line
                      above. "like" is a title and a bullet already there:
        --edit '{"op":"insert","after":"p3","text":"Role, Place (2026 to now)","like":"p4"}'
        --edit '{"op":"insert","after":"p3","text":"First duty\nSecond duty","like":"p5"}'
    a new section:    insert "Heading" with "like" an existing heading, then
                      its paragraphs with "like" a body paragraph
    reword a line:    replace with the whole sentence as "find"

Anchors are the view's places before any edit of the call. The answer gives the
new hash and the new paragraphs' anchors: make the next edit with them, without
reading again. Paragraphs below an insert or a delete have moved on or back.
Don't make backup copies: omni keeps a checkpoint of every turn.

CAN'T BE DONE
    headers, footers, footnotes, text boxes, images, tables' shape, page
    layout. omni can't do these, and no other tool on this Mac will be used
    for them: don't install anything or write the file by hand. Tell the
    person which part wasn't done.
`,
	"deck": `omni doc help deck — a PowerPoint deck (.pptx)

    omni doc read deck.pptx                  slides s1, s2... and shapes s1.sp4, and the hash
    omni doc edit deck.pptx --hash <hash> --edit '<json>' [--edit '<json>'...]
    omni doc render deck.pptx --pages 2      slides as PNG: the only way to look

EDITS
    {"op":"set-text","at":"s3.sp5","text":"line\nline"}
        all of a shape's text, a line a paragraph. In a bulleted placeholder
        don't type "•" or "-": it draws its own
    {"op":"replace","at":"s3.sp5","find":"old","with":"new"}   "at":"s3" for any shape on it
    {"op":"add-slide","after":"s3","layout":"Title and Content"}
        a slide with its layout's empty placeholders; no layout takes s3's.
        "after":"start" for first
    {"op":"delete-slide","at":"s3"}
    {"op":"move-slide","at":"s1","after":"s5"}
    {"op":"chart","at":"s3.sp6","categories":["Jul","Aug"],"series":[{"name":"Signups","values":[1,2]}]}
        a chart's data, every series in order

RECIPES
    a new slide:  add-slide alone first. Its answer names the new
                  placeholders (s4.sp2 "Title 1", s4.sp3 ...); set-text them in
                  the next call. A slide can't be named in the call that adds it.
                  Its text takes the look of the same placeholder on other slides.

The answer gives the new hash: make the next edit with it, without reading again
unless slides were added or removed before the ones you name. Don't make backup
copies: omni keeps a checkpoint of every turn.

CAN'T BE DONE
    new shapes, pictures, colours or fonts, animations, a new chart, notes.
    omni can't do these, and no other tool on this Mac will be used for them:
    don't install anything or write the file by hand. Tell the person which
    part wasn't done.
`,
	"workbook": `omni doc help workbook — an Excel workbook (.xlsx)

    omni doc new book.xlsx                   an empty workbook, Sheet1
    omni doc read book.xlsx                  rows of cells by address, and the hash
    omni doc edit book.xlsx --hash <hash> --edit '<json>' [--edit '<json>'...]

EDITS
    {"op":"set","at":"Sheet1!B2","value":42}
        also "values":[[1,2],[3,4]] for a range, "formula":"=B2*2",
        "formulas":[["=A2*2"],["=A3*2"]]. Rows as wide as the range, null for
        an empty cell. A new column's header takes the header row's look
    {"op":"format","at":"Sheet1!B2:B9","number":"#,##0.00"}   also "0.0%", "yyyy-mm-dd"
    {"op":"add-chart","at":"Sheet1!A1:C7","type":"column","title":"Sales"}
        the first column the labels, the first row the series' names; "type"
        is column, bar, line or pie. It goes beside the cells. Every column
        after the first is a series on one scale: same unit only
    {"op":"add-sheet","name":"Summary","after":"Sheet1"}
    {"op":"insert-rows","at":"Sheet1!5:7"}   {"op":"delete-rows","at":"Sheet1!5"}
    {"op":"insert-columns","at":"Sheet1!C"}  {"op":"delete-columns","at":"Sheet1!C:D"}
    {"op":"recalculate"}                     on its own

RECIPES
    a new workbook:  new, then one edit with every --edit: add-sheet, its
                     cells and their formats. The person may be asked about
                     each call, so make few
    a table:         one set over the whole range, header row and all, never a
                     call per row. A person who is asked must see it all in a
                     dialog: 40 short cells or 3 wide rows. Set more in blocks
                     of whole rows, formats after, with no scratch files
    a total column:  set the header cell and the column's formulas in one call
    a chart:         add-chart over the labels and the values, headers included. For columns
                     not side by side, or in two units, set a small block of
                     them (labels first) and chart that. Read shows a "chart"
                     line; never edit chart XML by hand

A workbook can't be drawn: read shows each formula's value, and is how to check
it. The workbook is saved with every formula calculated. The answer gives the
new hash: make the next edit with it, without reading again. Don't make backup
copies: omni keeps a checkpoint of every turn.

CAN'T BE DONE
    fills, fonts and borders of their own, conditional formats, pivot tables,
    macros, changing a chart already there. omni can't do these, and no other
    tool on this Mac will be used for them: don't install anything or write
    the file by hand. Tell the person which part wasn't done.
`,
	"pdf": `omni doc help pdf — a PDF

    omni doc read form.pdf [--pages 1-5]     the pages' text, its form fields, their values and choices
    omni doc edit form.pdf --hash <hash> --out filled.pdf --edit '{"op":"fill","fields":{...}}'
                                             fill the form's fields into a new copy
    omni doc render form.pdf --pages 1       pages as PNG: the only way to look
    omni doc look scan.pdf --pages 1-4       read a scan's pages, which have no text
    omni doc check form.pdf                  do the pages as drawn show their text?

The only change omni makes to a PDF is filling in a form that has fields. It is
never changed in place: the filled form is a new file, --out, and the person's
own copy stays as it is. Without --out the call is refused.

RECIPES
    fill in a form:  read the form: each field is listed with its name, its kind
                     (text, check box, radio button, combo box, list box), whether
                     it is read-only or required, and the choices of those that
                     have them. Then ONE edit with every field the person gave
                     you, by the name read shows:
                       omni doc edit form.pdf --hash sha256:... --out "form filled.pdf" \
                         --edit '{"op":"fill","fields":{"Full name":"Maren Holloway","Newsletter":true,"Plan":"Family","Branch":"Eastside"}}'
                     text and choices take text, a check box takes true or false,
                     a radio group, drop-down or list box takes one of its choices
                     (a choice not in the list is refused with the list). A
                     multi-line field takes \n. "" empties a field. Names match
                     exactly. If any field can't be filled nothing is written and
                     the answer names each one: fix them and run the call again.
                     Then render page 1 of the new file and look at it.
    ask first:       if the person hasn't given a value the form needs, ask them
                     in one message for all of them, and leave the rest alone.
                     Never invent a value, and don't fill read-only or hidden
                     fields: they are refused.
    a flat page:     a PDF with no form fields (a scan, or a page whose blanks are
                     only drawn) can't be filled. Say so in one plain line, and
                     that they can type onto it in Preview (the Markup toolbar's
                     Text tool) or print it. Offer to read the page and say what
                     each blank asks for.

CAN'T BE DONE
    a signed form, a password-protected one, an older XFA form, and any other
    change to a PDF: editing its text, signing, merging, splitting, adding pages.
    omni can't do these, and no other tool on this Mac will be used for them:
    don't install anything, look for other programs, or write a PDF by hand. Tell
    the person plainly that it wasn't done.
`,
}
