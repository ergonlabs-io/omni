package inbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/artifacts"
)

// A message between sessions on two paired devices travels inside a peer envelope
// (peerproto), sealed to the recipient device's key and signed by the sender's, as a
// message of type RemoteType whose body is a Remote. The envelope says which device
// sent it. The body says which session there sent it and which session here it is
// for, in the sending daemon's words, and the message itself.
//
// Nothing in a Remote is trusted for who sent it. The device is the receiver's pin,
// named by the receiver's person (D33): the body's From is only the session on that
// device, and the address it makes always starts with the receiver's own name for
// the device. Whether the message gets in at all is the receiver's policy, checked in
// its daemon before any session's log holds a word of it.

// RemoteType is the peer message type of a message between sessions.
const RemoteType = "omni.session.message"

// AuthorityPeer is a session on a paired device: it has no right to anything here
// but what this device's policy gave its device, and what it says is always taint.
const AuthorityPeer = "peer"

// remoteVersion is the body's own version, inside the envelope's protocol version,
// and the newest this build writes. Version 2 added force_fresh, artifact and
// artifacts to the envelope's metadata (C4-01). Version 3 added subscribe paths and
// cancel, and subscription receipts (C4-02). Version 4 added person escalations.
// Version 5 adds the channel a subscribe or notify is scoped to, and a refused
// subscription receipt (C4-04). Version 6 adds the project link a message goes
// through (C3-17), in place of either side's project name.
// Every build reads the versions it knows strictly and refuses fields from a newer
// one, so a body for a peer goes at the highest version both read (RemoteVersionFor)
// and never has fields that
// version lacks. Escalations cannot be downgraded: MarshalAt refuses them below v4,
// and a channel below v5, as a subscribe or notify without it means something else.
// Nor can a link: MarshalAt refuses one below v6, as a message without it would
// address a project the link exists to keep out of reach.
const remoteVersion = 6

// LinkVersion is the first body version with a project link.
const LinkVersion = 6

// RemoteVersions is the body versions this build reads, ascending. A device lists
// them in its signed envelope-key bundle (identity.ExtMessageVersions); one that
// lists none reads only version 1.
var RemoteVersions = []uint8{1, 2, 3, 4, 5, 6}

// RemoteVersionFor is the highest body version in both this build's list and
// theirs, a peer's bundle's: 1 when there is none higher in common.
func RemoteVersionFor(theirs []uint8) int {
	best := 1
	for _, v := range theirs {
		if slices.Contains(RemoteVersions, v) && int(v) > best {
			best = int(v)
		}
	}
	return best
}

// readsVersion says whether this build reads body version v. The range comes
// first: a uint8 conversion would read 257 as 1.
func readsVersion(v int) bool {
	return v >= 1 && v <= 255 && slices.Contains(RemoteVersions, uint8(v))
}

// hasArtifacts says whether metadata uses what version 1 doesn't have.
func (m Metadata) hasArtifacts() bool {
	return m.ForceFresh || m.Artifact != nil || len(m.Artifacts) > 0
}

// hasSubscriptionOptions says whether metadata uses what version 2 doesn't have.
func (m Metadata) hasSubscriptionOptions() bool {
	return len(m.Paths) > 0 || m.Cancel
}

// fieldsFrom is the metadata field names first read at each body version.
var fieldsFrom = map[int][]string{
	2: {"force_fresh", "artifact", "artifacts"},
	3: {"paths", "cancel"},
	5: {"channel"},
}

// ForVersion is r as a peer reading body version v can take it. Below version 2
// that is without force_fresh, an artifact receipt or share payloads: such a peer
// keeps no saved answers, so every ask reaches the session anyway, and a share's
// artifact:// refs stay the plain strings it has always had.
// Below version 3 it is without subscribe paths, cancel or a subscription receipt:
// such a peer subscribes by topic only, and its subscriptions just expire.
func (r Remote) ForVersion(v int) Remote {
	m := &r.Envelope.Metadata
	if v < 3 {
		r.Subscription = nil
		m.Paths, m.Cancel = nil, false
	}
	if v < 2 {
		m.ForceFresh, m.Artifact, m.Artifacts = false, nil, nil
	}
	return r
}

// RemoteSession is a session on its own device: its project's name, if it has one,
// and its name or ID. The device is never in it: each side has its own name for the
// other.
type RemoteSession struct {
	Project string `json:"project,omitempty"`
	Session string `json:"session"`
}

// SubscriptionReceipt acknowledges daemon admission, not model processing. It is
// version 3 only and is accepted only for a locally outstanding authenticated request.
type SubscriptionReceipt struct {
	Topic     string    `json:"topic"`
	Paths     []string  `json:"paths"`
	Dropped   []string  `json:"dropped,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	Cancelled bool      `json:"cancelled,omitempty"`
	// Superseded says a newer subscribe or cancel was in force: nothing changed.
	Superseded bool `json:"superseded,omitempty"`
	// Refused says the subscribe was refused for good, and why: only
	// ReceiptTooMany, a bound. Version 5 only.
	Refused string `json:"refused,omitempty"`
}

// ReceiptTooMany is a subscribe refused by a subscription or channel bound.
const ReceiptTooMany = "too_many"

// Remote is the body of a RemoteType message.
type Remote struct {
	Subscription *SubscriptionReceipt `json:"subscription,omitempty"`
	V            int                  `json:"v"`
	From         RemoteSession        `json:"from"`
	To           RemoteSession        `json:"to"`
	// SenderTainted is the sending daemon's word on its session. The receiver taints
	// the session it delivers to whatever this says: a message from another machine is
	// remote content, always. It travels so that a peer can tell an untainted sender's
	// message apart, later, without being able to launder a tainted one.
	SenderTainted bool `json:"sender_tainted,omitempty"`
	// Link is the project link the message goes through, by its ID: the sender's
	// session is in the link's project on its device, and the receiver's in the
	// link's project on its own. Neither project's name travels with it: From and To
	// then name sessions alone, and each side calls the other's project what its own
	// person chose. Version 6 only.
	Link     string   `json:"link,omitempty"`
	Envelope Envelope `json:"envelope"`
}

// Reply is the body of a message back to the session that sent r, from the one it
// was for, through the same link if r came through one.
func (r Remote) Reply() Remote {
	out := Remote{From: r.To, To: r.From, Link: r.Link}
	if r.Link != "" {
		out.From.Project, out.To.Project = "", ""
	}
	return out
}

// maxRemoteBytes bounds a body: the envelope's limit and room for the addresses.
const maxRemoteBytes = MaxBytes + 1024

// maxSegment bounds a project or session segment in a body. An address is shown on
// one line, and a name is 64 bytes at most here; an ID is shorter.
const maxSegment = 128

// Marshal is the wire form at this build's newest version, for a peer known to read it.
func (r Remote) Marshal() ([]byte, error) { return r.MarshalAt(remoteVersion) }

// MarshalAt is the wire form at body version v. A body for an older version has to
// be made fit for it first (ForVersion).
func (r Remote) MarshalAt(v int) ([]byte, error) {
	if !readsVersion(v) {
		return nil, fmt.Errorf("session message version %d", v)
	}
	r.V = v
	if err := r.check(); err != nil {
		return nil, err
	}
	return json.Marshal(r)
}

// ErrRemoteMalformed is a body that isn't a Remote this build reads.
var ErrRemoteMalformed = errors.New("inbox: malformed session message")

// ParseRemote reads a body strictly: one JSON object of the known fields and nothing
// after it, at a version this build reads, with both sessions named and the envelope complete for
// its type. Anything else is ErrRemoteMalformed, so a message nobody can read
// properly is refused rather than delivered as best it can be.
func ParseRemote(body []byte) (Remote, error) {
	if len(body) > maxRemoteBytes {
		return Remote{}, fmt.Errorf("%w: %d bytes", ErrRemoteMalformed, len(body))
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var r Remote
	if err := dec.Decode(&r); err != nil {
		return Remote{}, fmt.Errorf("%w: %v", ErrRemoteMalformed, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Remote{}, fmt.Errorf("%w: more after the message", ErrRemoteMalformed)
	}
	if !readsVersion(r.V) {
		return Remote{}, fmt.Errorf("%w: version %d", ErrRemoteMalformed, r.V)
	}
	if r.V < remoteVersion {
		var fields struct {
			Link         json.RawMessage `json:"link"`
			Subscription json.RawMessage `json:"subscription"`
			Envelope     struct {
				Metadata map[string]json.RawMessage `json:"metadata"`
			} `json:"envelope"`
		}
		if err := json.Unmarshal(body, &fields); err != nil {
			return Remote{}, fmt.Errorf("%w: %v", ErrRemoteMalformed, err)
		}
		if len(fields.Link) > 0 && r.V < LinkVersion {
			return Remote{}, fmt.Errorf("%w: v%d has no link", ErrRemoteMalformed, r.V)
		}
		if len(fields.Subscription) > 0 && r.V < 3 {
			return Remote{}, fmt.Errorf("%w: v%d has no subscription receipt", ErrRemoteMalformed, r.V)
		}
		if len(fields.Subscription) > 0 && r.V < 5 {
			var receipt map[string]json.RawMessage
			if err := json.Unmarshal(fields.Subscription, &receipt); err != nil {
				return Remote{}, fmt.Errorf("%w: %v", ErrRemoteMalformed, err)
			}
			if _, ok := receipt["refused"]; ok {
				return Remote{}, fmt.Errorf("%w: v%d has no refused receipt", ErrRemoteMalformed, r.V)
			}
		}
		for from, names := range fieldsFrom {
			for _, name := range names {
				if _, ok := fields.Envelope.Metadata[name]; ok && r.V < from {
					return Remote{}, fmt.Errorf("%w: v%d has no %s", ErrRemoteMalformed, r.V, name)
				}
			}
		}
	}
	if err := r.check(); err != nil {
		return Remote{}, fmt.Errorf("%w: %v", ErrRemoteMalformed, err)
	}
	return r, nil
}

func (r Remote) check() error {
	if r.Envelope.Metadata.Type == Escalate {
		if r.V < 4 {
			return fmt.Errorf("version %d cannot receive an escalation; update omni on that device", r.V)
		}
		if r.To.Project != "" || r.To.Session != "person" {
			return errors.New("an escalation must address the person")
		}
	}
	if r.Link != "" {
		if r.V < LinkVersion {
			return fmt.Errorf("version %d has no project links; update omni on that device (version %d required)", r.V, LinkVersion)
		}
		if !linkID(r.Link) {
			return errors.New("link: not a link ID")
		}
		if r.From.Project != "" || r.To.Project != "" {
			return errors.New("a message through a link names no project")
		}
		if r.Envelope.Metadata.Type == Escalate {
			return errors.New("an escalation goes to a person, not through a link")
		}
	}
	if r.Envelope.Metadata.Channel != "" && r.V < 5 {
		return fmt.Errorf("version %d has no channels; update omni on that device (version 5 required)", r.V)
	}
	if r.Subscription != nil && r.Subscription.Refused != "" && (r.V < 5 || r.Subscription.Refused != ReceiptTooMany || len(r.Subscription.Paths) > 0) {
		return errors.New("invalid refused subscription receipt")
	}
	if r.Subscription != nil && (r.V < 3 || r.Envelope.Metadata.Type != Subscribe || r.Envelope.Metadata.ReplyTo == "" || r.Subscription.Topic != r.Envelope.Metadata.Topic || len(r.Subscription.Paths) > artifacts.SubscriptionPathLimit || len(r.Subscription.Dropped) > artifacts.SubscriptionPathLimit || len(r.Subscription.Paths)+len(r.Subscription.Dropped) > artifacts.SubscriptionPathLimit) {
		return errors.New("invalid subscription receipt")
	}
	for _, s := range []struct {
		what  string
		value string
		empty bool
	}{
		{"from.project", r.From.Project, true},
		{"from.session", r.From.Session, false},
		{"to.project", r.To.Project, true},
		{"to.session", r.To.Session, false},
	} {
		if err := checkSegment(s.value, s.empty); err != nil {
			return fmt.Errorf("%s: %w", s.what, err)
		}
	}
	if err := r.Envelope.Validate(); err != nil {
		return err
	}
	if r.V < 2 && r.Envelope.Metadata.hasArtifacts() {
		return fmt.Errorf("version %d has no force_fresh, artifact or artifacts", r.V)
	}
	if r.V < 3 && r.Envelope.Metadata.hasSubscriptionOptions() {
		return fmt.Errorf("version %d has no paths or cancel", r.V)
	}
	// A version 1 share's artifact:// refs are only strings, as they were then.
	if r.V >= 2 && r.Envelope.Metadata.Type == Share {
		for _, ref := range r.Envelope.Metadata.Refs {
			if strings.HasPrefix(ref, "artifact://") && !slices.ContainsFunc(r.Envelope.Metadata.Artifacts, func(v artifacts.Version) bool { return v.Ref() == ref }) {
				return errors.New("an artifact share needs its version content")
			}
		}
	}
	if !CrossesDevices(r.Envelope.Metadata.Type) {
		return fmt.Errorf("a %s message can't go to another device", r.Envelope.Metadata.Type)
	}
	if r.Envelope.Role != RoleAgent {
		return fmt.Errorf("role %q", r.Envelope.Role)
	}
	return nil
}

// linkID says whether s is a link ID as projectlink writes one: 32 lowercase hex
// digits.
func linkID(s string) bool {
	return len(s) == 32 && !strings.ContainsFunc(s, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') })
}

// CheckTo refuses a To that can't be an address on another device.
func (r Remote) CheckTo() error {
	if err := checkSegment(r.To.Project, true); err != nil {
		return err
	}
	return checkSegment(r.To.Session, false)
}

// CrossesDevices says whether a message of this type can go between devices. A result
// and a stop are between a parent and its child, which are always on one device.
func CrossesDevices(t Type) bool {
	switch t {
	case Escalate, Chat, Ask, Answer, Share, Subscribe, Notify, ReviewRequest, ReviewComment:
		return true
	}
	return false
}

// checkSegment refuses what can't be one part of an address.
func checkSegment(s string, empty bool) error {
	switch {
	case s == "" && empty:
		return nil
	case s == "", s == ".", s == "..", len(s) > maxSegment, s != strings.TrimSpace(s),
		strings.ContainsFunc(s, func(r rune) bool {
			return r == '/' || r == '\\' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}):
		return fmt.Errorf("%q can't be part of an address", s)
	}
	return nil
}

// Address is a session on a paired device as this device writes it: the name this
// device's person gave the device, then the session as its own device has it.
func (s RemoteSession) Address(device string) string {
	if s.Project == "" {
		return device + "/" + s.Session
	}
	return device + "/" + s.Project + "/" + s.Session
}

// RemoteMsgID is the peer message id a session's message goes with. It is the same
// for every try of one message, so the receiver stores it once whatever the sender's
// daemon does in between.
func RemoteMsgID(from, messageID string) [16]byte {
	sum := sha256.Sum256([]byte("omni/v1/session-message\x00" + from + "\x00" + messageID))
	var id [16]byte
	copy(id[:], sum[:])
	return id
}
