package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/suggest"
)

const requestHelp = `omni session request — print a recorded request, byte for byte

USAGE
    omni session request <session> <exchange>

<session> is the name of a directory under ~/.omni/sessions, or the start of one
that no other begins with, or a path to a session directory. <exchange> is the
number in exchanges.jsonl and in the NNN.response files.

The request goes to stdout exactly as the agent sent it, with nothing added, so
it can be piped to jq or compared with another. Recordings keep requests as
deltas, and this rebuilds the one asked for. An older recording keeps each in an
NNN.request.json file, and this prints that. An exchange that sent no body prints
nothing. This reads the files and doesn't need the daemon.
`

// recordedExchangeLog is the index of a recorded session.
const recordedExchangeLog = "exchanges.jsonl"

// runSessionRequest is "omni session request".
func runSessionRequest(args []string) int {
	var named []string
	for _, arg := range args {
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, requestHelp)
			return exitOK
		case strings.HasPrefix(arg, "-"):
			return usageErr(requestHelp, "unknown flag %q", arg)
		default:
			named = append(named, arg)
		}
	}
	if len(named) != 2 {
		return usageErr(requestHelp, "request takes a session and an exchange number")
	}
	n, err := strconv.Atoi(named[1])
	if err != nil || n < 1 {
		return usageErr(requestHelp, "%q is not an exchange number", named[1])
	}
	dir, err := recordedSessionDir(named[0])
	if err != nil {
		return report(err)
	}
	if err := writeRecordedRequest(os.Stdout, dir, n); err != nil {
		return report(err)
	}
	return exitOK
}

// recordedSessionDir finds a recorded session by directory name, a start of one
// that is unambiguous, or a path.
func recordedSessionDir(arg string) (string, error) {
	if fi, err := os.Stat(arg); err == nil && fi.IsDir() && (filepath.IsAbs(arg) || strings.ContainsRune(arg, filepath.Separator)) {
		return arg, nil
	}
	home, err := config.Home()
	if err != nil {
		return "", &failure{code: exitConfig, msg: err.Error()}
	}
	root := filepath.Join(home, "sessions")
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", &failure{code: exitNoInput, msg: fmt.Sprintf("%s does not exist", root),
				hints: []string{"nothing has been recorded under this omni home", "record a run with: omni --record <agent>"}}
		}
		return "", &failure{code: exitNoInput, msg: err.Error()}
	}
	var names, starts []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		names = append(names, e.Name())
		if e.Name() == arg {
			return filepath.Join(root, arg), nil
		}
		if strings.HasPrefix(e.Name(), arg) {
			starts = append(starts, e.Name())
		}
	}
	switch {
	case arg != "" && len(starts) == 1:
		return filepath.Join(root, starts[0]), nil
	case len(starts) > 1:
		return "", &failure{code: exitUsage, msg: fmt.Sprintf("%q starts more than one session: %s", arg, strings.Join(starts, ", ")),
			hints: []string{"give more of the name"}}
	}
	f := &failure{code: exitNoInput, msg: fmt.Sprintf("no recorded session %q", arg),
		hints: []string{"recorded sessions are the directories under " + root}}
	if near := suggest.Near(arg, names); len(near) > 0 {
		f.hints = append([]string{"did you mean: " + strings.Join(near, ", ")}, f.hints...)
	}
	return "", f
}

// recordedRequestLine is the part of an exchanges.jsonl line this needs.
type recordedRequestLine struct {
	Seq      int           `json:"seq"`
	Type     string        `json:"type"`
	BodyFile string        `json:"body_file"`
	BodyRef  event.BlobRef `json:"body_ref"`
}

// writeRecordedRequest writes the body of exchange n of the session in dir to w.
func writeRecordedRequest(w io.Writer, dir string, n int) error {
	if err := sessionlog.CheckRecording(dir); err != nil {
		return &failure{code: exitNoInput, msg: err.Error()}
	}
	logPath := filepath.Join(dir, recordedExchangeLog)
	f, err := os.Open(logPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &failure{code: exitNoInput, msg: fmt.Sprintf("%s has no %s", dir, recordedExchangeLog),
				hints: []string{"only a session recorded with --record has requests to print", "a native session keeps its calls in its log: see omni attach"}}
		}
		return &failure{code: exitNoInput, msg: err.Error()}
	}
	defer f.Close()

	var line *recordedRequestLine
	last := 0
	// Lines can be long, and a torn last one is how a killed session ends.
	dec := json.NewDecoder(bufio.NewReader(f))
	for {
		var l recordedRequestLine
		if err := dec.Decode(&l); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return &failure{code: exitNoInput, msg: fmt.Sprintf("%s: %v", logPath, err),
				hints: []string{"the index of this recording is damaged"}}
		}
		if l.Type != "request" {
			continue
		}
		last = max(last, l.Seq)
		if l.Seq == n && line == nil {
			line = &l
		}
	}
	if line == nil {
		msg := fmt.Sprintf("session has no exchange %d", n)
		if last == 0 {
			msg = "session recorded no requests"
		}
		f := &failure{code: exitNoInput, msg: msg}
		if last > 0 {
			f.hints = []string{fmt.Sprintf("its exchanges run from 1 to %d", last)}
		}
		return f
	}

	var body []byte
	switch {
	case line.BodyRef != "":
		body, err = sessionlog.NewRequestReader(dir).Get(line.BodyRef)
		if err != nil {
			return &failure{code: exitNoInput, msg: fmt.Sprintf("cannot rebuild request %d: %v", n, err),
				hints: []string{"the file it is stored in is damaged or incomplete"}}
		}
	case line.BodyFile != "":
		body, err = os.ReadFile(filepath.Join(dir, filepath.Clean("/"+line.BodyFile)))
		if err != nil {
			return &failure{code: exitNoInput, msg: fmt.Sprintf("cannot read request %d: %v", n, err)}
		}
	}
	if _, err := w.Write(body); err != nil {
		return &failure{code: exitUnavailable, msg: err.Error()}
	}
	return nil
}
