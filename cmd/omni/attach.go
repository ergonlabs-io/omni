package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// uploadFiles gives the daemon a copy of each file, and returns the parts that refer
// to them. It reads them itself, because the daemon must never be handed a path: all
// it knows of a file is its bytes and its last name.
func uploadFiles(ctx context.Context, d *daemonConn, session event.SessionID, model string, paths []string) ([]event.Part, error) {
	parts := make([]event.Part, 0, len(paths))
	for _, path := range paths {
		a, err := uploadFile(ctx, d, session, model, path)
		if err != nil {
			var refused *api.Error
			if errors.As(err, &refused) {
				err = &failure{code: exitUnavailable, msg: fmt.Sprintf("%s: %s", filepath.Base(path), refused.Message)}
			}
			return nil, err
		}
		parts = append(parts, event.Part{Type: event.PartArtifact, Artifact: &event.Artifact{ID: a.ID}})
	}
	return parts, nil
}

func uploadFile(ctx context.Context, d *daemonConn, session event.SessionID, model, path string) (event.Artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return event.Artifact{}, &failure{code: exitUsage, msg: err.Error()}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return event.Artifact{}, &failure{code: exitUsage, msg: err.Error()}
	}
	if !info.Mode().IsRegular() {
		return event.Artifact{}, &failure{code: exitUsage, msg: path + " isn't a file"}
	}
	var started api.ArtifactBeginResult
	err = d.call(ctx, "artifact.begin", api.ArtifactBeginParams{
		ClientMsgID: rand.Text(),
		Name:        filepath.Base(path),
		Size:        info.Size(),
		SessionID:   session,
		Model:       model,
	}, &started)
	if err != nil {
		return event.Artifact{}, err
	}
	sum := sha256.New()
	chunk := make([]byte, started.MaxChunkBytes)
	offset := int64(0)
	for {
		n, err := io.ReadFull(f, chunk)
		if n > 0 {
			sum.Write(chunk[:n])
			var wrote api.ArtifactWriteResult
			params := api.ArtifactWriteParams{ID: started.ID, Offset: offset, Data: chunk[:n]}
			if err := d.call(ctx, "artifact.write", params, &wrote); err != nil {
				return event.Artifact{}, err
			}
			offset = wrote.Next
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return event.Artifact{}, &failure{code: exitUsage, msg: err.Error()}
		}
	}
	var done api.ArtifactFinishResult
	params := api.ArtifactFinishParams{ID: started.ID, SHA256: hex.EncodeToString(sum.Sum(nil))}
	if err := d.call(ctx, "artifact.finish", params, &done); err != nil {
		return event.Artifact{}, err
	}
	return done.Artifact, nil
}
