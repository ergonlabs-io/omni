package project

import (
	"crypto/sha256"
	"maps"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// Input tracks whether the projected conversation ends on input. Slots keep only
// IDs, positions and role flags, including slots that an old ID may update.
type Input struct {
	slots                           map[[32]byte]uint64
	root, kept                      *roleNode
	same, keptSame                  map[[32]byte]*roleNode
	model                           [32]byte
	family                          int
	valid, closing, compact, prefix bool
	through                         uint64
	keep                            map[uint64]bool
}

const (
	roleInput     uint16 = 1
	roleAssistant uint16 = 2
	roleError     uint16 = 4
	roleInputs           = roleInput | roleInput<<3 | roleInput<<6
	roleTodo      uint16 = 1 << 9
	roleKeepable  uint16 = 1 << 10
	roleMaker     uint16 = 1 << 11
)

// InputReads reports which bodies Add needs. Other entries still reserve IDs.
func InputReads(k event.Kind) bool {
	switch k {
	case event.KindContextPrefix, event.KindModelOutput, event.KindUserMessage,
		event.KindFolderGrant, event.KindNetworkGrant, event.KindGitWriteGrant, event.KindTodo, event.KindCompaction:
		return true
	}
	return false
}

// First reports whether this is the first entry with its item ID.
func (s *Input) First(e event.Entry) bool {
	_, ok := s.slots[sha256.Sum256([]byte(e.Item.ID))]
	return !ok
}

// Add takes the next entry, without retaining its body.
func (s *Input) Add(e event.Entry) {
	if s.slots == nil {
		s.slots = map[[32]byte]uint64{}
	}
	id := sha256.Sum256([]byte(e.Item.ID))
	seq, seen := s.slots[id]
	if !seen {
		seq = e.Seq
		s.slots[id] = seq
	}
	old := roleAt(s.root, seq)
	var flags, same uint16
	maker := sha256.Sum256(nil)
	if old != nil {
		maker = old.maker
		flags = old.flags & (roleKeepable | roleMaker)
	} else if !seen {
		switch e.Item.Body.(type) {
		case event.UserMessage, event.FolderGrant, event.NetworkGrant, event.GitWriteGrant, event.Todo:
			flags |= roleKeepable
		}
	}
	switch b := e.Item.Body.(type) {
	case event.ContextPrefix:
		s.prefix = true
		s.model = sha256.Sum256([]byte(b.Model))
		s.family = inputFamily(b.Family)
		r, ok := versions[b.ProjectionVersion]
		s.valid, s.closing = ok && s.family >= 0, r.closing != ""
	case event.UserMessage:
		for _, p := range b.Content {
			if p.Type == event.PartText && p.Text != "" {
				flags |= roleInputs
				break
			}
		}
	case event.FolderGrant, event.NetworkGrant, event.GitWriteGrant:
		flags |= roleInputs
	case event.Todo:
		flags |= roleTodo
	case event.ModelOutput:
		if flags&roleMaker == 0 && s.prefix {
			maker = s.model
			flags |= roleMaker
		}
		family := inputFamily(b.Family)
		for f := range 3 {
			if f != family {
				flags |= roleError << (3 * f)
			}
		}
		if family >= 0 {
			normal, foreign := outputRole(b, family)
			flags |= foreign << (3 * family)
			same = (normal &^ foreign) << (3 * family)
		}
	case event.Compaction:
		if b.Summary != "" && b.Summarises.To < e.Seq {
			s.compact, s.through = true, b.Summarises.To
			s.keep = map[uint64]bool{}
			s.kept, s.keptSame = nil, nil
			for _, at := range b.Keep {
				s.keep[at] = true
				if n := roleAt(s.root, at); n != nil {
					s.putKept(n)
				}
			}
		}
	}
	if old != nil && old.same != 0 {
		rolePut(&s.same, old.maker, seq, 0)
		if s.keep[seq] {
			rolePut(&s.keptSame, old.maker, seq, 0)
		}
	}
	if old != nil || flags != 0 || same != 0 {
		s.root = roleSet(s.root, seq, flags, same, maker)
	}
	if same != 0 {
		rolePut(&s.same, maker, seq, same)
	}
	if s.keep[seq] {
		if n := roleAt(s.root, seq); n != nil {
			s.putKept(n)
		}
	}
}

func inputFamily(f string) int {
	switch f {
	case provider.FamilyOpenAI:
		return 0
	case provider.FamilyAnthropic:
		return 1
	case provider.FamilyAnthropicVertex:
		return 2
	}
	return -1
}

func outputRole(b event.ModelOutput, family int) (uint16, uint16) {
	items, _, err := clean(b.Items)
	if err != nil {
		return roleError, roleError
	}
	f, _ := dialectOf(b.Family)
	classify := func(foreign bool) uint16 {
		in := items
		if foreign {
			in, _ = withoutReasoning(in)
		}
		if family == 0 {
			in, _ = withoutEmptyReasoning(in)
		}
		calls, visible, err := f.calls(in)
		if err != nil {
			return roleError
		}
		if !visible {
			return 0
		}
		if len(calls) > 0 {
			return roleInput
		}
		return roleAssistant
	}
	return classify(false), classify(true)
}

func (s *Input) putKept(n *roleNode) {
	flags, same := uint16(0), uint16(0)
	if n.flags&roleKeepable != 0 {
		flags, same = n.flags, n.same
	}
	s.kept = roleSet(s.kept, n.seq, flags, 0, n.maker)
	if same != 0 {
		rolePut(&s.keptSame, n.maker, n.seq, same)
	}
}

// EndsInInput gives the same boolean as EndsInInput with a successful projection.
func (s *Input) EndsInInput() bool {
	if !s.valid {
		return false
	}
	shift := 3 * s.family
	input, assistant, bad := roleInput<<shift, roleAssistant<<shift, roleError<<shift
	after := uint64(0)
	if s.compact && s.closing {
		after = s.through
	}
	last := func(mask uint16) uint64 {
		at := roleLast(s.root, mask)
		if at <= after {
			at = 0
		}
		if after != 0 || s.compact && s.closing {
			at = max(at, roleLast(s.kept, mask))
		}
		return at
	}
	if last(bad) != 0 {
		return false
	}
	user, model := last(input), last(assistant)
	conditional := roleLast(s.same[s.model], assistant)
	if conditional <= after {
		conditional = 0
	}
	if s.compact && s.closing {
		conditional = max(conditional, roleLast(s.keptSame[s.model], assistant))
		user = max(user, s.through)
		// Kept todo slots project even when they lie beyond the compacted span.
		user = max(user, roleLast(s.kept, roleTodo))
	}
	if s.compact && s.closing && max(model, conditional) <= s.through {
		return true
	}
	return user > max(model, conditional)
}

// InputState stores role flags, never conversation content.
type InputState struct {
	Slots   []InputSlot `json:"slots,omitempty"`
	Model   [32]byte    `json:"model"`
	Family  int         `json:"family"`
	Valid   bool        `json:"valid,omitempty"`
	Closing bool        `json:"closing,omitempty"`
	Compact bool        `json:"compact,omitempty"`
	Prefix  bool        `json:"prefix,omitempty"`
	Through uint64      `json:"through,omitempty"`
	Keep    []uint64    `json:"keep,omitempty"`
}

type InputSlot struct {
	ID    [32]byte `json:"id"`
	Seq   uint64   `json:"seq"`
	Flags uint16   `json:"flags,omitempty"`
	Same  uint16   `json:"same,omitempty"`
	Maker [32]byte `json:"maker"`
}

// State is a stable representation of the fold.
func (s *Input) State() InputState {
	out := InputState{Model: s.model, Family: s.family, Valid: s.valid, Closing: s.closing, Compact: s.compact, Prefix: s.prefix, Through: s.through, Keep: slices.Sorted(maps.Keys(s.keep))}
	for id, seq := range s.slots {
		slot := InputSlot{ID: id, Seq: seq, Maker: sha256.Sum256(nil)}
		if n := roleAt(s.root, seq); n != nil {
			slot.Flags, slot.Same, slot.Maker = n.flags, n.same, n.maker
		}
		out.Slots = append(out.Slots, slot)
	}
	slices.SortFunc(out.Slots, func(a, b InputSlot) int {
		if a.Seq < b.Seq {
			return -1
		}
		if a.Seq > b.Seq {
			return 1
		}
		return 0
	})
	return out
}

// Input restores the fold and its indexes.
func (state InputState) Input() Input {
	s := Input{model: state.Model, family: state.Family, valid: state.Valid, closing: state.Closing, compact: state.Compact, prefix: state.Prefix, through: state.Through}
	if len(state.Slots) > 0 {
		s.slots = map[[32]byte]uint64{}
	}
	for _, slot := range state.Slots {
		s.slots[slot.ID] = slot.Seq
		if slot.Flags != 0 || slot.Same != 0 {
			s.root = roleSet(s.root, slot.Seq, slot.Flags, slot.Same, slot.Maker)
		}
		if slot.Same != 0 {
			rolePut(&s.same, slot.Maker, slot.Seq, slot.Same)
		}
	}
	if s.compact {
		s.keep = map[uint64]bool{}
	}
	for _, seq := range state.Keep {
		s.keep[seq] = true
		if n := roleAt(s.root, seq); n != nil {
			s.putKept(n)
		}
	}
	return s
}

// Clone shares immutable indexes and copies the ID tables.
func (s *Input) Clone() Input {
	c := *s
	c.slots, c.keep = maps.Clone(s.slots), maps.Clone(s.keep)
	c.same, c.keptSame = maps.Clone(s.same), maps.Clone(s.keptSame)
	return c
}

// roleNode is an immutable ordered index. OR summaries find the last role in
// logarithmic time, including when an old response changes its original slot.
type roleNode struct {
	left, right      *roleNode
	seq              uint64
	maker            [32]byte
	flags, same, all uint16
}

func rolePriority(seq uint64) uint64 {
	seq += 0x9e3779b97f4a7c15
	seq = (seq ^ seq>>30) * 0xbf58476d1ce4e5b9
	seq = (seq ^ seq>>27) * 0x94d049bb133111eb
	return seq ^ seq>>31
}
func roleAll(n *roleNode) uint16 {
	if n == nil {
		return 0
	}
	return n.all
}
func roleFix(n *roleNode) { n.all = n.flags | roleAll(n.left) | roleAll(n.right) }
func roleAt(n *roleNode, seq uint64) *roleNode {
	for n != nil {
		if seq == n.seq {
			return n
		}
		if seq < n.seq {
			n = n.left
		} else {
			n = n.right
		}
	}
	return nil
}
func roleSet(n *roleNode, seq uint64, flags, same uint16, maker [32]byte) *roleNode {
	if n == nil {
		if flags == 0 && same == 0 {
			return nil
		}
		return &roleNode{seq: seq, flags: flags, same: same, maker: maker, all: flags}
	}
	c := *n
	if seq == c.seq {
		if flags == 0 && same == 0 {
			return roleMerge(c.left, c.right)
		}
		c.flags, c.same, c.maker = flags, same, maker
	} else if seq < c.seq {
		c.left = roleSet(c.left, seq, flags, same, maker)
		if c.left != nil && rolePriority(c.left.seq) > rolePriority(c.seq) {
			top := *c.left
			c.left = top.right
			roleFix(&c)
			top.right = &c
			roleFix(&top)
			return &top
		}
	} else {
		c.right = roleSet(c.right, seq, flags, same, maker)
		if c.right != nil && rolePriority(c.right.seq) > rolePriority(c.seq) {
			top := *c.right
			c.right = top.left
			roleFix(&c)
			top.left = &c
			roleFix(&top)
			return &top
		}
	}
	roleFix(&c)
	return &c
}
func roleLast(n *roleNode, mask uint16) uint64 {
	if roleAll(n)&mask == 0 {
		return 0
	}
	for n != nil {
		if roleAll(n.right)&mask != 0 {
			n = n.right
			continue
		}
		if n.flags&mask != 0 {
			return n.seq
		}
		n = n.left
	}
	return 0
}

func roleMerge(a, b *roleNode) *roleNode {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if rolePriority(a.seq) > rolePriority(b.seq) {
		c := *a
		c.right = roleMerge(c.right, b)
		roleFix(&c)
		return &c
	}
	c := *b
	c.left = roleMerge(a, c.left)
	roleFix(&c)
	return &c
}
func rolePut(index *map[[32]byte]*roleNode, maker [32]byte, seq uint64, flags uint16) {
	root := roleSet((*index)[maker], seq, flags, 0, maker)
	if root == nil {
		delete(*index, maker)
		if len(*index) == 0 {
			*index = nil
		}
		return
	}
	if *index == nil {
		*index = map[[32]byte]*roleNode{}
	}
	(*index)[maker] = root
}
