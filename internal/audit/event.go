// Package audit streams an organization's audit trail: messages between sessions,
// approvals, taint, and what model calls cost. It reads the session logs, so nothing
// a session does depends on it, and it sends to two kinds of place an organization
// already owns: an OTLP/HTTP collector, and a directory of JSON Lines files that its
// own tools ship onward.
//
// An event holds metadata and sizes. Words (a message body, the title of an approval,
// the reason for a taint) are only added when the organization turned include_content
// on, and are decided where an event is made, so with it off they never reach the
// buffer, let alone a sink. Every string that does leave goes through the recorder's
// redaction first.
package audit

// Kind says what happened. Like every enum in omni it is open: a reader tolerates
// kinds it doesn't know.
type Kind string

const (
	// MessageSent is the daemon accepting a message from Session for Peer.
	MessageSent Kind = "message.sent"
	// MessageDelivered is a message landing on Session's log, from Peer.
	MessageDelivered Kind = "message.delivered"
	// MessageRefused is a message the daemon stopped, for a budget or a loop.
	MessageRefused Kind = "message.refused"
	// ApprovalAsked, ApprovalGranted and ApprovalDenied follow a request for approval.
	ApprovalAsked   Kind = "approval.asked"
	ApprovalGranted Kind = "approval.granted"
	ApprovalDenied  Kind = "approval.denied"
	// SessionTainted is a session taking in content nobody there wrote.
	SessionTainted Kind = "session.tainted"
	// ModelCost is the tokens and cost of a model call.
	ModelCost Kind = "model.cost"
)

// Event is one line of the trail. Every field but Time, Kind and Session is left out
// when it doesn't apply, and a number that is absent is unknown, not zero.
type Event struct {
	// TimeMs is when the entry was written to the log, in Unix milliseconds.
	TimeMs int64 `json:"timeMs"`
	Kind   Kind  `json:"kind"`
	// Session is the session whose log the entry is on. Project and Device say where
	// it ran.
	Session string `json:"session"`
	Project string `json:"project,omitempty"`
	Device  string `json:"device,omitempty"`
	// Seq and Item identify the entry, so a collector can drop a repeat: delivery is
	// at least once.
	Seq  uint64 `json:"seq,omitempty"`
	Item string `json:"item,omitempty"`

	// Peer is the other end of a message: a session ID. Channel names the pair, the
	// same from either end.
	Peer    string `json:"peer,omitempty"`
	Channel string `json:"channel,omitempty"`
	// Bytes is the size of a message body.
	Bytes int64 `json:"bytes,omitempty"`
	// MessageType, Authority and SenderTainted come from the daemon, never the sender.
	MessageType   string `json:"messageType,omitempty"`
	Authority     string `json:"authority,omitempty"`
	SenderTainted bool   `json:"senderTainted,omitempty"`
	Hop           int64  `json:"hop,omitempty"`

	// Approval is the request's ID. Subject is what kind of thing it was about, and
	// Reason the daemon's code for asking or for an automatic answer.
	Approval  string `json:"approval,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Tool      string `json:"tool,omitempty"`
	Reason    string `json:"reason,omitempty"`
	DecidedBy string `json:"decidedBy,omitempty"`
	Automatic bool   `json:"automatic,omitempty"`

	// TaintedBy is the kind of content (page, peer, file) and TaintSource where it
	// came in, in the daemon's words.
	TaintedBy   string `json:"taintedBy,omitempty"`
	TaintSource string `json:"taintSource,omitempty"`

	// Model call cost.
	Model            string   `json:"model,omitempty"`
	Provider         string   `json:"provider,omitempty"`
	InputTokens      *int64   `json:"inputTokens,omitempty"`
	OutputTokens     *int64   `json:"outputTokens,omitempty"`
	CacheReadTokens  *int64   `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens *int64   `json:"cacheWriteTokens,omitempty"`
	Cost             *float64 `json:"cost,omitempty"`
	Currency         string   `json:"currency,omitempty"`
	CostBasis        string   `json:"costBasis,omitempty"`

	// Content is words: a message body, an approval's title and the agent's reason,
	// a taint's reason. It is only ever set when include_content is on.
	Content string `json:"content,omitempty"`
}
