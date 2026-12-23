package loop

import (
	"maps"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
)

// Work folds HasWork without retaining entries. Projection slots remember IDs
// and role flags because even a completed response can update an old slot.
type Work struct {
	recovery                       Recovery
	input                          project.Input
	unseen, interrupt, interrupted bool
	mail                           map[event.ItemID]WorkMessage
	held                           uint64
	urgent, waking                 int
}

// WorkMessage is the part of a pending message that can start a turn.
type WorkMessage struct {
	Seq    uint64 `json:"seq"`
	Quiet  bool   `json:"quiet,omitempty"`
	Urgent bool   `json:"urgent,omitempty"`
}

// WorkReads reports which bodies Add needs. Other entries still reserve IDs.
func WorkReads(k event.Kind) bool { return RecoveryReads(k) || project.InputReads(k) }

// Add takes the next entry, including headers of entries with unused bodies.
func (w *Work) Add(e event.Entry) {
	first := w.input.First(e)
	w.input.Add(e)
	w.recovery.Add(e)
	switch b := e.Item.Body.(type) {
	case event.ModelOutput:
		if first {
			w.unseen, w.interrupt = false, false
		}
	case event.UserMessage:
		if b.Source != event.SourceSystem {
			w.unseen, w.interrupt = true, false
		}
		if b.Source == event.SourcePeer {
			if id, ok := strings.CutPrefix(string(e.Item.ID), "delivered:"); ok {
				w.remove(event.ItemID(id))
			}
		}
	case event.PeerMessage:
		if _, exists := w.mail[e.Item.ID]; !exists {
			if w.mail == nil {
				w.mail = map[event.ItemID]WorkMessage{}
			}
			m := WorkMessage{e.Seq, b.Quiet, b.Urgent}
			w.mail[e.Item.ID] = m
			w.count(m, 1)
		}
	case event.Notice:
		switch b.Code {
		case NoticeInterrupt:
			w.interrupt = true
		case NoticeTurnInterrupted:
			w.interrupted = true
			if w.interrupt {
				w.unseen = false
			}
		case NoticeTurnCompleted, NoticeTurnFailed:
			w.interrupted = false
		case NoticeTurnRetried:
			// The person asked for the failed turn again: its question is waiting once more.
			w.unseen, w.interrupt = true, false
		case NoticeEventHeld:
			w.held, w.waking = e.Seq, 0
		case NoticeForked:
			w.mail, w.urgent, w.waking = nil, 0, 0
		case event.NoticeWithdrawn:
			if id, ok := strings.CutPrefix(string(e.Item.ID), "withdrawn:"); ok {
				w.remove(event.ItemID(id))
			}
		}
	}
}

func (w *Work) count(m WorkMessage, delta int) {
	if m.Urgent {
		w.urgent += delta
	}
	if !m.Quiet && m.Seq > w.held {
		w.waking += delta
	}
}
func (w *Work) remove(id event.ItemID) {
	if m, ok := w.mail[id]; ok {
		w.count(m, -1)
		delete(w.mail, id)
	}
	if len(w.mail) == 0 {
		w.mail = nil
	}
}

// WouldTurn reports whether a run would start a model turn.
func (w *Work) WouldTurn() bool {
	return !w.recovery.over && (w.unseen ||
		w.recovery.inTurn && w.input.EndsInInput() ||
		len(w.recovery.calls) > 0 || len(w.recovery.tasks) > 0 ||
		(!w.interrupted || w.urgent > 0) && w.waking > 0)
}

// UnseenInput is unseenInput's answer.
func (w *Work) UnseenInput() bool { return w.unseen }

// HasWork includes a pending request to compact.
func (w *Work) HasWork() bool { return !w.recovery.over && (w.WouldTurn() || w.recovery.compact) }

// Needed reports whether a run left something open.
func (w *Work) Needed() bool { return w.recovery.Needed() }

// Awaited reports whether a child has mail waiting to start a turn.
func (w *Work) Awaited() bool { return w.recovery.Awaited() }

// CompactionWanted reports whether a request is unanswered, even if ended.
func (w *Work) CompactionWanted() bool { return w.recovery.CompactionWanted() }

// WorkState is the small state needed to continue the fold from disk.
type WorkState struct {
	Recovery    RecoveryState                `json:"recovery"`
	Input       project.InputState           `json:"input"`
	Unseen      bool                         `json:"unseen,omitempty"`
	Interrupt   bool                         `json:"interrupt,omitempty"`
	Interrupted bool                         `json:"interrupted,omitempty"`
	Mail        map[event.ItemID]WorkMessage `json:"mail,omitempty"`
	Held        uint64                       `json:"held,omitempty"`
}

// State contains IDs and flags, without entry bodies.
func (w *Work) State() WorkState {
	return WorkState{w.recovery.State(), w.input.State(), w.unseen, w.interrupt, w.interrupted, maps.Clone(w.mail), w.held}
}

// Work restores the fold from disk.
func (s WorkState) Work() Work {
	w := Work{recovery: s.Recovery.Recovery(), input: s.Input.Input(), unseen: s.Unseen, interrupt: s.Interrupt, interrupted: s.Interrupted, mail: maps.Clone(s.Mail), held: s.Held}
	for _, m := range w.mail {
		w.count(m, 1)
	}
	return w
}

// Clone continues independently, sharing immutable projection indexes.
func (w *Work) Clone() Work {
	c := *w
	c.recovery, c.input, c.mail = w.recovery.Clone(), w.input.Clone(), maps.Clone(w.mail)
	return c
}
