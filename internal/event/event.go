// Package event defines the types that cross package boundaries: the log
// entry envelope, the items a session records, and the Sink everything
// reports through.
//
// It imports nothing else from omni, so any package at any layer can depend
// on it. A test at the module root keeps it that way.
package event

import (
	"encoding/json"
	"fmt"
	"reflect"
)

// The IDs are distinct string types so a session ID cannot be passed where a
// turn ID is expected. They are opaque: nothing parses them.
type (
	SessionID  string
	ProjectID  string
	TurnID     string
	ItemID     string
	ThreadID   string
	ToolCallID string
	ApprovalID string
	TaskID     string
	ArtifactID string
)

// BlobRef names stored content: by digest, e.g. "sha256:ab12…", or by its place
// in a session, e.g. "requests/main.delta#12:body=1a2b3c4d". Refs are opaque to
// everything but the store that issued them.
type BlobRef string

// Entry is the envelope around every durable record. Seq is the only cursor:
// it is per session, gapless and increasing. Items are never changed in
// place, so an update is a new Entry with the same Item.ID and a higher Seq,
// and the latest wins.
type Entry struct {
	Seq         uint64    `json:"seq"`
	SessionID   SessionID `json:"sessionId"`
	Epoch       uint64    `json:"epoch"` // writer lease
	TurnID      TurnID    `json:"turnId,omitempty"`
	EmittedAtMs int64     `json:"emittedAtMs"`
	Item        Item      `json:"item"`
}

// UnmarshalJSON reads an entry, which must have every envelope field but
// turnId, and an item. An entry is only ever read from what a log holds, a client
// reading one included, so its item is read as [DecodeStoredItem] reads it: one
// that doesn't decode is kept as [Unknown] and doesn't make the entry an error.
// Items on their way into a log are decoded as Items, which refuse it.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var stored struct {
		Seq         uint64          `json:"seq"`
		SessionID   SessionID       `json:"sessionId"`
		Epoch       uint64          `json:"epoch"`
		TurnID      TurnID          `json:"turnId"`
		EmittedAtMs int64           `json:"emittedAtMs"`
		Item        json.RawMessage `json:"item"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	if err := checkRequired(reflect.TypeFor[Entry](), data); err != nil {
		return fmt.Errorf("event: malformed entry: %w", err)
	}
	item, err := DecodeStoredItem(stored.Item)
	if err != nil {
		return err
	}
	*e = Entry{Seq: stored.Seq, SessionID: stored.SessionID, Epoch: stored.Epoch, TurnID: stored.TurnID,
		EmittedAtMs: stored.EmittedAtMs, Item: item}
	return nil
}

// SessionKind says who runs a session: "native", "wrapped:claude" or
// "wrapped:codex". Like every enum here it is open, so readers must tolerate
// values they don't know.
type SessionKind string

// SessionMeta is what a session is, as opposed to what has happened in it.
// State, taint and the last seq are absent on purpose: they derive from the
// log.
type SessionMeta struct {
	ID        SessionID   `json:"id"`
	Kind      SessionKind `json:"kind"`
	Epoch     uint64      `json:"epoch"`
	Holder    *Holder     `json:"holder,omitempty"` // who took this epoch; nil once released
	Parent    *ParentRef  `json:"parent,omitempty"`
	ProjectID ProjectID   `json:"projectId,omitempty"`
	Folders   []Folder    `json:"folders,omitempty"`   // copied at start; later grants are log items
	Inherited []Folder    `json:"inherited,omitempty"` // what the sessions this came from could write, when it started
	Name      string      `json:"name,omitempty"`
	Model     string      `json:"model,omitempty"`
	// ModelFrom says what chose Model when the session's creator named none.
	// ModelFromProject is the project's settings, and a native session then follows
	// them: from its next turn it runs on the model they name, and logs that it did.
	// Empty is a model fixed when the session started.
	ModelFrom   ModelSource `json:"modelFrom,omitempty"`
	CreatedAtMs int64       `json:"createdAtMs"`
	ForkOf      SessionID   `json:"forkOf,omitempty"`  // the session this was forked from
	Request     string      `json:"request,omitempty"` // a hash of what a client asked for, to know its retry
	// Sandbox is what confines a native session's commands, set when it starts. Empty
	// is omni's own sandbox. SandboxExternal is a host a person said is the boundary.
	Sandbox SandboxMode `json:"sandbox,omitempty"`
	// Role is what the daemon started a session to be, when it is more than a plain
	// session. Only the daemon sets it, at the start, and it never changes, so policy
	// can go by it: nothing a model or a page says reaches it.
	Role SessionRole `json:"role,omitempty"`
	// Wake identifies a daemon-created answer fork, never a model-supplied route.
	Wake *WakeRef `json:"wake,omitempty"`
	// Headless is a wrapped session a client started, with no terminal. Its launch
	// process runs the agent in the agent's own headless mode and reads what a client
	// sends from the log, so it takes messages, interrupts and cancels as a native
	// session does. A wrapped session a person started in a terminal doesn't.
	Headless bool `json:"headless,omitempty"`
}

// WakeRef binds an answer fork to the authenticated peer and original request.
// The request itself is quoted peer data on the fork's log.
type WakeRef struct {
	Peer      string `json:"peer"`
	PeerKey   string `json:"peerKey"`
	From      string `json:"from"`
	MessageID string `json:"messageId"`
	Topic     string `json:"topic,omitempty"`
	// Fork is the session that answers, or would. Item is the question's item on the
	// owner's log, for a question that waited there for the owner.
	Fork SessionID `json:"fork,omitempty"`
	Item ItemID    `json:"item,omitempty"`
	// Link is the project link the question came through, if any: the wake's grant,
	// and the way its answer goes back. NoReads says the link doesn't grant read, so
	// the fork reads and searches nothing and answers from its history alone.
	Link    string `json:"link,omitempty"`
	NoReads bool   `json:"noReads,omitempty"`
}

// ModelSource says what chose a session's model.
type ModelSource string

// ModelFromProject is a model chosen by the project's settings.
const ModelFromProject ModelSource = "project"

// SessionRole says what a session was started for. Like every enum here it is open,
// and a reader that doesn't know one treats the session as a plain one, so a role
// may only ever take things away.
type SessionRole string

// RoleBrowser is a child that reads and drives pages. Policy denies it
// commands and edits, and its work comes back to its parent as tainted.
const RoleBrowser SessionRole = "browser"

// RoleWake is a fork started by a wake: a session a peer's message, or anything else
// a person didn't write, started on a fork of an owner's session. It has no
// browser, and nor do its children, which inherit the role. The remote-mail admission path sets this at the start.
const RoleWake SessionRole = "wake"

// RoleSkillrun is the host of a recorded skill's run or trial: no model and
// no backend, tainted by pages from its first step, with the practice browser and
// omni's documents as its only tools. Its steps are a Go interpreter's, each one taken
// as the same step of mcp_script would be, and its questions go on its log for a
// person. Policy denies it commands, edits, spawning and notes. Only the daemon starts
// one, and only while native.recorded_skills is on.
const RoleSkillrun SessionRole = "skillrun"

// SandboxMode says what confines a native session's commands. Like every enum here
// it is open: a run confines with omni's own sandbox unless the mode is
// SandboxExternal, and a report never calls one it doesn't know omni's sandbox.
type SandboxMode string

// SandboxExternal is a session whose commands run with no sandbox of omni's, because
// sandbox.external in omni.conf said the machine is already isolated. The env strip
// and the read and edit checks still apply.
const SandboxExternal SandboxMode = "external"

// Holder is the process that took a session's lease. It is a claim made when the
// lease was taken and is left behind by a crash, so only sessionlog's Store.Holder,
// which also checks the lease is held, says it is true now. A PID can be reused,
// and Start, an opaque stamp of when the process started, tells the two apart.
type Holder struct {
	PID   int   `json:"pid"`
	Start int64 `json:"start,omitempty"`
}

// FolderAccess says what a session may do in a folder. Like every enum here it
// is open, so anything but AccessRW must be treated as no more than read-only.
type FolderAccess string

const (
	AccessRW FolderAccess = "rw"
	AccessRO FolderAccess = "ro"
	// AccessName reaches nothing. It holds a path through a link that a repo's rule
	// named, so that what stands at the name can't change while what the link leads
	// to is read-only. It goes on a session's folders, and no one can ask for it.
	AccessName FolderAccess = "name"
)

// Folder is a directory a project covers or a session may reach.
type Folder struct {
	Path   string       `json:"path"`
	Access FolderAccess `json:"access"`
}

// ParentRef links a nested session to the tool call that started it.
type ParentRef struct {
	Session    SessionID  `json:"session"`
	ToolCallID ToolCallID `json:"toolCallId"`
	// Wake is what of a background child's starts a turn in its parent. A child whose
	// parent waits for it has none.
	Wake string `json:"wake,omitempty"`
	// Schedule is the schedule whose firing started it, or an ancestor. A restart holds
	// that schedule, so nothing picks this child up by itself.
	Schedule string `json:"schedule,omitempty"`
}

// SessionFilter narrows a session listing. A zero field matches everything.
type SessionFilter struct {
	ProjectID ProjectID
	Kind      SessionKind
}

// Delta is an ephemeral preview of an item still being produced, such as
// streaming assistant text. It has no seq, is never stored, and may be
// dropped or merged under load: the final item carries the full content. A retried
// model call starts its response again under the same item ID, with a new Attempt,
// and a preview throws away what it had from any other.
type Delta struct {
	SessionID SessionID `json:"sessionId"`
	ItemID    ItemID    `json:"itemId"`
	Field     string    `json:"field"`
	Text      string    `json:"text"`
	Attempt   int       `json:"attempt,omitempty"`
}

// Sink receives events. A caller for whom an item decides what happens next, as
// a tool's intent does, reads Emit's error. Anything on a hot path must not get
// its sink from a writer that can block it.
type Sink interface {
	// Emit reports a durable item, and returns once it is durable or can't be.
	Emit(item Item) error
	// EmitDelta reports an ephemeral delta, which may be dropped.
	EmitDelta(d Delta)
}
