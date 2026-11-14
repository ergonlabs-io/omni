package loop

import (
	"context"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/memory"
)

const (
	memoryItem  = "context:memory:"
	memoryUsage = "usage:memory:"
)

// noMemory is what the model is told when notes it was told about have gone.
const noMemory = "This project has no notes any more."

// refreshMemory tells the model what its project has noted. Like skills the block is
// in the tail, so a note written by any session in the project changes no prefix, and
// the block is only logged when it differs from the last. A note written during a turn
// is on disk at once but reaches this block at the next refresh, which is the start of
// the next turn, so a turn's own requests stay byte for byte as they were. What it
// holds is notes, not requests and not permissions, and only active ones: nothing a
// tainted session wrote is in it before a person accepts it.
func (s *Session) refreshMemory(ctx context.Context, turn event.TurnID, warned, before, suffix string) error {
	if s.cfg.Memory == nil {
		return nil
	}
	found, err := s.cfg.Memory(ctx, s.lim.MaxMemoryBytes)
	if err != nil {
		// Notes are advice. Losing them is worth saying, not stopping for.
		_, err := s.notify(turn, "warn", NoticeMemory, "could not read the project's memory: "+err.Error())
		return err
	}
	if found.Warning != "" && found.Warning != warned {
		if _, err := s.notify(turn, "warn", NoticeMemory, found.Warning); err != nil {
			return err
		}
	}
	text := found.Text
	if text == "" {
		if before == "" || before == noMemory {
			return nil
		}
		text = noMemory
	}
	if before == text {
		return nil
	}
	if err := s.block(turn, before, memoryItem, suffix, text); err != nil {
		return err
	}
	_, err = s.add(turn, event.ItemID(memoryUsage+suffix), event.Usage{Scope: ledger.SchemaScope, Schemas: []event.SchemaUsage{{
		Source: memory.Source, Tools: found.Notes, NameBytes: int64(len(text)), CatalogBytes: found.Bytes,
	}}})
	return err
}
