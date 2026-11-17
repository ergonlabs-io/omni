package skillgen

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// While the model is out, the publication lock is free: the store reads and changes
// skills meanwhile. The replaced pending version goes to superseded without its
// trial captures.
func TestPublicationLockIsFreeDuringTheCallAndSupersededKeepsNoCaptures(t *testing.T) {
	d := imperfect(t, demoOptions{})
	d.review(t, confirmed)
	o := Options{Home: d.home, Store: d.store, Project: project, Recording: d.id, Review: confirmed, Model: &fake{answer: good}}
	first, err := Generate(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	captures := filepath.Join(first.Dir, "captures")
	if err = os.MkdirAll(captures, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(captures, "trial.json"), []byte(`{"outputs":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fake{answer: good, block: make(chan struct{}), started: make(chan struct{}, 1)}
	o.Model, o.Replace, o.ReplaceHash = f, true, first.PlanHash
	done := make(chan error, 1)
	go func() {
		_, err := Generate(context.Background(), o)
		done <- err
	}()
	select {
	case <-f.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the generation never called the model")
	}
	path := filepath.Join(d.home, "projects", string(project), "skills", PublishLockName)
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the generation held the publication lock across its model call: %v", err)
	}
	syscall.Close(fd)
	close(f.block)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	old, _ := filepath.Glob(filepath.Join(filepath.Dir(first.Dir), "superseded", "*"))
	if len(old) != 1 {
		t.Fatalf("superseded: %v", old)
	}
	if _, err = os.Stat(filepath.Join(old[0], "captures")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the superseded version kept its trial captures")
	}
}
