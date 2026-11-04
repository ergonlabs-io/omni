package sessionlog

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

func newBlobs(t *testing.T) (*Blobs, *fileStore) {
	t.Helper()
	s, _ := newStore(t)
	b := NewBlobs(filepath.Join(t.TempDir(), "blobs"), s.root)
	b.sync = func(*os.File) error { return nil }
	return b, s
}

func putBlob(t *testing.T, b *Blobs, id event.SessionID, body string) event.BlobRef {
	t.Helper()
	ref, err := b.Put(id, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func read(b *Blobs, id event.SessionID, ref event.BlobRef) (string, error) {
	r, err := b.Get(id, ref)
	if err != nil {
		return "", err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	return string(data), err
}

func blobCount(t *testing.T, b *Blobs) int {
	t.Helper()
	n := 0
	filepath.WalkDir(filepath.Join(b.dir, "sha256"), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// A session reads only the blobs it put, and can't tell another's from nothing.
func TestBlobReadsKeepToTheSession(t *testing.T) {
	b, s := newBlobs(t)
	create(t, s, "ses_a")
	create(t, s, "ses_b")
	ref := putBlob(t, b, "ses_a", "a screenshot")
	if !strings.HasPrefix(string(ref), "sha256:") {
		t.Fatalf("ref %q", ref)
	}
	if got, err := read(b, "ses_a", ref); err != nil || got != "a screenshot" {
		t.Errorf("own blob: %q, %v", got, err)
	}
	_, theirs := read(b, "ses_b", ref)
	_, nothing := read(b, "ses_b", event.BlobRef("sha256:"+strings.Repeat("0", 64)))
	if !errors.Is(theirs, ErrNoBlob) || !errors.Is(nothing, ErrNoBlob) || theirs.Error() == "" {
		t.Errorf("another session's blob: %v; none at all: %v", theirs, nothing)
	}
	for _, bad := range []event.BlobRef{"", "sha256:../../x", "requests/main.delta#1", event.BlobRef("sha256:" + strings.Repeat("A", 64))} {
		if _, err := b.Get("ses_a", bad); !errors.Is(err, ErrNoBlob) {
			t.Errorf("Get(%q): %v", bad, err)
		}
	}
	if _, err := b.Put("ses_none", strings.NewReader("x")); !errors.Is(err, ErrNotFound) {
		t.Errorf("put for no session: %v", err)
	}
	if _, err := b.Put("../ses_a", strings.NewReader("x")); !errors.Is(err, ErrInvalidID) {
		t.Errorf("put for a path: %v", err)
	}

	// The same content from the other session is one blob, read by both.
	if again := putBlob(t, b, "ses_b", "a screenshot"); again != ref {
		t.Errorf("same content, refs %s and %s", ref, again)
	}
	if got, err := read(b, "ses_b", ref); err != nil || got != "a screenshot" {
		t.Errorf("after its own put: %q, %v", got, err)
	}
	if n := blobCount(t, b); n != 1 {
		t.Errorf("%d blobs", n)
	}
}

func TestBlobChangedOnDiskReadsAsCorrupt(t *testing.T) {
	b, s := newBlobs(t)
	create(t, s, "ses_a")
	ref := putBlob(t, b, "ses_a", "original")
	digest, _ := parseBlobRef(ref)
	if err := os.WriteFile(b.path(digest), []byte("changed!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(b, "ses_a", ref); !errors.Is(err, ErrCorrupt) {
		t.Errorf("got %v", err)
	}
}

// A blob goes only once no session refers to it, whether the session dropped it or
// was deleted, and a session still being made keeps its blobs.
func TestBlobDeletedOnlyWhenNoSessionRefersToIt(t *testing.T) {
	b, s := newBlobs(t)
	create(t, s, "ses_a")
	secretLog(t, s, "ses_b", 1) // made and let go, so it can be deleted
	shared := putBlob(t, b, "ses_a", "shared")
	putBlob(t, b, "ses_b", "shared")
	onlyA := putBlob(t, b, "ses_a", "only a")
	onlyB := putBlob(t, b, "ses_b", "only b")

	// A half-made session: a directory with refs and no meta.
	half := filepath.Join(s.root, "ses_half")
	if err := os.MkdirAll(half, 0o700); err != nil {
		t.Fatal(err)
	}
	halfRef := putBlob(t, b, "ses_half", "half made")

	gc, err := b.Collect(ctx, 0)
	if err != nil || gc.Removed != 0 || gc.Kept != 4 {
		t.Fatalf("nothing unreferenced: %+v, %v", gc, err)
	}

	if err := b.Drop("ses_a", shared); err != nil {
		t.Fatal(err)
	}
	if err := b.Drop("ses_a", onlyA); err != nil {
		t.Fatal(err)
	}
	if _, err := read(b, "ses_a", shared); !errors.Is(err, ErrNoBlob) {
		t.Errorf("a dropped ref still reads: %v", err)
	}
	gc, err = b.Collect(ctx, 0)
	if err != nil || gc.Removed != 1 || gc.Bytes != int64(len("only a")) {
		t.Fatalf("after drops: %+v, %v", gc, err)
	}
	if got, err := read(b, "ses_b", shared); err != nil || got != "shared" {
		t.Errorf("ses_b lost its blob: %q, %v", got, err)
	}

	// Deleting ses_b takes its refs with it.
	_ = onlyB
	h := hold(t, s, "ses_b")
	if err := h.Delete(); err != nil {
		t.Fatal(err)
	}
	gc, err = b.Collect(ctx, 0)
	if err != nil || gc.Removed != 2 || gc.Kept != 1 {
		t.Fatalf("after delete: %+v, %v", gc, err)
	}
	if got, err := read(b, "ses_half", halfRef); err != nil || got != "half made" {
		t.Errorf("the half-made session lost its blob: %q, %v", got, err)
	}
}

func TestBlobCollectWaitsOutGrace(t *testing.T) {
	b, s := newBlobs(t)
	create(t, s, "ses_a")
	ref := putBlob(t, b, "ses_a", "young")
	if err := b.Drop("ses_a", ref); err != nil {
		t.Fatal(err)
	}
	if gc, err := b.Collect(ctx, time.Hour); err != nil || gc.Removed != 0 {
		t.Fatalf("young blob: %+v, %v", gc, err)
	}
	b.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if gc, err := b.Collect(ctx, time.Hour); err != nil || gc.Removed != 1 {
		t.Fatalf("old blob: %+v, %v", gc, err)
	}
}

// A refs file that won't read stops a collect before it deletes anything.
func TestBlobCollectStopsAtRefsItCantRead(t *testing.T) {
	b, s := newBlobs(t)
	create(t, s, "ses_a")
	create(t, s, "ses_b")
	ref := putBlob(t, b, "ses_a", "a")
	putBlob(t, b, "ses_b", "b")
	if err := b.Drop("ses_a", ref); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.root, "ses_b", blobRefsFile), []byte("not a ref\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Collect(ctx, 0); !errors.Is(err, ErrCorrupt) {
		t.Errorf("got %v", err)
	}
	if n := blobCount(t, b); n != 2 {
		t.Errorf("%d blobs left", n)
	}
}

// Killed part way, a Put leaves a ref with no blob, or a blob with no ref. Neither is
// read as anything, and a collect clears up after both.
func TestBlobCrashes(t *testing.T) {
	b, s := newBlobs(t)
	create(t, s, "ses_a")
	crashing(t, "blobs.ref", 1)
	func() {
		defer func() { recover() }()
		b.Put("ses_a", strings.NewReader("lost"))
	}()
	SetCrashHook(nil)
	refs, err := b.Refs("ses_a")
	if err != nil || len(refs) != 1 {
		t.Fatalf("refs %v, %v", refs, err)
	}
	if _, err := read(b, "ses_a", refs[0]); !errors.Is(err, ErrNoBlob) {
		t.Errorf("a ref whose blob never landed: %v", err)
	}
	// Put again, and it's there.
	if got := putBlob(t, b, "ses_a", "lost"); got != refs[0] {
		t.Errorf("ref %s, then %s", refs[0], got)
	}
	if got, err := read(b, "ses_a", refs[0]); err != nil || got != "lost" {
		t.Errorf("%q, %v", got, err)
	}

	// A collect killed after its first delete leaves a store that reads, and the
	// next one finishes.
	for _, body := range []string{"x", "y", "z"} {
		b.Drop("ses_a", putBlob(t, b, "ses_a", body))
	}
	crashing(t, "blobs.removed", 1)
	func() {
		defer func() { recover() }()
		b.Collect(ctx, 0)
	}()
	SetCrashHook(nil)
	if got, err := read(b, "ses_a", refs[0]); err != nil || got != "lost" {
		t.Errorf("a live blob after a crashed collect: %q, %v", got, err)
	}
	if gc, err := b.Collect(ctx, 0); err != nil || gc.Removed != 2 || gc.Kept != 1 {
		t.Errorf("the second collect: %+v, %v", gc, err)
	}
}

// Puts and drops at once on one session lose no ref.
func TestBlobRefsSurviveConcurrentPutsAndDrops(t *testing.T) {
	b, s := newBlobs(t)
	create(t, s, "ses_a")
	drop := putBlob(t, b, "ses_a", "to drop")
	done := make(chan event.BlobRef, 20)
	for i := range 20 {
		go func() {
			ref, err := b.Put("ses_a", strings.NewReader(strings.Repeat("x", i+1)))
			if err != nil {
				t.Error(err)
			}
			done <- ref
		}()
	}
	for range 20 {
		if err := b.Drop("ses_a", drop); err != nil {
			t.Fatal(err)
		}
	}
	for range 20 {
		ref := <-done
		if _, err := read(b, "ses_a", ref); err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
}

// A ref line can carry more after a space, for a later build, and still reads.
func TestBlobRefLinesCanGrow(t *testing.T) {
	b, s := newBlobs(t)
	create(t, s, "ses_a")
	ref := putBlob(t, b, "ses_a", "a capture")
	path := filepath.Join(s.root, "ses_a", blobRefsFile)
	if err := os.WriteFile(path, []byte(string(ref)+" capture 1730000000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := read(b, "ses_a", ref); err != nil || got != "a capture" {
		t.Errorf("%q, %v", got, err)
	}
	if gc, err := b.Collect(ctx, 0); err != nil || gc.Removed != 0 {
		t.Errorf("%+v, %v", gc, err)
	}
}
