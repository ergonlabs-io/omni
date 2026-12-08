// Package docwire is how `omni doc`, inside a session's sandbox, reaches the
// daemon that serves it.
//
// `omni doc` runs inside a session's sandbox, where the document worker can't: the
// worker needs the staged engine, which is on the sandbox's floor, and a sandbox
// of its own. So the session's bash tool gives every command it runs one end of a
// Unix socket pair, as descriptor DocFD names, and serves `omni doc` from the
// daemon on the other end, for that command, that session and that call alone.
// When the call ends, so does the serving: a command left running in the
// background gets no answer.
//
// Nothing has to be found by name: there is no path for another session or process
// to reach, and nothing in the sandbox's rules changes. A command's children
// inherit the descriptor, so a script that runs `omni doc` works too, and several
// can run at once: each `omni doc` makes a socket pair of its own and passes one
// end down the shared one with the single byte that carries it, so no two
// conversations interleave. The daemon answers on that end, and the shared socket
// carries nothing else.
//
// A conversation is one request and one reply, each a frame: four bytes of
// length, big-endian, then that much JSON.
package docwire

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// DocFD is the environment variable that names the descriptor.
const DocFD = "OMNI_DOC_FD"

// maxFrame bounds a request or a reply. A reply holds one page of a view, or a
// diff, which has its own bound.
const maxFrame = 8 << 20

// CLIRequest is one `omni doc` command, as the daemon gets it. Paths are as they
// were typed; Cwd is where the command ran, inside the sandbox.
type CLIRequest struct {
	Turn  string            `json:"turn,omitempty"`
	Verb  string            `json:"verb"`
	Cwd   string            `json:"cwd"`
	Files []string          `json:"files"`
	Hash  string            `json:"hash,omitempty"`
	Edits []json.RawMessage `json:"edits,omitempty"`
	// Out is where an edit saves or a render draws, instead of the default.
	Out string `json:"out,omitempty"`
	// Replace lets an edit's --out save over a file already there.
	Replace bool  `json:"replace,omitempty"`
	Offset  int   `json:"offset,omitempty"`
	Pages   []int `json:"pages,omitempty"`
	JSON    bool  `json:"json,omitempty"`
}

// CLIReply is what `omni doc` prints and how it exits. Error is omni's sentence,
// printed on stderr after "omni: ".
type CLIReply struct {
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Exit codes, one scheme for every verb, as diff(1) and grep(1) have it: 1 is an
// answer and never a failure, and every failure is 2 or above.
const (
	ExitOK = 0
	// ExitFound is diff finding the documents differ, or check finding a problem.
	// Only those two verbs exit with it, and they print their answer.
	ExitFound = 1
	// ExitFailed is any verb that couldn't do what was asked: a document that won't
	// open, an edit refused, a hash that changed. omni's sentence says why.
	ExitFailed      = 2
	ExitUsage       = 64 // EX_USAGE: a flag, an edit or a verb omni doc doesn't take
	ExitUnavailable = 69 // EX_UNAVAILABLE: not in a session, or something the call needs isn't here
)

// JSONVersion is the version of what --json prints. Every verb that takes --json
// prints the same envelope: {"version":1,"verb":"read","result":{...}} for an
// answer, where result is that verb's own, and {"version":1,"verb":"read",
// "error":{"kind":"stale","message":"..."}} for a call that failed, which exits as
// it would without --json. Within a version, fields are only added.
const JSONVersion = 1

// JSONAnswer is the envelope --json prints. It holds a result or an error.
type JSONAnswer struct {
	Version int             `json:"version"`
	Verb    string          `json:"verb"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *JSONError      `json:"error,omitempty"`
}

// JSONError is a call that failed. Message is omni's sentence, the one on stderr.
type JSONError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func (e *JSONError) Error() string { return e.Message }

// The kinds a JSONError has. They are part of what --json prints: one is only
// ever added, with a new version if a call's kind changes.
const (
	KindUsage       = "usage"       // exit 64: a flag, a verb or an edit omni doc doesn't take
	KindUnavailable = "unavailable" // exit 69: something the call needs isn't here
	KindInvalid     = "invalid"     // the request can't be done to this document
	KindStale       = "stale"       // the document changed since the hash given: read it again
	KindUnreadable  = "unreadable"  // it isn't a document omni can open
	KindRefused     = "refused"     // the document breaks a rule for hostile files, and wasn't opened
	KindLimit       = "limit"       // the call ran out of time, memory or size
	KindFailed      = "failed"      // anything else
)

// ErrorJSON is what a failed call prints with --json.
func ErrorJSON(verb, kind, message string) string {
	b, err := json.MarshalIndent(JSONAnswer{Version: JSONVersion, Verb: verb, Error: &JSONError{Kind: kind, Message: message}}, "", "  ")
	if err != nil {
		return ""
	}
	return string(b) + "\n"
}

// DecodeJSON reads what --json printed into v, the verb's own answer, and refuses a
// version it doesn't know. A call that failed gives its *JSONError.
func DecodeJSON(stdout string, v any) error {
	var a JSONAnswer
	if err := json.Unmarshal([]byte(stdout), &a); err != nil {
		return err
	}
	if a.Version != JSONVersion {
		return fmt.Errorf("omni doc --json is version %d, and this reads version %d", a.Version, JSONVersion)
	}
	if a.Error != nil {
		return a.Error
	}
	return json.Unmarshal(a.Result, v)
}

// WriteFrame writes v as one frame.
func WriteFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > maxFrame {
		return errors.New("frame too large")
	}
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(b)))
	if _, err := w.Write(append(head[:], b...)); err != nil {
		return err
	}
	return nil
}

// ReadFrame reads one frame into v.
func ReadFrame(r io.Reader, v any) error {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(head[:])
	if n > maxFrame {
		return errors.New("frame too large")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
