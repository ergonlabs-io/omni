package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestOfficeDiffReceivesSnapshotsAndTurnBudgets(t *testing.T) {
	f := newFixture(t)
	f.write("report.docx", "old\x00")
	f.write("gone.pptx", "gone\x00")
	f.write("link.xlsx", "target")
	var limits []int
	f.store = f.open(Options{DocumentDiff: func(ctx context.Context, path string, a, b []byte, limit int) (string, int, int, int, error) {
		limits = append(limits, limit)
		switch path {
		case "report.docx":
			if string(a) != "old\x00" || string(b) != "new\x00" {
				t.Errorf("wrong snapshots: %q %q", a, b)
			}
		case "gone.pptx":
			if b != nil {
				t.Errorf("deleted file has after %q", b)
			}
		case "new.xlsx":
			if a != nil {
				t.Errorf("new file has before %q", a)
			}
		case "link.xlsx":
			t.Error("link was parsed")
		}
		return strings.Repeat("x", min(limit, 600)) + "", 1, 1, 23, nil
	}})
	turn := f.turn()
	f.call(func() {
		f.write("report.docx", "new\x00")
		f.write("new.xlsx", "new\x00")
		os.Remove(f.path("gone.pptx"))
		os.Remove(f.path("link.xlsx"))
		os.Symlink("report.docx", f.path("link.xlsx"))
	})
	f.write("report.docx", "later edit")
	changes, err := f.store.TurnDiff(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(limits) != 3 {
		t.Fatalf("%d worker calls", len(limits))
	}
	for i, l := range limits {
		if l != maxPatchBytes {
			t.Errorf("budget %d=%d", i, l)
		}
	}
	for _, c := range changes {
		if c.Path != "link.xlsx" && (c.Change == event.ChangeBinary || c.Omitted != 23 || len(c.Patch) != 600) {
			t.Errorf("Office change: %+v", c)
		}
	}
}

func TestOfficeDiffFailureKeepsOtherFilesAndBounds(t *testing.T) {
	f := newFixture(t)
	f.store = f.open(Options{DocumentDiff: func(ctx context.Context, path string, a, b []byte, limit int) (string, int, int, int, error) {
		if path == "bad.docx" {
			return "", 0, 0, 0, errors.New("untrusted engine output must not escape")
		}
		return strings.Repeat("p", min(limit, maxPatchBytes)), 10, 5, 31, nil
	}})
	turn := f.turn()
	f.call(func() {
		f.write("bad.docx", "\x00")
		f.write("ordinary.txt", "text\n")
		for i := 0; i < 6; i++ {
			f.write(fmt.Sprintf("book%d.xlsx", i), "\x00")
		}
	})
	changes, err := f.store.TurnDiff(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	sum := 0
	for _, c := range changes {
		sum += len(c.Patch)
		if c.Path == "bad.docx" && (!strings.Contains(c.Patch, "unavailable") || strings.Contains(c.Patch, "untrusted")) {
			t.Errorf("failure: %+v", c)
		}
		if strings.HasPrefix(c.Path, "book") && c.Omitted != 31 {
			t.Errorf("omitted count lost: %+v", c)
		}
	}
	if sum > maxDiffBytes {
		t.Errorf("%d bytes", sum)
	}
}
