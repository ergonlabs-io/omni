package docwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Args is what `omni doc` was asked, before a session sees it. The CLI parses its
// own argv with ParseArgs, and so does the daemon when it reads a plain `omni doc
// edit` out of a bash command to preview it: one parser, so the two can't read the
// same words differently.
type Args struct {
	Help bool
	// HelpFor is the kind of file `omni doc help <kind>` asked about: word,
	// deck, workbook or pdf. Empty for the whole help.
	HelpFor string
	Req     CLIRequest
	// Edits are the --edit values, as typed. From is --edits: a file, or - for stdin.
	Edits []string
	From  string
}

// MaxEdits bounds an --edits file.
const MaxEdits = 4 << 20

// ParseArgs reads `omni doc`'s arguments, the verb first. Edits stay as typed until
// LoadEdits.
func ParseArgs(args []string) (*Args, error) {
	a := &Args{}
	if len(args) == 0 {
		return nil, fmt.Errorf("omni doc needs a verb: new, read, edit, render, look, diff or check. Run omni doc help word, deck, workbook or pdf for what each kind of file takes")
	}
	verb := args[0]
	switch verb {
	case "--help", "-h", "help":
		a.Help = true
		if verb == "help" && len(args) > 1 {
			kind, ok := helpKinds[strings.ToLower(strings.TrimPrefix(args[1], "."))]
			if !ok || len(args) > 2 {
				return nil, fmt.Errorf("omni doc help takes one of word, deck, workbook or pdf, or nothing for the whole help")
			}
			a.HelpFor = kind
		}
		return a, nil
	case "new", "read", "edit", "render", "look", "diff", "check":
	default:
		return nil, verbError(verb)
	}
	a.Req.Verb = verb
	takes := map[string][]string{
		"new":    {"--json"},
		"read":   {"--offset", "--pages", "--json"},
		"edit":   {"--hash", "--edit", "--edits", "--out", "--replace", "--json"},
		"render": {"--pages", "--out", "--json"},
		"look":   {"--pages"},
		"diff":   {"--json", "--turn"},
		"check":  {"--pages", "--json"},
	}[verb]
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		if arg == "--help" || arg == "-h" {
			a.Help = true
			return a, nil
		}
		if arg == "--" {
			a.Req.Files = append(a.Req.Files, rest[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			a.Req.Files = append(a.Req.Files, arg)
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
		if name == "--json" || name == "--replace" {
			if inline {
				return nil, fmt.Errorf("%s takes no value", name)
			}
			a.Req.JSON = a.Req.JSON || name == "--json"
			a.Req.Replace = a.Req.Replace || name == "--replace"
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
			a.Req.Turn = value
		case "--offset":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("--offset is a number of items, 0 or more, not %q", value)
			}
			a.Req.Offset = n
		case "--hash":
			a.Req.Hash = value
		case "--edit":
			a.Edits = append(a.Edits, value)
		case "--edits":
			if a.From != "" {
				return nil, fmt.Errorf("--edits is given once")
			}
			a.From = value
		case "--out":
			a.Req.Out = value
		case "--pages":
			pages, err := ParsePages(value)
			if err != nil {
				return nil, err
			}
			a.Req.Pages = pages
		}
	}
	want := map[string]int{"diff": 2}[verb]
	if want == 0 {
		want = 1
	}
	if verb == "diff" && a.Req.Turn != "" {
		want = 0
	}
	if len(a.Req.Files) != want {
		if want == 0 {
			return nil, fmt.Errorf("omni doc diff --turn takes no document paths")
		}
		if want == 2 {
			return nil, fmt.Errorf("omni doc diff takes two documents, and got %d", len(a.Req.Files))
		}
		return nil, fmt.Errorf("omni doc %s takes one document, and got %d", verb, len(a.Req.Files))
	}
	if verb == "edit" {
		if a.Req.Hash == "" {
			return nil, fmt.Errorf("omni doc edit needs --hash, from the first line of omni doc read")
		}
		if len(a.Edits) == 0 && a.From == "" {
			return nil, fmt.Errorf("omni doc edit needs --edit '<json>' or --edits <file>")
		}
	}
	return a, nil
}

// ParsePages reads a list such as 1,3-5.
func ParsePages(s string) ([]int, error) {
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

// LoadEdits puts --edit and then --edits into the request, each edit as its JSON.
// from is what --edits names, already opened by the caller, and is read only when
// there is an --edits.
func (a *Args) LoadEdits(from io.Reader) error {
	for _, e := range a.Edits {
		raw, err := EditsOf([]byte(e))
		if err != nil {
			return fmt.Errorf("--edit: %v", err)
		}
		a.Req.Edits = append(a.Req.Edits, raw...)
	}
	if a.From == "" {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(from, MaxEdits+1))
	if err != nil || len(b) > MaxEdits {
		return fmt.Errorf("--edits: can't read %s, or it is over 4 MiB", a.From)
	}
	raw, err := EditsOf(b)
	if err != nil {
		return fmt.Errorf("--edits: %v", err)
	}
	a.Req.Edits = append(a.Req.Edits, raw...)
	return nil
}

// EditsOf is one JSON edit, or a list of them.
func EditsOf(b []byte) ([]json.RawMessage, error) {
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

// helpKinds are the names a model gives a kind of file, for omni doc help.
var helpKinds = map[string]string{
	"word": "word", "docx": "word", "doc": "word", "document": "word",
	"deck": "deck", "pptx": "deck", "powerpoint": "deck", "slides": "deck", "presentation": "deck",
	"workbook": "workbook", "xlsx": "workbook", "excel": "workbook", "spreadsheet": "workbook", "sheet": "workbook",
	"pdf": "pdf",
}

// verbSynonyms are the verbs a model reaches for, and the one omni doc has.
var verbSynonyms = map[string]string{
	"open": "read", "view": "read", "show": "read", "cat": "read", "extract": "read", "get": "read", "inspect": "read", "info": "read",
	"write": "edit", "update": "edit", "modify": "edit", "fill": "edit", "set": "edit", "change": "edit", "insert": "edit", "add": "edit", "append": "edit", "replace": "edit", "delete": "edit",
	"convert": "render", "export": "render", "draw": "render", "preview": "render", "screenshot": "render",
	"create": "new", "make": "new", "init": "new",
	"compare": "diff", "verify": "check", "validate": "check",
}

// verbError says what omni doc takes instead of verb, as the call that would
// work: a model that gave a file first, or a word omni doc spells another way,
// gets the command to run rather than a list to guess from.
func verbError(verb string) error {
	if want, ok := verbSynonyms[strings.ToLower(verb)]; ok {
		return fmt.Errorf("there is no omni doc %s: use omni doc %s. The verbs are new, read, edit, render, look, diff and check", strconv.Quote(verb), want)
	}
	if strings.ContainsAny(verb, "./") {
		return fmt.Errorf("omni doc needs a verb before the file. To see it: omni doc read %s", strconv.Quote(verb))
	}
	return fmt.Errorf("there is no omni doc %s: the verbs are new, read, edit, render, look, diff and check. Run omni doc help word, deck, workbook or pdf for what each kind of file takes", strconv.Quote(verb))
}
