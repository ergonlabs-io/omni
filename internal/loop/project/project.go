// Package project turns a session's log into the next model request.
//
// Project is a pure function of the log and a projection version: it reads no
// clock, environment or file, so the same log gives the same bytes. Anything
// volatile reaches the model only because something logged it, and it lands in
// the tail as a user item. The frozen prefix comes from a ContextPrefix item
// and sits first in the body, so its hash covers what is actually sent.
//
// A log is never edited to make a request valid. Repairs happen here, on the
// way out, and a released version never changes its output: a session that a
// rule has wedged is fixed by a new version.
package project

import (
	"context"
	"errors"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Version is the projection version new sessions are frozen at.
const Version = 2

// MainThread is the thread a native session's own requests belong to.
const MainThread event.ThreadID = "main"

// ErrNoPrefix means the log has no ContextPrefix, so nothing says what to send.
var ErrNoPrefix = errors.New("project: log has no context prefix")

// rules is everything a projection version decides that a later version may
// want to change. Each string reaches the model, and so enters the cache.
type rules struct {
	interrupted string // a call with no outcome on the log
	unknown     string // a call logged as ToolUnknown with no output
	failed      string // a failed call with no output
	cancelled   string // a cancelled call with no output
	// status heads the output of a call that didn't complete, as a result
	// otherwise reads the same however the call ended: OpenAI has no error flag.
	status map[event.ToolStatus]string
}

// versions must keep every released version, unchanged: TestGoldenRequests pins
// their bytes.
var versions = map[int]rules{
	1: {
		interrupted: "This tool call was interrupted and has no result. It may have partly run: check the current state before repeating it.",
		unknown:     "The outcome of this tool call is unknown. It may have run: check the current state before repeating it.",
		failed:      "This tool call failed with no output.",
		cancelled:   "This tool call failed with no output.",
	},
	2: {
		interrupted: "This tool call was interrupted and has no result. It may have partly run: check the current state before repeating it.",
		unknown:     "The outcome of this tool call is unknown. It may have run: check the current state before repeating it.",
		failed:      "This tool call failed with no output.",
		cancelled:   "This tool call was cancelled with no output. It may have partly run: check the current state before repeating it.",
		status: map[event.ToolStatus]string{
			event.ToolFailed:    "This tool call failed. Its output:",
			event.ToolCancelled: "This tool call was cancelled. It may have partly run: check the current state before repeating it. Its output:",
			event.ToolUnknown:   "The outcome of this tool call is unknown. It may have run: check the current state before repeating it. Its output:",
		},
	},
}

// Policy is the part of a projection that isn't in the log. A zero Policy
// projects the main thread at the version the session was frozen at.
type Policy struct {
	// Version overrides the session's projection version, which is how a
	// session stuck on a bad rule moves to a fixed one.
	Version int
	Thread  event.ThreadID
	// Through stops the projection at this seq, so what lands after it waits for
	// the next request. Zero means the whole log.
	Through uint64
}

// Request is a projected request and what is known about it.
type Request struct {
	provider.Request
	// PrefixHash is the hash of Body[:PrefixLen], the frozen prefix as sent.
	PrefixHash string
	PrefixLen  int
	Parts      []event.PrefixPart
	Version    int
	// Repairs lists what the projection did to make the log sendable.
	Repairs []Repair
	// Mismatch is set when the prefix differs from the thread's last request.
	Mismatch *Mismatch
}

// ModelCall is the log item for sending this request, with what a later
// request needs to explain a prefix change.
func (r Request) ModelCall(body event.BlobRef) event.ModelCall {
	return event.ModelCall{
		Model:             r.Model,
		PrefixHash:        r.PrefixHash,
		ThreadID:          r.Thread,
		ThreadKind:        event.ThreadMain,
		BodyRef:           body,
		PrefixParts:       r.Parts,
		ProjectionVersion: r.Version,
	}
}

// Repair kinds.
const (
	RepairMissingOutput = "missing_output" // a call got a synthetic result
	RepairOrphanOutput  = "orphan_output"  // a result had no call, and was dropped
	RepairNoOutput      = "no_output"      // a response held only reasoning, and was dropped
	RepairEmptyMessage  = "empty_message"  // a message had no text, and was dropped
	RepairBadOutput     = "bad_output"     // a response held an item no request can carry
)

// Repair is one thing the projection changed on the way out. The log still
// has what really happened.
type Repair struct {
	Kind       string
	ItemID     event.ItemID
	ToolCallID event.ToolCallID
}

// Log is what Build needs of a session's log.
type Log interface {
	Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error)
	Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error)
}

var _ Log = sessionlog.Log(nil)

// EndsInInput reports whether a log ends with something for the model to answer:
// a message, or the results of its last response. It is the condition for
// sending a request at all, since a log ending on the model doesn't project.
func EndsInInput(entries []event.Entry) (bool, error) {
	state := scan(entries)
	if state.prefix == nil {
		return false, ErrNoPrefix
	}
	f, err := dialectOf(state.prefix.Family)
	if err != nil {
		return false, err
	}
	r, ok := versions[state.prefix.ProjectionVersion]
	if !ok {
		return false, fmt.Errorf("project: unknown projection version %d", state.prefix.ProjectionVersion)
	}
	turns, _, err := state.tail(f, r)
	if err != nil {
		return false, err
	}
	return len(turns) > 0 && !turns[len(turns)-1].assistant, nil
}

// Project builds the request for the log's next model call.
func Project(entries []event.Entry, p Policy) (Request, error) {
	state := scan(entries)
	if state.prefix == nil {
		return Request{}, ErrNoPrefix
	}
	frozen := *state.prefix
	version := p.Version
	if version == 0 {
		version = frozen.ProjectionVersion
	}
	r, ok := versions[version]
	if !ok {
		return Request{}, fmt.Errorf("project: unknown projection version %d", version)
	}
	f, err := dialectOf(frozen.Family)
	if err != nil {
		return Request{}, err
	}
	if p.Thread == "" {
		p.Thread = MainThread
	}

	head, parts, err := f.head(frozen)
	if err != nil {
		return Request{}, err
	}
	turns, repairs, err := state.tail(f, r)
	if err != nil {
		return Request{}, err
	}
	body := f.finish(head, turns)
	if err := Validate(frozen.Family, body); err != nil {
		return Request{}, err
	}

	req := Request{
		Request:    provider.Request{Model: frozen.Model, Body: body, Thread: p.Thread},
		PrefixHash: hash(head),
		PrefixLen:  len(head),
		Parts:      parts,
		Version:    version,
		Repairs:    repairs,
	}
	req.Mismatch = state.mismatch(req, frozen)
	return req, nil
}

// Build reads the log and projects it. It is the one way a request should be
// made: a prefix mismatch reaches the log before the request exists, and if it
// can't be logged, there is no request.
func Build(ctx context.Context, log Log, epoch uint64, p Policy) (Request, error) {
	entries, err := log.Read(ctx, 0, int(p.Through)) // seqs start at 1 and have no gaps
	if err != nil {
		return Request{}, err
	}
	req, err := Project(entries, p)
	if err != nil {
		return Request{}, err
	}
	if m := req.Mismatch; m != nil && !m.Logged {
		if _, err := log.Append(ctx, epoch, m.Item()); err != nil {
			return Request{}, fmt.Errorf("project: log prefix mismatch: %w", err)
		}
		m.Logged = true
	}
	return req, nil
}
