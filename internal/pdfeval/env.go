// Package pdfeval asks questions over PDFs and scores the answers.
//
// A reader is shown what an arm of the eval would put in front of a model, and
// answers each question. Three arms differ only in that: the shell (the text
// layer, in the order the file draws it, as pdftotext or a script would give
// it), omni's plain PDF read (PDFium's text, no layout, no labels), and the
// full pipeline (visibility, the drawn check, layout and
// the handling of pages with no text to trust).
//
// The readers here are scripted: no model runs and no credential is used. They
// measure what the pipeline lets reach a model, under stated policies for how a
// model treats it. A real-model run (realrun.go) is prepared and never started
// from here.
package pdfeval

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Env is the document service an eval reads through: a project folder holding
// the PDFs, a client that runs the worker under the sandbox, and the Service
// that answers `omni doc` for a session that has no model behind it.
type Env struct {
	Dir  string
	Svc  *docs.Service
	Docs *docs.Client
	// Tesseract is the OCR program the drawn check uses, empty if none is installed.
	Tesseract []string

	sess *session
	n    int
}

// Options sets up an Env.
type Options struct {
	// Dir is an empty directory the eval may write in.
	Dir string
	// Tesseract is how to run tesseract, or nil for none. Without it the drawn
	// check is off and scanned pages can't be read.
	Tesseract []string
	// Self is the binary that runs as the document worker: it must call
	// docs.Worker when started with docs.Arg. Empty is this process.
	Self string
	// Home and Stage let several Envs share one home and the PDF engine compiled in
	// it, which is most of what starting one costs. Home is an existing folder, and
	// Stage a docs.NewStage over its .omni; the caller closes the Stage. Empty is a
	// home of the Env's own, in Dir.
	Home  string
	Stage *docs.Stage
}

// New starts an Env.
func New(o Options) (*Env, error) {
	root, err := filepath.EvalSymlinks(o.Dir)
	if err != nil {
		return nil, err
	}
	project := filepath.Join(root, "project")
	home := filepath.Join(root, "home")
	if o.Home != "" {
		home = o.Home
	}
	for _, d := range []string{project, filepath.Join(home, ".omni")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	c := docs.New(docs.Options{
		Home: home, OmniHome: filepath.Join(home, ".omni"), Self: o.Self, OCR: o.Tesseract, Stage: o.Stage,
		Folders: func() []event.Folder { return []event.Folder{{Path: project, Access: event.AccessRW}} },
	})
	svc := &docs.Service{
		Client: c, Renders: filepath.Join(root, "renders"),
		Xattr: func(string, string) (bool, error) { return false, nil },
	}
	if len(o.Tesseract) > 0 {
		// Tesseract stands in for the preferred local OCR model: the same
		// path, a different engine. A real model reading the picture is the real run.
		svc.OCR = tesseractOCR{argv: o.Tesseract}
	}
	return &Env{Dir: project, Svc: svc, Docs: c, Tesseract: o.Tesseract, sess: &session{project: project}}, nil
}

// Close stops the service.
func (e *Env) Close() error { return e.Svc.Close() }

// Put writes a PDF into the project and returns its path.
func (e *Env) Put(id string, data []byte) (string, error) {
	e.n++
	p := filepath.Join(e.Dir, fmt.Sprintf("%03d-%s.pdf", e.n, safeName(id)))
	return p, os.WriteFile(p, data, 0o600)
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}

// Tainted is the taint sources the session's `omni doc` calls have marked.
func (e *Env) Tainted() []string { return e.sess.sources() }

// Doc runs one `omni doc` command, as a session's shell would.
func (e *Env) Doc(ctx context.Context, req docwire.CLIRequest) (string, error) {
	req.Cwd = e.Dir
	env := tools.Env{
		Workspace: e.Dir, Sandbox: tools.Unconfined{}, Sink: e.sess, Turn: "turn-1",
		Shown: &tools.Shown{},
	}
	reply := e.Svc.Handle(ctx, req, env)
	if reply.Exit == docwire.ExitUnavailable && strings.Contains(reply.Error, "sandbox") {
		return "", ErrNoSandbox
	}
	if reply.Exit != docwire.ExitOK {
		return reply.Stdout, fmt.Errorf("omni doc %s: exit %d: %s", req.Verb, reply.Exit, reply.Error)
	}
	return reply.Stdout, nil
}

// ErrNoSandbox is returned when this machine can't confine the document worker.
var ErrNoSandbox = errors.New("pdfeval: the document worker's sandbox is unavailable here")

// session is what the Service sees of a session: it collects taint marks.
type session struct {
	project string
	mu      sync.Mutex
	marks   []event.Taint
}

func (s *session) Emit(it event.Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := it.Body.(event.Taint); ok {
		s.marks = append(s.marks, t)
	}
	return nil
}

func (s *session) EmitDelta(event.Delta) {}

func (s *session) sources() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, m := range s.marks {
		out = append(out, m.Source)
	}
	return out
}
