package artifacts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func TestProjectArtifactVersionsAndCAS(t *testing.T) {
	home := t.TempDir()
	s := NewProjectStore(home)
	ctx := context.Background()
	v1, err := s.Put(ctx, "prj_test", "contract", 0, Version{Content: "one", Provenance: Provenance{Session: "s", Message: "m", Tainted: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "prj_test", "contract", 0, Version{Content: "lost"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("CAS: %v", err)
	}
	v2, err := s.Put(ctx, "prj_test", "contract", 1, Version{Content: "two"})
	if err != nil {
		t.Fatal(err)
	}
	if v1.Hash != Hash("one") || v2.Version != 2 {
		t.Fatalf("%+v %+v", v1, v2)
	}
	if _, err := os.Stat(filepath.Join(home, "projects", "prj_test", "artifacts", id("contract")+".json")); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"", "../other", "/tmp/other", "display/name"} {
		if _, err := s.Read(project, "contract"); err == nil {
			t.Fatalf("accepted project %q", project)
		}
	}
	if _, err := s.Read("prj_other", "contract"); !errors.Is(err, ErrProjectArtifactNotFound) {
		t.Fatalf("project isolation: %v", err)
	}
	if err := s.Invalidate(ctx, "prj_test", "contract"); err != nil {
		t.Fatal(err)
	}
	a, err := s.Read("prj_test", "contract")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Latest(); ok {
		t.Fatal("served stale artifact")
	}
	if _, err := s.Put(ctx, "prj_test", "contract", 2, Version{Content: "raced invalidation"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("invalidation CAS: %v", err)
	}
	if err := s.Archive(ctx, "prj_test", "contract"); err != nil {
		t.Fatal(err)
	}
	old, err := NewProjectStore(home).Resolve("prj_test", v1.Ref())
	if err != nil || !old.Provenance.Tainted || old.Content != "one" {
		t.Fatalf("old version: %+v %v", old, err)
	}
}

func TestConcurrentProjectArtifactWritersKeepEveryVersion(t *testing.T) {
	home := t.TempDir()
	const writers = 24
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			s := NewProjectStore(home) // independent handles use the same file lock
			_, err := s.Append(context.Background(), "prj_test", "contract", Version{Content: fmt.Sprint(i), Provenance: Provenance{Session: "s", Message: fmt.Sprint(i)}})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	a, err := NewProjectStore(home).Read("prj_test", "contract")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Versions) != writers {
		t.Fatalf("lost versions: %d", len(a.Versions))
	}
	seen := map[string]bool{}
	for i, v := range a.Versions {
		if v.Version != uint64(i+1) || seen[v.Content] {
			t.Fatalf("bad history: %+v", a)
		}
		seen[v.Content] = true
	}
}

func TestProjectArtifactCrashBeforeRename(t *testing.T) {
	if home := os.Getenv("OMNI_TEST_ARTIFACT_CRASH_HOME"); home != "" {
		s := NewProjectStore(home)
		s.beforeRename = func() error { os.Exit(19); return nil }
		_, _ = s.Put(context.Background(), "prj_test", "contract", 1, Version{Content: "torn"})
		os.Exit(20)
	}
	home := t.TempDir()
	s := NewProjectStore(home)
	if _, err := s.Put(context.Background(), "prj_test", "contract", 0, Version{Content: "previous"}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestProjectArtifactCrashBeforeRename$")
	cmd.Env = append(os.Environ(), "HOME="+home, "OMNI_TEST_ARTIFACT_CRASH_HOME="+home)
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 19 {
		t.Fatalf("writer did not crash at publication: %v", err)
	}
	a, err := NewProjectStore(home).Read("prj_test", "contract")
	if err != nil || a.Revision != 1 || len(a.Versions) != 1 || a.Versions[0].Content != "previous" {
		t.Fatalf("after crash: %+v %v", a, err)
	}
	if _, err := s.Put(context.Background(), "prj_test", "contract", 1, Version{Content: "recovered"}); err != nil {
		t.Fatal(err)
	}
}
