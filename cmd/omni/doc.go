package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

const docHelp = `omni doc — read and edit Word, Excel and PowerPoint files, and read PDFs, from a session's commands

USAGE
    omni doc read <file> [--offset <n>] [--json]
    omni doc read <file.pdf> [--pages <list>] [--offset <n>] [--json]
    omni doc edit <file> --hash <hash> --edit '<json>'... [--out <file>] [--json]
    omni doc edit <file> --hash <hash> --edits <file|-> [--out <file>] [--json]
    omni doc render <file> [--pages <list>] [--out <dir>] [--json]
    omni doc look <file.pdf> [--pages <list>]
    omni doc diff <before> <after> [--json]
    omni doc diff --turn <id|current> [--json]
    omni doc check <file> [--json]
    omni doc check <file.pdf> [--pages <list>] [--json]

EXAMPLES
    omni doc read report.docx                    a page of its view, with anchors and its hash
    omni doc read model.xlsx --offset 100        the page that starts at item 100
    omni doc read paper.pdf --pages 40-60        a PDF's pages 40 to 60, a view at a time
    omni doc edit report.docx --hash sha256:... --edit '{"op":"replace","at":"p12","find":"2025","with":"2026"}'
    omni doc edit deck.pptx --hash sha256:... --edits edits.json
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
only those. If the person turned local OCR on (see omni ocr), an OCR model reads
them on this machine, and what it read is labelled as a model's reading. Otherwise pictures of the pages are shown to you
with the command's result, once the person has agreed to send them, as they leave
this machine; a turn shows at most a few. What you read in them isn't the PDF's
text: say so when you use it.

check on a PDF compares its pages as drawn with their text: omni renders each page,
reads the render with OCR (tesseract, where it is installed), and labels text the
page doesn't show [hidden: …] and text it shows differently [mismatch: …]. A PDF
from outside the project is compared this way by default, in the background: its
view says "Visibility unchecked" until it is done, so read it again for the result.

EDITS
    {"op":"replace","at":"p12","find":"old","with":"new"}       Word: keeps the text's formatting
        add "tracked":true to make it a tracked change, and "author" to sign it
    {"op":"insert","after":"p12","text":"...","style":"Heading2"} Word: a paragraph after p12;
        with no style it takes p12's
    {"op":"comment","at":"p12","find":"words","text":"..."}     Word: a comment on those words
    {"op":"set","at":"Sheet1!B2","value":42}                     a workbook's cells; also
        "values":[[1,2],[3,4]] for a range, "formula":"=B2*2", "formulas":[["=A1"]]
    {"op":"recalculate"}                                         a workbook: calculate every formula
    {"op":"replace","at":"s3.sp5","find":"old","with":"new"}     a deck: text in one shape, or
        "at":"s3" for whichever shape on the slide holds it
    {"op":"add-slide","after":"s3"}                              a deck; "after":"start" for first
    {"op":"delete-slide","at":"s3"}
    {"op":"move-slide","at":"s1","after":"s5"}

Every edit names an anchor from the view, and the find must be there exactly once.
Edits apply in order, and all or none of them are saved. A workbook is saved with
every formula calculated. The file is saved over the original only if it still has
the hash, checked again as it is saved; otherwise read it again.

FLAGS
    --turn <id|current> compare checkpoint snapshots of a turn (diff)
    --offset <n>      the view's page that starts at item n (read); for a PDF, counted
                      from the first page --pages names
    --hash <hash>     the hash of the view the edits were made from (edit)
    --edit '<json>'   one edit; repeatable (edit)
    --edits <file>    a JSON list of edits, or - for stdin (edit)
    --out <path>      save to this file instead (edit), or draw into this directory
                      (render; default: a directory in the session's scratch)
    --pages <list>    pages or slides to draw, such as 1,3-5 (render; default: up to 100),
                      or a PDF's pages to read (read; default: from page 1), look at
                      (look; default: up to 100) or compare (check; default: up to 12)
    --json            print omni's answer as JSON

EXIT STATUS
    0 done, 1 the document call failed, 64 usage, 69 not in a session or no engine.
    diff exits 1 when the documents differ and 2 on trouble; check exits 1 when it
    found a problem and 2 on trouble.
`

// docArgs is what `omni doc` was asked, before a session sees it.
type docArgs struct {
	help  bool
	req   docwire.CLIRequest
	edits []string
	from  string // --edits
}

func runDoc(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, docHelp)
		return exitUsage
	}
	a, err := parseDocArgs(args)
	if err != nil {
		errorf("%v\n", err)
		fmt.Fprintf(os.Stderr, "  see: omni doc --help\n")
		return exitUsage
	}
	if a.help {
		fmt.Fprint(os.Stdout, docHelp)
		return exitOK
	}
	if err := a.loadEdits(os.Stdin); err != nil {
		errorf("%v\n", err)
		return exitUsage
	}
	if cwd, err := os.Getwd(); err == nil {
		a.req.Cwd = cwd
	}
	reply, err := docwire.Call(a.req)
	switch {
	case errors.Is(err, docwire.ErrNoSession):
		errorf("omni doc works only in a command an omni session runs\n")
		fmt.Fprintf(os.Stderr, "  it reaches documents through the session, whose sandboxed worker opens them,\n")
		fmt.Fprintf(os.Stderr, "  and only the files that session can reach.\n")
		fmt.Fprintf(os.Stderr, "  run it from a native session's bash tool, in the foreground\n")
		return exitUnavailable
	case err != nil:
		errorf("the session didn't answer omni doc\n")
		fmt.Fprintf(os.Stderr, "  a command answers only while the call that started it lasts: run it in the foreground\n")
		return exitUnavailable
	}
	if reply.Stdout != "" {
		fmt.Fprint(os.Stdout, reply.Stdout)
	}
	if reply.Error != "" {
		errorf("%s\n", reply.Error)
	}
	return reply.Exit
}

func parseDocArgs(args []string) (*docArgs, error) {
	a := &docArgs{}
	verb := args[0]
	switch verb {
	case "--help", "-h", "help":
		a.help = true
		return a, nil
	case "read", "edit", "render", "look", "diff", "check":
	default:
		return nil, fmt.Errorf("there is no omni doc %q: it reads, edits, renders, looks, diffs and checks", verb)
	}
	a.req.Verb = verb
	takes := map[string][]string{
		"read":   {"--offset", "--pages", "--json"},
		"edit":   {"--hash", "--edit", "--edits", "--out", "--json"},
		"render": {"--pages", "--out", "--json"},
		"look":   {"--pages"},
		"diff":   {"--json", "--turn"},
		"check":  {"--pages", "--json"},
	}[verb]
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		if arg == "--help" || arg == "-h" {
			a.help = true
			return a, nil
		}
		if arg == "--" {
			a.req.Files = append(a.req.Files, rest[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			a.req.Files = append(a.req.Files, arg)
			continue
		}
		name, value, inline := strings.Cut(arg, "=")
		known := false
		for _, t := range takes {
			known = known || t == name
		}
		if !known {
			return nil, fmt.Errorf("omni doc %s doesn't take %s", verb, name)
		}
		if name == "--json" {
			if inline {
				return nil, fmt.Errorf("--json takes no value")
			}
			a.req.JSON = true
			continue
		}
		if !inline {
			if i+1 == len(rest) {
				return nil, fmt.Errorf("%s needs a value", name)
			}
			i++
			value = rest[i]
		}
		switch name {
		case "--turn":
			if value == "" {
				return nil, fmt.Errorf("--turn needs a turn id or current")
			}
			a.req.Turn = value
		case "--offset":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("--offset is a number of items, 0 or more, not %q", value)
			}
			a.req.Offset = n
		case "--hash":
			a.req.Hash = value
		case "--edit":
			a.edits = append(a.edits, value)
		case "--edits":
			if a.from != "" {
				return nil, fmt.Errorf("--edits is given once")
			}
			a.from = value
		case "--out":
			a.req.Out = value
		case "--pages":
			pages, err := parsePages(value)
			if err != nil {
				return nil, err
			}
			a.req.Pages = pages
		}
	}
	want := map[string]int{"diff": 2}[verb]
	if want == 0 {
		want = 1
	}
	if verb == "diff" && a.req.Turn != "" {
		want = 0
	}
	if len(a.req.Files) != want {
		if want == 0 {
			return nil, fmt.Errorf("omni doc diff --turn takes no document paths")
		}
		if want == 2 {
			return nil, fmt.Errorf("omni doc diff takes two documents, and got %d", len(a.req.Files))
		}
		return nil, fmt.Errorf("omni doc %s takes one document, and got %d", verb, len(a.req.Files))
	}
	if verb == "edit" {
		if a.req.Hash == "" {
			return nil, fmt.Errorf("omni doc edit needs --hash, from the first line of omni doc read")
		}
		if len(a.edits) == 0 && a.from == "" {
			return nil, fmt.Errorf("omni doc edit needs --edit '<json>' or --edits <file>")
		}
	}
	return a, nil
}

// parsePages reads a list such as 1,3-5.
func parsePages(s string) ([]int, error) {
	var out []int
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(strings.TrimSpace(part), "-")
		a, err := strconv.Atoi(lo)
		b := a
		if err == nil && isRange {
			b, err = strconv.Atoi(hi)
		}
		if err != nil || a < 1 || b < a || b-a > 100 || len(out) > 100 {
			return nil, fmt.Errorf("--pages is a list of pages from 1, such as 1,3-5, not %q", s)
		}
		for p := a; p <= b; p++ {
			out = append(out, p)
		}
	}
	return out, nil
}

// maxEdits bounds an --edits file.
const maxEdits = 4 << 20

// loadEdits reads --edit and --edits into the request, each edit as its JSON.
func (a *docArgs) loadEdits(stdin io.Reader) error {
	for _, e := range a.edits {
		raw, err := editsOf([]byte(e))
		if err != nil {
			return fmt.Errorf("--edit: %v", err)
		}
		a.req.Edits = append(a.req.Edits, raw...)
	}
	if a.from == "" {
		return nil
	}
	var r io.Reader = stdin
	if a.from != "-" {
		f, err := os.Open(a.from)
		if err != nil {
			return fmt.Errorf("--edits: can't read %s", a.from)
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, maxEdits+1))
	if err != nil || len(b) > maxEdits {
		return fmt.Errorf("--edits: can't read %s, or it is over 4 MiB", a.from)
	}
	raw, err := editsOf(b)
	if err != nil {
		return fmt.Errorf("--edits: %v", err)
	}
	a.req.Edits = append(a.req.Edits, raw...)
	return nil
}

// editsOf is one JSON edit, or a list of them.
func editsOf(b []byte) ([]json.RawMessage, error) {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '[' {
		var list []json.RawMessage
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("isn't a JSON list of edits: %v", err)
		}
		return list, nil
	}
	var one json.RawMessage
	if err := json.Unmarshal(b, &one); err != nil || len(one) == 0 || one[0] != '{' {
		return nil, fmt.Errorf("isn't a JSON edit such as {\"op\":\"replace\",...}")
	}
	return []json.RawMessage{one}, nil
}
