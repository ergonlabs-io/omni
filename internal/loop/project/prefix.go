package project

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// NoticeCode is the code of the notice a prefix mismatch logs.
const NoticeCode = "prefix_hash_mismatch"

// Spec is what a session freezes when it starts.
type Spec struct {
	Family   string
	Model    string
	System   string
	Tools    []tools.ToolSpec
	Params   []byte // other request fields, as a JSON object
	CacheKey string
	Reason   string // why, when this replaces an earlier prefix
	Images   *bool  // whether the model takes images, if config said
}

// Freeze makes the item that fixes a session's prefix, at this build's
// projection version. A session writes this once; a later one breaks the cache.
func Freeze(s Spec) (event.Item, error) {
	prefix := event.ContextPrefix{
		Family:            s.Family,
		Model:             s.Model,
		System:            s.System,
		Tools:             make([]event.ToolDefinition, 0, len(s.Tools)),
		Params:            s.Params,
		CacheKey:          s.CacheKey,
		ProjectionVersion: Version,
		Reason:            s.Reason,
		Images:            s.Images,
	}
	for _, t := range s.Tools {
		prefix.Tools = append(prefix.Tools, event.ToolDefinition{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}

	f, err := dialectOf(s.Family)
	if err != nil {
		return event.Item{}, err
	}
	head, _, err := f.head(prefix)
	if err != nil {
		return event.Item{}, err
	}
	return event.Item{ID: event.ItemID("prefix:" + prefixHash(prefix.Family, prefix.Model, head)), Version: event.Version, Body: prefix}, nil
}

// advanceTo is the version Advance moves a session to: the newest that sends a
// tool's output as the JSON the log holds, as the versions before compaction did.
// A later one sends it as text, which would change every result already sent.
const advanceTo = 4

// Advance is the item that moves a session frozen at a version that can't compact
// to one that can. Nothing the provider sees changes, so it has the ID of the
// prefix it follows, and the cache stays good. ok is false if there's nothing to do.
func Advance(entries []event.Entry) (item event.Item, ok bool, err error) {
	state := scan(entries)
	if state.prefix == nil {
		return event.Item{}, false, ErrNoPrefix
	}
	if versions[state.prefix.ProjectionVersion].closing != "" {
		return event.Item{}, false, nil
	}
	prefix := *state.prefix
	prefix.ProjectionVersion = advanceTo
	prefix.Reason = "compaction needs a newer projection"
	f, err := dialectOf(prefix.Family)
	if err != nil {
		return event.Item{}, false, err
	}
	head, _, err := f.head(prefix)
	if err != nil {
		return event.Item{}, false, err
	}
	return event.Item{ID: event.ItemID("prefix:" + prefixHash(prefix.Family, prefix.Model, head)), Version: event.Version, Body: prefix}, true, nil
}

// takesImages says whether a prefix's model takes images: as config said when it was
// frozen, or else by what omni knows of the name.
func takesImages(p event.ContextPrefix) bool {
	if p.Images != nil {
		return *p.Images
	}
	return provider.TakesImages(p.Family, p.Model)
}

// checkPrefix refuses a prefix no request could be built from.
func checkPrefix(p event.ContextPrefix) error {
	switch {
	case p.Model == "":
		return errors.New("project: prefix has no model")
	case p.System == "":
		return errors.New("project: prefix has no system prompt")
	}
	seen := map[string]bool{}
	for _, t := range p.Tools {
		if t.Name == "" {
			return errors.New("project: prefix has a tool with no name")
		}
		if seen[t.Name] {
			return fmt.Errorf("project: prefix has two tools named %q", t.Name)
		}
		seen[t.Name] = true
		// Both families refuse a tool whose schema isn't an object.
		var schema struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(t.InputSchema, &schema); err != nil || schema.Type != "object" {
			return fmt.Errorf("project: tool %q has no object input schema", t.Name)
		}
	}
	return nil
}

// prefixHash identifies a prefix by the bytes sent for it. Where the body doesn't carry
// the model, as on Vertex, where it is in the address, the model is hashed with it: a
// session on another model has another cache, and the mismatch check has to see that.
func prefixHash(family, model string, head []byte) string {
	if family == provider.FamilyAnthropicVertex {
		return hash(append([]byte("model:"+model+"\n"), head...))
	}
	return hash(head)
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Mismatch says a request's prefix differs from the last one on its thread.
// The request still goes out: a cache miss costs money, and refusing to send
// would stop the session.
type Mismatch struct {
	BaselineSeq uint64 // the model_call compared against
	From, To    string
	Causes      []string
	Logged      bool // the log already has this notice
}

// Item is the notice that puts the mismatch on the log. Its ID comes from what
// it describes, so a retried request doesn't report it twice.
func (m Mismatch) Item() event.Item {
	return event.Item{
		ID:      mismatchID(m.BaselineSeq, m.To),
		Version: event.Version,
		Body: event.Notice{
			Level: "warn",
			Code:  NoticeCode,
			Text:  fmt.Sprintf("prefix changed from %s to %s: %s", m.From, m.To, strings.Join(m.Causes, "; ")),
		},
	}
}

func mismatchID(seq uint64, to string) event.ItemID {
	return event.ItemID(fmt.Sprintf("prefix-mismatch:%d:%s", seq, to))
}

// mismatch compares req with the latest model_call on its thread. Entries
// without a hash are wrapped-session calls or failed attempts, which say
// nothing about the prefix.
func (s *state) mismatch(req Request, frozen event.ContextPrefix) *Mismatch {
	for _, e := range slices.Backward(s.entries) {
		call, ok := e.Item.Body.(event.ModelCall)
		if !ok || call.ThreadID != req.Thread || call.PrefixHash == "" || call.ThreadKind == event.ThreadSide {
			continue
		}
		if call.PrefixHash == req.PrefixHash {
			return nil
		}
		_, logged := s.final[mismatchID(e.Seq, req.PrefixHash)]
		return &Mismatch{
			BaselineSeq: e.Seq,
			From:        call.PrefixHash,
			To:          req.PrefixHash,
			Causes:      causes(call, req, frozen),
			Logged:      logged,
		}
	}
	return nil
}

// causes names what differs. It always names something, because a prefix
// change with no cause is the silence this check exists to prevent.
func causes(call event.ModelCall, req Request, frozen event.ContextPrefix) []string {
	var out []string
	before := map[string]string{}
	for _, p := range call.PrefixParts {
		before[p.Name] = p.Hash
	}
	for _, p := range req.Parts {
		old, had := before[p.Name]
		delete(before, p.Name)
		switch {
		case !had && len(call.PrefixParts) > 0:
			out = append(out, p.Name+" added")
		case had && old != p.Hash:
			out = append(out, p.Name+" changed")
		}
	}
	for _, p := range call.PrefixParts {
		if _, gone := before[p.Name]; gone {
			out = append(out, p.Name+" removed")
		}
	}
	if call.ProjectionVersion != req.Version {
		out = append(out, fmt.Sprintf("projection version %d became %d", call.ProjectionVersion, req.Version))
	}
	if len(out) == 0 {
		out = append(out, "the rendering changed but no part of it did")
	}
	if frozen.Reason != "" {
		out = append(out, "prefix replaced: "+frozen.Reason)
	}
	return out
}
