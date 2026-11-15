package artifacts

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Finding 6: an answer to a question asked before the invalidation is kept, and
// the artifact stays stale; one asked after it makes it fresh.
func TestAnswerAskedBeforeInvalidationStaysStale(t *testing.T) {
	s := NewProjectStore(t.TempDir())
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return now }
	if _, err := s.Append(ctx, "prj_test", "answer", Version{Topic: "contract", Content: "v1", Provenance: Provenance{Message: "a1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InvalidateTopic(ctx, "prj_test", "contract"); err != nil {
		t.Fatal(err)
	}
	early := Version{Topic: "contract", Content: "composed before", AskedAt: now.Add(-time.Minute), Provenance: Provenance{Message: "a2"}}
	if _, err := s.Append(ctx, "prj_test", "answer", early); err != nil {
		t.Fatal(err)
	}
	a, err := s.Read("prj_test", "answer")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Latest(); ok || len(a.Versions) != 2 {
		t.Fatalf("an answer asked before the invalidation was stored as fresh: %+v", a)
	}
	late := Version{Topic: "contract", Content: "composed after", AskedAt: now.Add(time.Minute), Provenance: Provenance{Message: "a3"}}
	if _, err := s.Append(ctx, "prj_test", "answer", late); err != nil {
		t.Fatal(err)
	}
	if a, _ = s.Read("prj_test", "answer"); !func() bool { v, ok := a.Latest(); return ok && v.Content == "composed after" }() {
		t.Fatalf("an answer asked after the invalidation stayed stale: %+v", a)
	}
}

// Finding 5: a notify goes by the topic's index, so it reads no other artifact,
// and a bad file is skipped and named rather than failing the notify.
func TestInvalidateTopicUsesIndexAndSkipsBadFiles(t *testing.T) {
	home := t.TempDir()
	s := NewProjectStore(home)
	ctx := context.Background()
	for _, k := range []string{"a", "b"} {
		if _, err := s.Append(ctx, "prj_test", k, Version{Topic: "contract", Content: k, Provenance: Provenance{Message: k}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Append(ctx, "prj_test", "other", Version{Topic: "unrelated", Content: "x", Provenance: Provenance{Message: "x"}}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "projects", "prj_test", "artifacts")
	// Unrelated junk is never read through the index.
	if err := os.WriteFile(filepath.Join(dir, id("junk")+".json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	skipped, err := s.InvalidateTopic(ctx, "prj_test", "contract")
	if err != nil || len(skipped) != 0 {
		t.Fatalf("indexed notify: %v %v", skipped, err)
	}
	for _, k := range []string{"a", "b"} {
		if a, _ := s.Read("prj_test", k); !a.Stale {
			t.Fatalf("%s not invalidated", k)
		}
	}
	if a, _ := s.Read("prj_test", "other"); a.Stale {
		t.Fatal("another topic was invalidated")
	}
	// One indexed artifact gone bad: the other is still invalidated.
	if _, err := s.Append(ctx, "prj_test", "a", Version{Topic: "contract", Content: "a2", Provenance: Provenance{Message: "a2"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, "prj_test", "b", Version{Topic: "contract", Content: "b2", Provenance: Provenance{Message: "b2"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id("a")+".json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	skipped, err = s.InvalidateTopic(ctx, "prj_test", "contract")
	if err != nil || len(skipped) != 1 || skipped[0] != id("a")+".json" {
		t.Fatalf("bad file: %v %v", skipped, err)
	}
	if b, _ := s.Read("prj_test", "b"); !b.Stale {
		t.Fatal("a bad file stopped the rest of the notify")
	}
	// A bad index falls back to reading everything, skipping what can't be read.
	if _, err := s.Append(ctx, "prj_test", "b", Version{Topic: "contract", Content: "b3", Provenance: Provenance{Message: "b3"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "topics", id("contract")+".json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	skipped, err = s.InvalidateTopic(ctx, "prj_test", "contract")
	if err != nil || len(skipped) < 2 {
		t.Fatalf("bad index: %v %v", skipped, err)
	}
	if b, _ := s.Read("prj_test", "b"); !b.Stale {
		t.Fatal("a bad index stopped the notify")
	}
}

// Finding 5: delivery records are apart from artifacts, expire, and are bounded.
func TestDeliveriesAreBoundedAndExpire(t *testing.T) {
	home := t.TempDir()
	s := NewProjectStore(home)
	s.deliveryLimit, s.pruneEvery = 3, 1
	ctx := context.Background()
	now := time.Now()
	s.clock = func() time.Time { return now }
	for i := range 5 {
		key := fmt.Sprint("d", i)
		body, err := s.Delivery(ctx, "prj_test", BucketAsked, key, func() ([]byte, error) { return []byte(key), nil })
		if err != nil || string(body) != key {
			t.Fatalf("%s: %q %v", key, body, err)
		}
		// Distinct modification times, oldest first.
		path := filepath.Join(home, "projects", "prj_test", "deliveries", id(BucketAsked), id(key)+".json")
		if err := os.Chtimes(path, now.Add(time.Duration(i)*time.Second), now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(home, "projects", "prj_test", "deliveries", id(BucketAsked), "*.json"))
	if len(files) != 3 {
		t.Fatalf("not bounded: %d records", len(files))
	}
	if _, ok, _ := s.LookupDelivery("prj_test", BucketAsked, "d0"); ok {
		t.Fatal("oldest record kept past the limit")
	}
	if body, ok, _ := s.LookupDelivery("prj_test", BucketAsked, "d4"); !ok || string(body) != "d4" {
		t.Fatal("newest record lost")
	}
	// The same key again is the same record, not a new one.
	if body, _ := s.Delivery(ctx, "prj_test", BucketAsked, "d4", func() ([]byte, error) { return []byte("other"), nil }); string(body) != "d4" {
		t.Fatalf("retry changed the record: %q", body)
	}
	if artifacts, _ := filepath.Glob(filepath.Join(home, "projects", "prj_test", "artifacts", "*.json")); len(artifacts) != 0 {
		t.Fatalf("delivery records among artifacts: %v", artifacts)
	}
	now = now.Add(DeliveryTTL + time.Hour)
	if _, ok, _ := s.LookupDelivery("prj_test", BucketAsked, "d4"); ok {
		t.Fatal("expired record served")
	}
	if _, err := s.Delivery(ctx, "prj_test", BucketAsked, "fresh", func() ([]byte, error) { return []byte("x"), nil }); err != nil {
		t.Fatal(err)
	}
	if files, _ = filepath.Glob(filepath.Join(home, "projects", "prj_test", "deliveries", id(BucketAsked), "*.json")); len(files) != 1 {
		t.Fatalf("expired records kept: %d", len(files))
	}
}

// Finding 6: a notify before the topic has any artifact still counts against an
// answer to a question asked before it.
func TestNotifyBeforeFirstAnswerCounts(t *testing.T) {
	home := t.TempDir()
	s := NewProjectStore(home)
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return now }
	for i := range 3 {
		if _, err := s.InvalidateTopic(ctx, "prj_test", fmt.Sprint("unused-", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InvalidateTopic(ctx, "prj_test", "contract"); err != nil {
		t.Fatal(err)
	}
	// A notify on a topic with nothing saved makes no index: its time is kept with
	// the bounded delivery records.
	if files, _ := filepath.Glob(filepath.Join(home, "projects", "prj_test", "artifacts", "topics", "*.json")); len(files) != 0 {
		t.Fatalf("notifies made indexes: %v", files)
	}
	if locks, _ := filepath.Glob(filepath.Join(home, "projects", "prj_test", "artifacts", "topics", "*.lock")); len(locks) > 1 {
		t.Fatalf("notifies made a lock per topic: %v", locks)
	}
	if _, err := s.Append(ctx, "prj_test", "answer", Version{Topic: "contract", Content: "v1", AskedAt: now.Add(-time.Second), Provenance: Provenance{Message: "a1"}}); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Read("prj_test", "answer"); !a.Stale {
		t.Fatalf("stored as fresh: %+v", a)
	}
}

// Second review, finding 1: a flood of notifies on topics with nothing saved fills
// only the bucket of invalidation markers. It can't push out a served answer's
// receipt, and a marker it pushes out still counts, through the bucket's floor.
func TestNotifyFloodEvictsNoReceiptAndNoInvalidation(t *testing.T) {
	s := NewProjectStore(t.TempDir())
	s.deliveryLimit, s.pruneEvery = 8, 1
	ctx := context.Background()
	receipt := BucketServed(ForPeer("key-a"))
	if _, err := s.Delivery(ctx, "prj_test", receipt, "served-ask", func() ([]byte, error) { return []byte("answer"), nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InvalidateTopic(ctx, "prj_test", "contract"); err != nil {
		t.Fatal(err)
	}
	asked := time.Now().Add(-time.Hour) // the question came before that notify
	for i := range 3 * s.deliveryLimit {
		if _, err := s.InvalidateTopic(ctx, "prj_test", fmt.Sprint("junk-", i)); err != nil {
			t.Fatal(err)
		}
	}
	if body, ok, _ := s.LookupDelivery("prj_test", receipt, "served-ask"); !ok || string(body) != "answer" {
		t.Fatal("notifies pushed out a served answer's receipt")
	}
	if _, ok, _ := s.LookupDelivery("prj_test", bucketInvalidated, invalidatedKey("contract")); ok {
		t.Fatal("the flood didn't push the marker out, so this tests nothing")
	}
	if _, err := s.Append(ctx, "prj_test", "answer", Version{Topic: "contract", Content: "old", AskedAt: asked, Provenance: Provenance{Message: "a1"}}); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Read("prj_test", "answer"); !a.Stale {
		t.Fatal("a pushed-out marker let an answer asked before the notify be fresh")
	}
}
