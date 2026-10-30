package event

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Version is the item schema version this build writes.
const Version = 1

// Kind names an item type on the wire. Kinds are open: besides the ones
// below, custom kinds use "vendor:kind".
type Kind string

const (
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
)

// bodyDecoders is the one place kinds are registered. Anything not listed
// decodes to Unknown.
var bodyDecoders = map[Kind]func([]byte) (Body, error){
	KindUserMessage:      decodeBody[UserMessage],
	KindAssistantMessage: decodeBody[AssistantMessage],
	KindReasoning:        decodeBody[Reasoning],
	KindToolCall:         decodeBody[ToolCall],
	KindDiff:             decodeBody[Diff],
	KindTodo:             decodeBody[Todo],
	KindApprovalRequest:  decodeBody[ApprovalRequest],
	KindApprovalDecision: decodeBody[ApprovalDecision],
	KindPeerMessage:      decodeBody[PeerMessage],
	KindTask:             decodeBody[Task],
	KindChildSession:     decodeBody[ChildSession],
	KindResult:           decodeBody[Result],
	KindModelCall:        decodeBody[ModelCall],
	KindUsage:            decodeBody[Usage],
	KindCompaction:       decodeBody[Compaction],
	KindTaint:            decodeBody[Taint],
	KindNotice:           decodeBody[Notice],
}

func decodeBody[T Body](data []byte) (Body, error) {
	var b T
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, err
	}
	return b, nil
}

// Body is the kind-specific part of an Item.
type Body interface {
	ItemKind() Kind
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

// MarshalJSON writes the flat wire form. An Unknown body is written back
// exactly as it was read.
func (it Item) MarshalJSON() ([]byte, error) {
	if it.Body == nil {
		return nil, errors.New("event: item has no body")
	}
	if u, ok := it.Body.(Unknown); ok {
		return u.Raw, nil
	}
	head, err := json.Marshal(itemHead{it.ID, it.Kind(), it.Version})
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(it.Body)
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
// error: logs outlive the binary that reads them, so it decodes to Unknown. A
// malformed item of a known kind is an error.
func (it *Item) UnmarshalJSON(data []byte) error {
	var head itemHead
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	decode, ok := bodyDecoders[head.Kind]
	if !ok {
		*it = Item{head.ID, head.Version, Unknown{Type: head.Kind, Raw: bytes.Clone(data)}}
		return nil
	}
	body, err := decode(data)
	if err != nil {
		return fmt.Errorf("event: malformed %s item: %w", head.Kind, err)
	}
	*it = Item{head.ID, head.Version, body}
	return nil
}

// Unknown holds an item of a kind this build doesn't recognise. Raw is the
// whole item as read, so it survives a round trip byte for byte.
type Unknown struct {
	Type Kind
	Raw  json.RawMessage
}

func (u Unknown) ItemKind() Kind { return u.Type }
