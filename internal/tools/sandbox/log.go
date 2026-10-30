package sandbox

import (
	"context"
	"fmt"
	"sync"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// LogReader is the part of a session log that grants are read from.
type LogReader interface {
	Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error)
}

const grantReadBatch = 1024

// FromLog returns a Policy source for a session that started with folders. Each
// call picks up what was logged since the last one, so a grant reaches the next
// command with no restart. network is the session's starting grant.
func FromLog(log LogReader, folders []event.Folder, network bool) func() (Policy, error) {
	var (
		mu     sync.Mutex
		next   uint64 = 1
		grants []event.Entry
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
				if _, ok := e.Item.Body.(event.FolderGrant); ok {
					grants = append(grants, e)
				}
			}
			if len(entries) < grantReadBatch {
				return Policy{Folders: project.WithGrants(folders, grants), Network: network}, nil
			}
		}
	}
}
