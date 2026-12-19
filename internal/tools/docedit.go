package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
)

// EditPreviewer is a session's documents that can make an `omni doc edit` on a
// private copy before anyone is asked about it: docs.Service is one.
type EditPreviewer interface {
	PreviewEdit(ctx context.Context, req docwire.CLIRequest, env Env) (EditPreview, error)
}

// PreviewBashEdit previews a bash call that is one plain `omni doc edit` and
// nothing else, perhaps after one `cd` to an absolute folder, so the question about
// it can show the change. It returns nil, and no error, for anything else: a line it
// can't read for certain, a call that isn't a plain foreground command, a session
// whose documents can't preview, or an edit the engine couldn't make. Those are asked
// about as before, as a command, and run as one on a yes.
//
// An edit that can't be made as it stands, as `omni doc` would say before changing
// anything (no --hash, edits that don't fit the document, a document changed since
// its hash), is an *EditRefused: the call ends with omni doc's own words, and nobody
// is asked about a step that could only fail. That only ever asks less: nothing runs.
// Any other error is ctx's end.
//
// A preview is the whole of the edit: what a yes puts in place is its copy, by
// RunPreviewed, and the command itself never runs, its cd included. So --edits is
// read once, here, and what it said then is what the person saw and what is written.
func PreviewBashEdit(ctx context.Context, call Call, env Env) (EditPreview, error) {
	pv, ok := env.Documents.(EditPreviewer)
	if !ok {
		return nil, nil
	}
	req, ok, err := plainDocEdit(call.Input, env)
	if err != nil {
		return nil, &EditRefused{Reason: refusal(env, err.Error())}
	}
	if !ok {
		return nil, nil
	}
	p, err := pv.PreviewEdit(ctx, req, env)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// With --out, omni doc's refusal can say whether a file is already there,
		// which the agent hasn't been let read: that one is asked about as a command.
		// The words of a refusal can quote an edits file, so they're redacted as a
		// command's output would be.
		var c interface{ CannotApply() bool }
		if errors.As(err, &c) && c.CannotApply() && req.Out == "" {
			return nil, &EditRefused{Reason: refusal(env, err.Error())}
		}
		return nil, nil
	}
	return p, nil
}

func refusal(env Env, reason string) string {
	if env.Secrets == nil {
		return reason
	}
	return env.Secrets.Redact(reason)
}

// EditRefused is an `omni doc edit` that couldn't be made as it stands, so nobody was
// asked about it and nothing changed. Reason is omni doc's own words.
type EditRefused struct{ Reason string }

func (e *EditRefused) Error() string {
	return "omni doc edit: " + strings.TrimSpace(e.Reason) + " Nobody was asked and nothing was changed: fix the command and run it again."
}

// plainDocEdit reads a bash call as an `omni doc edit` request, as `omni doc` would
// have sent it from where the command runs, when the call is one such command and
// no more. ok says it is one; an error says it is one that `omni doc` would refuse
// before changing anything.
func plainDocEdit(input json.RawMessage, env Env) (docwire.CLIRequest, bool, error) {
	var in bashInput
	if err := decode(input, &in); err != nil {
		return docwire.CLIRequest{}, false, nil
	}
	if in.Task != "" || in.Background || in.TTY || in.Escalate != EscalateNone || in.Watch != "" ||
		in.Stdin != "" || in.Signal != "" || in.Offset != nil || env.Workspace == "" || env.Sandbox == nil {
		return docwire.CLIRequest{}, false, nil
	}
	cwd, words, ok := DocCommand(in.Command, env.Workspace)
	if !ok || len(words) < 3 || words[2] != "edit" {
		return docwire.CLIRequest{}, false, nil
	}
	if cwd != env.Workspace {
		// The cd would fail, and the edit with it, for a folder that isn't one the
		// session can read: then the command is asked about as it is.
		if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() || env.Sandbox.CheckRead(cwd) != nil {
			return docwire.CLIRequest{}, false, nil
		}
	}
	a, err := docwire.ParseArgs(words[2:])
	if err != nil {
		return docwire.CLIRequest{}, false, err
	}
	if a.Help {
		return docwire.CLIRequest{}, false, nil
	}
	a.Req.Cwd = cwd
	if err := loadEditsFile(a, env); err != nil {
		return docwire.CLIRequest{}, false, err
	}
	return a.Req, true, nil
}

// DocCommand reads a command line that is one plain `omni doc ...` and nothing else,
// perhaps after one `cd <folder> &&` to an absolute folder, as its words and the folder
// it runs in: that folder, or the workspace. Models write the cd out of habit, to the
// folder they are already in. Only an absolute folder is read, as a relative one could
// be found through CDPATH, and only a plain one (plainWords).
func DocCommand(command, workspace string) (cwd string, words []string, ok bool) {
	cwd = workspace
	if i := strings.Index(command, "&&"); i >= 0 && strings.HasPrefix(strings.TrimLeft(command, " \t"), "cd ") {
		cd, ok := plainWords(command[:i])
		if !ok || len(cd) != 2 || cd[0] != "cd" || !filepath.IsAbs(cd[1]) {
			return "", nil, false
		}
		cwd, command = filepath.Clean(cd[1]), command[i+2:]
	}
	words, ok = plainWords(command)
	if !ok || len(words) < 3 || words[0] != "omni" || words[1] != "doc" || cwd == "" {
		return "", nil, false
	}
	return cwd, words, true
}

// WritesDocument says a bash call is a plain `omni doc new` or `omni doc edit`
// (DocCommand), which writes a document where the command names it: the person's
// folder, as a rule. The unasked lane can write only its own folder, so such a call
// is asked about rather than run there to fail.
func WritesDocument(input json.RawMessage) bool {
	var in bashInput
	if decode(input, &in) != nil {
		return false
	}
	_, words, ok := DocCommand(in.Command, string(filepath.Separator))
	return ok && (words[2] == "new" || words[2] == "edit")
}

// loadEditsFile reads --edit, and --edits from its file as the command would have
// read it, from where it runs, and only a file the session can read. Stdin is the
// command's own, which bash closes, so an --edits - isn't read here.
func loadEditsFile(a *docwire.Args, env Env) error {
	if a.From == "" {
		return a.LoadEdits(strings.NewReader(""))
	}
	if a.From == "-" {
		return errors.New("--edits - reads the command's stdin, which bash closes: give the edits with --edit, or in a file")
	}
	path, err := resolve(a.Req.Cwd, a.From)
	if err != nil {
		return err
	}
	if err := env.Sandbox.CheckRead(path); err != nil {
		return fmt.Errorf("--edits: %s can't be read here", a.From)
	}
	f, _, err := openRegular(path)
	if err != nil {
		return fmt.Errorf("--edits: %s can't be read", a.From)
	}
	defer f.Close()
	if _, err := checkOpened(env.Sandbox, path, f); err != nil {
		return fmt.Errorf("--edits: %s can't be read here", a.From)
	}
	return a.LoadEdits(f)
}

// plainWords splits a line into words when it is one simple command whose words are
// all there in its text, and says ok only then: nothing for the shell to expand,
// substitute, redirect, glob, chain or run in the background. Single quotes are
// taken as they are, and double quotes only when nothing in them is special. Any
// other byte that isn't plainly part of a word, a newline or a backslash included,
// means the line isn't read.
func plainWords(s string) ([]string, bool) {
	var words []string
	var w strings.Builder
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			if inWord {
				words = append(words, w.String())
				w.Reset()
				inWord = false
			}
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			w.WriteString(s[i+1 : i+1+end])
			i += end + 1
			inWord = true
		case c == '"':
			end := strings.IndexByte(s[i+1:], '"')
			if end < 0 {
				return nil, false
			}
			body := s[i+1 : i+1+end]
			if strings.ContainsAny(body, "$`\\!") {
				return nil, false
			}
			w.WriteString(body)
			i += end + 1
			inWord = true
		case plainByte(c):
			w.WriteByte(c)
			inWord = true
		default:
			return nil, false
		}
	}
	if inWord {
		words = append(words, w.String())
	}
	return words, len(words) > 0
}

// plainByte is a byte that means only itself in an unquoted word, wherever it is.
func plainByte(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("-_./:=,@%+", c) >= 0
}

// RunPreviewed is a bash call that PreviewBashEdit previewed and a person then said
// yes to, with the change in front of them. The shell doesn't run: what goes in
// place is exactly the copy that was shown, by p's Commit, and only if the document
// is as it was when it was shown. The call reads as the command would have, with
// omni doc's words and exit status.
func (b *Bash) RunPreviewed(ctx context.Context, call Call, env Env, p EditPreview) (Result, error) {
	var in bashInput
	_ = decode(call.Input, &in)
	info := CallInfo{Kind: event.ToolKindExecute, Title: title(in.Command)}
	return Report(call, env, info, func() (Result, error) {
		if err := ctx.Err(); err != nil {
			p.Discard()
			return Result{}, err
		}
		started := time.Now()
		text, err := p.Commit()
		code := docwire.ExitOK
		if err != nil {
			// text is what --json prints of a failure, when the edit asked for it.
			text, code = text+"omni: "+err.Error()+"\n", docwire.ExitFailed
		}
		out := newCapture(maxBashOutput, b.OutputDir)
		out.redact = env.Secrets.output()
		_, _ = out.Write([]byte(text))
		out.close()
		snap := out.snapshot()
		res := bashOutput{
			Output:      snap.text,
			ExitCode:    &code,
			WallMs:      time.Since(started).Milliseconds(),
			OutputBytes: snap.total,
			OutputFile:  snap.file,
			Note:        "omni put in place the edit a person was shown and agreed to; the command itself didn't run",
		}
		if snap.changed {
			res.Note += "; " + RedactedNote
		}
		result, err := success(res)
		result.IsError = code != docwire.ExitOK
		return result, err
	})
}
