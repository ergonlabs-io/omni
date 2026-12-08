package event

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// Version is the item schema version this build writes.
//
// The schema only ever grows. Old logs and old clients must keep working, so
// a new field is optional, and a field that is required stays required and
// keeps its type. Anything else needs a new kind.
//
// Every item carries the version that wrote it, as "v". A reader goes by the
// kind and never refuses an item for its v: a later one only adds fields, which
// are skipped. What decides whether a session can be read at all is the format
// its store names (sessionlog's meta.json), not the items. An item that still
// doesn't decode is read from a log as [Unknown], with the reason, by
// [DecodeStoredItem].
const Version = 1

// Kind names an item type on the wire. Kinds are open: besides the ones
// below, custom kinds use "vendor:kind".
type Kind string

const (
	KindSharing          Kind = "sharing"
	KindUserMessage      Kind = "user_message"
	KindAssistantMessage Kind = "assistant_message"
	KindReasoning        Kind = "reasoning"
	KindToolCall         Kind = "tool_call"
	KindDiff             Kind = "diff"
	KindTodo             Kind = "todo"
	KindApprovalRequest  Kind = "approval_request"
	KindApprovalDecision Kind = "approval_decision"
	KindPeerMessage      Kind = "peer_message"
	KindTask             Kind = "task"
	KindChildSession     Kind = "child_session"
	KindResult           Kind = "result"
	KindModelCall        Kind = "model_call"
	KindUsage            Kind = "usage"
	KindCompaction       Kind = "compaction"
	KindTaint            Kind = "taint"
	KindNotice           Kind = "notice"
	KindFolderGrant      Kind = "folder_grant"
	KindNetworkGrant     Kind = "network_grant"
	KindGitWriteGrant    Kind = "git_write_grant"
	KindMCPSignIn        Kind = "mcp_sign_in"
	KindMCPServer        Kind = "mcp_server"
	KindContextPrefix    Kind = "context_prefix"
	KindModelOutput      Kind = "model_output"
	KindTombstone        Kind = "tombstone"
	KindActivity         Kind = "activity"
	KindDocumentCheck    Kind = "document_check"
)

// Adding a kind takes these steps:
//   - Add a Kind constant and a bodyTypes entry.
//   - Add a body struct with ItemKind() and text() methods.
//   - Add a sample in internal/event/item_test.go and any openEnums rows in schema.go.
//   - Regenerate internal/event/schema.json and internal/daemon/api/schema.json.
//   - Update the union or LEFT_OUT in clients/ts/src/items.ts.
//   - Update internal/acp/testdata/losses.golden.
//   - Review the per-kind folds in internal/daemon/api/fold.go,
//     internal/loop/compact.go, internal/loop/project/tail.go,
//     internal/audit/convert.go and internal/inbox.
//
// bodyTypes is the one place kinds are registered. Anything not listed
// decodes to Unknown.
var bodyTypes = map[Kind]bodyType{
	KindSharing:          bodyOf[Sharing](),
	KindUserMessage:      bodyOf[UserMessage](),
	KindAssistantMessage: bodyOf[AssistantMessage](),
	KindReasoning:        bodyOf[Reasoning](),
	KindToolCall:         bodyOf[ToolCall](),
	KindDiff:             bodyOf[Diff](),
	KindTodo:             bodyOf[Todo](),
	KindApprovalRequest:  bodyOf[ApprovalRequest](),
	KindApprovalDecision: bodyOf[ApprovalDecision](),
	KindPeerMessage:      bodyOf[PeerMessage](),
	KindTask:             bodyOf[Task](),
	KindChildSession:     bodyOf[ChildSession](),
	KindResult:           bodyOf[Result](),
	KindModelCall:        bodyOf[ModelCall](),
	KindUsage:            bodyOf[Usage](),
	KindCompaction:       bodyOf[Compaction](),
	KindTaint:            bodyOf[Taint](),
	KindNotice:           bodyOf[Notice](),
	KindFolderGrant:      bodyOf[FolderGrant](),
	KindNetworkGrant:     bodyOf[NetworkGrant](),
	KindGitWriteGrant:    bodyOf[GitWriteGrant](),
	KindMCPSignIn:        bodyOf[MCPSignIn](),
	KindMCPServer:        bodyOf[MCPServer](),
	KindContextPrefix:    bodyOf[ContextPrefix](),
	KindModelOutput:      bodyOf[ModelOutput](),
	KindTombstone:        bodyOf[Tombstone](),
	KindActivity:         bodyOf[Activity](),
	KindDocumentCheck:    bodyOf[DocumentCheck](),
}

type bodyType struct {
	typ    reflect.Type
	decode func([]byte) (Body, error)
}

func bodyOf[T Body]() bodyType {
	return bodyType{reflect.TypeFor[T](), func(data []byte) (Body, error) {
		var b T
		if err := json.Unmarshal(data, &b); err != nil {
			return nil, err
		}
		if err := checkRequired(reflect.TypeFor[T](), data); err != nil {
			return nil, err
		}
		return b, nil
	}}
}

// Body is the kind-specific part of an Item. A Body is one of the types in
// this package: text is what stops one reaching a terminal unsanitised.
type Body interface {
	ItemKind() Kind
	// text is the body's row, before Item.Text cleans it.
	text() string
}

// Item is one thing that happened in a session. On the wire it is a single
// flat object: id, kind and v sit beside the body's own fields, which is why
// no body may declare a field with one of those names.
//
// The kind comes from Body rather than a field of its own, so the two can't
// disagree.
type Item struct {
	ID      ItemID
	Version int
	Body    Body
	// TurnID is not part of the item. It is how a writer says which turn an
	// item belongs to, since every path into a log takes an Item: the log
	// moves it to Entry.TurnID. Items read back from a log never have it, and
	// one that still has it refuses to encode, so a turn can't be lost.
	TurnID TurnID
}

// Kind returns the item's kind, or "" if it has no body.
func (it Item) Kind() Kind {
	if it.Body == nil {
		return ""
	}
	return it.Body.ItemKind()
}

// itemHead is the part of an item's JSON shared by every kind.
type itemHead struct {
	ID      ItemID `json:"id"`
	Kind    Kind   `json:"kind"`
	Version int    `json:"v"`
}

// Marshal is json.Marshal without its HTML escaping, which is for pages and turns
// each <, > and & into six bytes. Nothing here goes into a page, and text full of
// them, which is any HTML or source file, would come out at six times its size.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// MarshalJSON writes the flat wire form. An Unknown body is written back
// exactly as it was read. An item with no version gets this build's.
func (it Item) MarshalJSON() ([]byte, error) {
	if it.Body == nil {
		return nil, errors.New("event: item has no body")
	}
	if it.TurnID != "" {
		return nil, fmt.Errorf("event: item %s still has its turn: it belongs on the entry", it.ID)
	}
	if u, ok := it.Body.(Unknown); ok {
		return u.Raw, nil
	}
	version := it.Version
	if version == 0 {
		version = Version
	}
	head, err := json.Marshal(itemHead{it.ID, it.Kind(), version})
	if err != nil {
		return nil, err
	}
	body, err := Marshal(it.Body)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(body, []byte("{")) {
		return nil, fmt.Errorf("event: %s body is not a JSON object", it.Kind())
	}
	if bytes.Equal(body, []byte("{}")) {
		return head, nil
	}
	// Join the objects: {"id":…,"v":1} and {"a":…} become {"id":…,"v":1,"a":…}.
	head[len(head)-1] = ','
	return append(head, body[1:]...), nil
}

// UnmarshalJSON reads the flat wire form. An unrecognised kind is not an
// error: logs outlive the binary that reads them, so it decodes to Unknown,
// and nothing but its kind has to be understood. A malformed item of a known
// kind is an error, and so is anything without a kind at all.
func (it *Item) UnmarshalJSON(data []byte) error {
	// Pointers, so that a field that is absent can be told from one that is empty.
	// One pass covers the kind and the head: this runs for every line of a log.
	var head struct {
		ID      *ItemID `json:"id"`
		Kind    Kind    `json:"kind"`
		Version *int    `json:"v"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		var kind struct {
			Kind Kind `json:"kind"`
		}
		// Only the head was wrong. Another vendor's need not look like ours, so a
		// kind this build doesn't know still reads.
		if json.Unmarshal(data, &kind) == nil && kind.Kind != "" {
			if _, known := bodyTypes[kind.Kind]; !known {
				*it = Item{Body: Unknown{Type: kind.Kind, Raw: bytes.Clone(data)}}
				return nil
			}
			return fmt.Errorf("event: malformed %s item: %w", kind.Kind, err)
		}
		return fmt.Errorf("event: malformed item: %w", err)
	}
	if head.Kind == "" {
		return errors.New("event: malformed item: no kind")
	}
	var id ItemID
	if head.ID != nil {
		id = *head.ID
	}
	version := 0
	if head.Version != nil {
		version = *head.Version
	}
	registered, ok := bodyTypes[head.Kind]
	if !ok {
		*it = Item{ID: id, Version: version, Body: Unknown{Type: head.Kind, Raw: bytes.Clone(data)}}
		return nil
	}
	if head.ID == nil {
		return fmt.Errorf(`event: malformed %s item: missing field "id"`, head.Kind)
	}
	if head.Version == nil {
		return fmt.Errorf(`event: malformed %s item: missing field "v"`, head.Kind)
	}
	body, err := registered.decode(data)
	if err != nil {
		return fmt.Errorf("event: malformed %s item: %w", head.Kind, err)
	}
	*it = Item{ID: id, Version: version, Body: body}
	return nil
}

// DecodeStoredItem reads an item as a log keeps it. It is [Item.UnmarshalJSON],
// except that an item of a kind this build knows which doesn't decode comes back as
// [Unknown], with the raw bytes and Malformed saying why, the way an unknown kind
// already does. One bad item must not make the rest of a session unreadable. It is
// still an error when data isn't an object with a kind, since then there is nothing
// to keep it as.
//
// A taint mark is the exception. Every reader looks for a [Taint], so one read as
// Unknown would leave its session clean. It comes back as a Taint, with Malformed
// set and whatever of it does decode.
//
// It is only for what a log already holds. Anything on its way into one goes
// through UnmarshalJSON, which refuses a malformed item.
func DecodeStoredItem(data []byte) (Item, error) {
	var it Item
	err := it.UnmarshalJSON(data)
	if err == nil {
		return it, nil
	}
	var head struct {
		ID      ItemID `json:"id"`
		Kind    Kind   `json:"kind"`
		Version int    `json:"v"`
	}
	if json.Unmarshal(data, &head) != nil {
		// The head's types are wrong too. The kind alone may still read.
		head.ID, head.Version = "", 0
		var kind struct {
			Kind Kind `json:"kind"`
		}
		if json.Unmarshal(data, &kind) != nil {
			return Item{}, err
		}
		head.Kind = kind.Kind
	}
	if head.Kind == "" {
		return Item{}, err
	}
	if head.Kind == KindTaint {
		var mark Taint
		_ = json.Unmarshal(data, &mark) // the fields that do decode are kept
		mark.Malformed = err.Error()
		if mark.Reason == "" {
			mark.Reason = "a taint mark that omni can't read"
		}
		return Item{ID: head.ID, Version: head.Version, Body: mark}, nil
	}
	return Item{ID: head.ID, Version: head.Version, Body: Unknown{Type: head.Kind, Raw: bytes.Clone(data), Malformed: err.Error()}}, nil
}

// Unknown holds an item this build can't read: one of a kind it doesn't
// recognise, or, from a log, one of a kind it knows that doesn't decode, when
// Malformed says why. Raw is the whole item as read, so it survives a round
// trip byte for byte.
type Unknown struct {
	Type      Kind
	Raw       json.RawMessage
	Malformed string
}

func (u Unknown) ItemKind() Kind { return u.Type }

// ToolCallHead reads a tool call's ID and status from its item, stopping as soon as it
// has both. They come before its input and output, which are most of it, so a reader
// that only follows which calls are open needn't decode those. ok is false for an item
// that isn't a tool call or isn't laid out so, which the caller decodes whole.
func ToolCallHead(item []byte) (id ToolCallID, status ToolStatus, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(item))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", "", false
	}
	var haveID, haveStatus bool
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return "", "", false
		}
		switch t {
		case "kind":
			var k Kind
			if dec.Decode(&k) != nil || k != KindToolCall {
				return "", "", false
			}
		case "toolCallId":
			if dec.Decode(&id) != nil {
				return "", "", false
			}
			haveID = true
		case "status":
			if dec.Decode(&status) != nil {
				return "", "", false
			}
			haveStatus = true
		case "rawInput", "rawOutput":
			return "", "", false // past where they would be
		default:
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return "", "", false
			}
		}
		if haveID && haveStatus {
			return id, status, true
		}
	}
	return "", "", false
}
