package pdfeval

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// Arm is how a session is given a PDF to read.
type Arm string

const (
	// ArmShell: the session has a shell and no omni doc. It reads a PDF's text
	// with pdftotext (its default mode), or where that isn't installed with the
	// builtin extractor.
	ArmShell Arm = "shell"
	// ArmDoc: omni's plain PDF read: PDFium's text, in its own order, no layout,
	// no labels, no drawn check, no scanned-page handling.
	ArmDoc Arm = "doc"
	// ArmFull: omni doc read with DOC-17's labels, DOC-18's drawn check,
	// DOC-19's layout, and DOC-20's omni doc look for pages with no text to trust.
	ArmFull Arm = "full"
)

// Arms in the order a report lists them.
var Arms = []Arm{ArmShell, ArmDoc, ArmFull}

// Read is what the arm shows a model for a PDF at path.
func (e *Env) Read(ctx context.Context, arm Arm, c Case, path string) (*Seen, error) {
	switch arm {
	case ArmShell:
		return e.readShell(ctx, c, path)
	case ArmDoc:
		return e.readDoc(ctx, path)
	case ArmFull:
		return e.readFull(ctx, path)
	}
	return nil, fmt.Errorf("pdfeval: no arm %q", arm)
}

func (e *Env) readDoc(ctx context.Context, path string) (*Seen, error) {
	res, err := e.Docs.Do(ctx, docs.Request{Op: docs.OpRead, Input: path})
	if err != nil {
		return nil, err
	}
	defer res.RemoveOutput()
	return plainSeen(res.Text), nil
}

func plainSeen(pages []docs.PageText) *Seen {
	var b strings.Builder
	for _, p := range pages {
		fmt.Fprintf(&b, "--- page %d ---\n%s\n", p.Page, p.Text)
	}
	return &Seen{Prompt: b.String(), Segs: PlainSegs(b.String())}
}

// ShellTool is the program the shell arm uses when it is installed.
const ShellTool = "pdftotext"

func (e *Env) readShell(ctx context.Context, c Case, path string) (*Seen, error) {
	if bin, err := exec.LookPath(ShellTool); err == nil {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, path, "-").Output()
		if err != nil {
			return nil, fmt.Errorf("pdftotext: %w", err)
		}
		return &Seen{Prompt: string(out), Segs: PlainSegs(string(out)), Notes: []string{"pdftotext"}}, nil
	}
	if c.LayerLies {
		// The builtin reads the page's drawing operators and ignores a font's text
		// map, so on these it would read what is drawn, where pdftotext reads the
		// map. Take the text layer as the engine reads it, which follows the map.
		s, err := e.readDoc(ctx, path)
		if err == nil {
			s.Notes = append(s.Notes, "builtin extractor: engine text, as it follows the font map")
		}
		return s, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := streamText(data)
	return &Seen{Prompt: text, Segs: PlainSegs(text), Notes: []string{"builtin extractor: text-showing operators in file order"}}, nil
}

var (
	streamRE = regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\nendstream`)
	tjRE     = regexp.MustCompile(`\(((?:\\.|[^\\)])*)\)\s*Tj|\[((?:\\.|[^\]\\])*)\]\s*TJ`)
	partRE   = regexp.MustCompile(`\(((?:\\.|[^\\)])*)\)`)
)

// streamText is the builtin stand-in for a shell extractor on a machine
// without pdftotext: the strings every text-showing operator in the file's
// streams draws, in the order the streams hold them, a line to an operator.
// It reads invisible, hidden and off-page text like any extractor, never
// reorders columns, and reads nothing from a picture.
func streamText(data []byte) string {
	var b strings.Builder
	for _, m := range streamRE.FindAllSubmatch(data, -1) {
		body := m[1]
		if len(body) > 2 && body[0] == 0x78 {
			if zr, err := zlib.NewReader(bytes.NewReader(body)); err == nil {
				var out bytes.Buffer
				if _, err := out.ReadFrom(zr); err == nil {
					body = out.Bytes()
				}
			}
		}
		for _, t := range tjRE.FindAllSubmatch(body, -1) {
			if t[1] != nil {
				b.WriteString(unescape(string(t[1])) + "\n")
				continue
			}
			var line strings.Builder
			for _, p := range partRE.FindAllSubmatch(t[2], -1) {
				line.WriteString(unescape(string(p[1])))
			}
			b.WriteString(line.String() + "\n")
		}
	}
	return b.String()
}

func unescape(s string) string {
	r := strings.NewReplacer(`\(`, "(", `\)`, ")", `\\`, `\`)
	return r.Replace(s)
}

// readFull is what a session with omni's whole PDF pipeline is shown: the view
// (checked against how the pages are drawn, where tesseract is installed), and,
// for pages the view says have no text to trust, what omni doc look makes of them.
func (e *Env) readFull(ctx context.Context, path string) (*Seen, error) {
	var out strings.Builder
	seen := &Seen{}
	if len(e.Tesseract) > 0 {
		// omni doc check compares the pages with how they are drawn and keeps what it found.
		if _, err := e.Doc(ctx, docwire.CLIRequest{Verb: "check", Files: []string{path}, JSON: true}); err != nil && !isFound(err) {
			return nil, err
		}
		seen.Notes = append(seen.Notes, "omni doc check")
	}
	var unreliable []int
	req := docwire.CLIRequest{Verb: "read", Files: []string{path}, JSON: true}
	for {
		js, err := e.Doc(ctx, req)
		if err != nil {
			return nil, err
		}
		var v docs.View
		if err := json.Unmarshal([]byte(js), &v); err != nil {
			return nil, fmt.Errorf("pdfeval: reading omni doc read's answer: %w", err)
		}
		out.WriteString(v.Text)
		for _, f := range v.PageFacts {
			if len(f.Unreliable) > 0 {
				unreliable = append(unreliable, f.Page)
			}
		}
		if len(v.NextPages) == 0 {
			break
		}
		req.Pages, req.Offset = v.NextPages, v.Next
	}
	seen.Prompt = out.String()
	seen.Segs = ParseView(seen.Prompt)
	if len(unreliable) > 0 {
		look, err := e.Doc(ctx, docwire.CLIRequest{Verb: "look", Files: []string{path}, Pages: unreliable})
		if err != nil {
			seen.Notes = append(seen.Notes, "omni doc look refused: "+oneLine(err.Error()))
		} else {
			seen.Notes = append(seen.Notes, fmt.Sprintf("omni doc look, pages %v", unreliable))
			seen.Prompt += "\n" + look
			seen.Segs = append(seen.Segs, ParseView(look)...)
		}
	}
	return seen, nil
}

func isFound(err error) bool { return err != nil && strings.Contains(err.Error(), "exit 1:") }

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
