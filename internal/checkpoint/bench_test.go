package checkpoint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/project"
)

// A tree the size of a real project: sources of a few kilobytes in nested folders.
func benchTree(b *testing.B, root string, files int) {
	b.Helper()
	body := make([]byte, 6<<10)
	for i := range body {
		body[i] = byte('a' + i*7%23)
	}
	for i := range files {
		dir := filepath.Join(root, fmt.Sprintf("pkg%03d/sub%02d", i/400, i/40%10))
		if i%40 == 0 {
			if err := os.MkdirAll(dir, 0o777); err != nil {
				b.Fatal(err)
			}
		}
		copy(body, fmt.Sprintf("// file %d\n", i))
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%05d.go", i)), body, 0o666); err != nil {
			b.Fatal(err)
		}
	}
}

func benchStore(b *testing.B, root string) *Store {
	b.Helper()
	real, err := project.Canonical(root)
	if err != nil {
		b.Fatal(err)
	}
	s, err := Open(Options{Dir: filepath.Join(b.TempDir(), "store"), Root: real})
	if err != nil {
		b.Fatal(err)
	}
	return s
}

// What the first mutating call of a session pays.
func BenchmarkFirstSnapshot(b *testing.B) {
	for _, files := range []int{1000, 10000, 50000} {
		b.Run(fmt.Sprint(files), func(b *testing.B) {
			root := b.TempDir()
			benchTree(b, root, files)
			for b.Loop() {
				s := benchStore(b, root)
				if err := s.Before(context.Background(), "t", "c"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// What every mutating call after that pays, twice: nothing changed but one file.
func BenchmarkLaterSnapshot(b *testing.B) {
	for _, files := range []int{1000, 10000, 50000} {
		b.Run(fmt.Sprint(files), func(b *testing.B) {
			root := b.TempDir()
			benchTree(b, root, files)
			s := benchStore(b, root)
			ctx := context.Background()
			if err := s.Before(ctx, "t", "c"); err != nil {
				b.Fatal(err)
			}
			i := 0
			for b.Loop() {
				i++
				if err := os.WriteFile(filepath.Join(root, "changed.txt"), fmt.Appendf(nil, "%d", i), 0o666); err != nil {
					b.Fatal(err)
				}
				if err := s.After(ctx, "t", "c"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// node_modules costs nothing, however big, because the walk never goes in.
func BenchmarkSnapshotBesideNodeModules(b *testing.B) {
	root := b.TempDir()
	benchTree(b, root, 2000)
	benchTree(b, filepath.Join(root, "node_modules"), 50000)
	s := benchStore(b, root)
	ctx := context.Background()
	if err := s.Before(ctx, "t", "c"); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if err := s.Before(ctx, "t", "c"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRevert(b *testing.B) {
	root := b.TempDir()
	benchTree(b, root, 10000)
	s := benchStore(b, root)
	ctx := context.Background()
	if err := s.Before(ctx, "t", "c"); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		for i := range 100 {
			if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("pkg000/sub00/f%05d.go", i)), []byte("x"), 0o666); err != nil {
				b.Fatal(err)
			}
		}
		if err := s.After(ctx, "t", "c"); err != nil {
			b.Fatal(err)
		}
		if _, err := s.Revert(ctx, RevertOptions{Turns: nil}); err != nil {
			b.Fatal(err)
		}
	}
}
