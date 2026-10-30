package sessionlog

import (
	"context"
	"os"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// BenchmarkAppendCost measures one Append. With a real fsync the watermark is
// lost in the noise, so the variant with no fsync shows what it adds on its own.
func BenchmarkAppendCost(b *testing.B) {
	noSync := func(*os.File) error { return nil }
	for _, bc := range []struct {
		name string
		sync func(*os.File) error
	}{{"fsync", (*os.File).Sync}, {"no_fsync", noSync}} {
		b.Run(bc.name, func(b *testing.B) {
			opts := defaultOptions()
			opts.sync = bc.sync
			s := &fileStore{root: b.TempDir(), opts: opts}
			l, lease, err := s.Create(context.Background(), event.SessionMeta{ID: crashID, Kind: "native"})
			if err != nil {
				b.Fatal(err)
			}
			defer lease.Release()
			defer l.Close()
			item := toolIntent(1)
			for b.Loop() {
				if _, err := l.Append(context.Background(), 1, item); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkWatermarkWrite is the whole cost the watermark adds to an fsync.
func BenchmarkWatermarkWrite(b *testing.B) {
	s := &fileStore{root: b.TempDir(), opts: defaultOptions()}
	l, lease, err := s.Create(context.Background(), event.SessionMeta{ID: crashID, Kind: "native"})
	if err != nil {
		b.Fatal(err)
	}
	defer lease.Release()
	defer l.Close()
	for b.Loop() {
		l.(*fileLog).writeWatermark()
	}
}
