package sandbox

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// LogReader is the part of a session log that grants are read from.
type LogReader interface {
	Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error)
}

const grantReadBatch = 1024

// attachedDirs is what a message opens. Only a person's own message does: a client
// can't write one of these parts, and nothing else in a log should be able to either.
// A fork opens what its copied history names, in a worktree too: the message says where
// the file is, and a worktree isolates a checkout, not the conversation it came from.
func attachedDirs(m event.UserMessage, reach func(event.Artifact) (string, bool)) []string {
	if reach == nil || m.Source != event.SourceHuman {
		return nil
	}
	var dirs []string
	for _, p := range m.Content {
		if p.Artifact == nil {
			continue
		}
		if dir, ok := reach(*p.Artifact); ok {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// FromLog returns a Policy source for a session that started with folders. Each
// call picks up what was logged since the last one, so a grant reaches the next
// command with no restart. network is the session's starting grant, and the latest
// network_grant replaces it, as the latest git_write_grant decides GitWrite. reach says where
// an attached file's directory is, and false if it can't be one; nil opens none.
func FromLog(log LogReader, folders []event.Folder, network bool, reach func(event.Artifact) (string, bool)) func() (Policy, error) {
	var (
		mu       sync.Mutex
		next     uint64 = 1
		grants   []event.Entry
		attached []string
		gitWrite bool
	)
	return func() (Policy, error) {
		mu.Lock()
		defer mu.Unlock()
		for {
			entries, err := log.Read(context.Background(), next, grantReadBatch)
			if err != nil {
				return Policy{}, fmt.Errorf("read the session's grants: %w", err)
			}
			for _, e := range entries {
				next = e.Seq + 1
				switch b := e.Item.Body.(type) {
				case event.FolderGrant:
					grants = append(grants, e)
				case event.NetworkGrant:
					network = b.Allow
				case event.GitWriteGrant:
					gitWrite = b.Allow
				case event.UserMessage:
					attached = append(attached, attachedDirs(b, reach)...)
				}
			}
			if len(entries) < grantReadBatch {
				return Policy{
					Folders:  project.WithGrants(folders, grants),
					Network:  network,
					GitWrite: gitWrite,
					Attached: slices.Clone(attached),
					Project:  slices.Clone(folders),
				}, nil
			}
		}
	}
}
