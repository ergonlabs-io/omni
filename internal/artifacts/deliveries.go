package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Delivery records are the daemon's own bookkeeping, apart from artifacts: what
// answer a served ask got, so a retry gets the same bytes; which topic an ask to
// another device named, so its answer can be checked against it; and when a topic
// with no artifact yet was invalidated. They have no topic, so no notify reads
// them. Each kind, and each audience of served answers, is a bucket of its own,
// bounded on its own: each record expires after DeliveryTTL, and a bucket keeps at
// most DeliveryLimit, dropping the oldest. So records of one kind, or for one
// peer, never push out another's. A bucket also keeps the latest time of any
// record it dropped (Floor), for a record whose absence must not read as "never".
const (
	DeliveryLimit = 4096
	DeliveryTTL   = 7 * 24 * time.Hour
	// pruneEvery spreads the cost of pruning: a bucket is read whole once every
	// so many writes, so it holds at most DeliveryLimit+pruneEvery records.
	pruneEvery = 64
)

// Delivery buckets.
const (
	// BucketAsked is asks with a topic sent to another device.
	BucketAsked = "asked"
	// BucketJoined is channel subscribes sent to another device, so a notify
	// from there keeps its channel only if this session joined it.
	BucketJoined = "joined"
	// bucketInvalidated is invalidations of topics with no index.
	bucketInvalidated = "invalidated"
)

// BucketServed is the receipts of answers served to one audience (see
// Provenance.For).
func BucketServed(audience string) string { return "served:" + audience }

type delivery struct {
	Schema int       `json:"schema"`
	Key    string    `json:"key"`
	At     time.Time `json:"at"`
	Body   string    `json:"body"`
}

func (s *ProjectStore) deliveries(project, bucket string) (string, error) {
	if bucket == "" {
		return "", errors.New("delivery bucket is empty")
	}
	dir, err := s.dir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(dir), "deliveries", id(bucket)), nil
}

// LookupDelivery returns the record for key in bucket, if there is a current one.
// A record that can't be read, or has expired, is not there.
func (s *ProjectStore) LookupDelivery(project, bucket, key string) ([]byte, bool, error) {
	dir, err := s.deliveries(project, bucket)
	if err != nil {
		return nil, false, err
	}
	body, ok := s.readDelivery(filepath.Join(dir, id(key)+".json"), key)
	return body, ok, nil
}

func (s *ProjectStore) readDelivery(path, key string) ([]byte, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var d delivery
	if json.Unmarshal(data, &d) != nil || d.Schema != 1 || d.Key != key || s.clock().Sub(d.At) > s.deliveryTTL {
		return nil, false
	}
	return []byte(d.Body), true
}

// Delivery returns key's current record in bucket, or makes, keeps and returns
// one. Making one first drops the bucket's expired records, and its oldest past
// the limit. A record that can't be read is replaced.
func (s *ProjectStore) Delivery(ctx context.Context, project, bucket, key string, build func() ([]byte, error)) ([]byte, error) {
	return s.delivery(ctx, project, bucket, key, false, build)
}

// setDelivery replaces key's record in bucket with body.
// NoteDelivery writes body as key's record in bucket, replacing any, so its
// lifetime starts again.
func (s *ProjectStore) NoteDelivery(ctx context.Context, project, bucket, key string, body []byte) error {
	return s.setDelivery(ctx, project, bucket, key, body)
}

func (s *ProjectStore) setDelivery(ctx context.Context, project, bucket, key string, body []byte) error {
	_, err := s.delivery(ctx, project, bucket, key, true, func() ([]byte, error) { return body, nil })
	return err
}

// floor is the latest time a record left bucket, by its modification time: zero
// if none has.
func (s *ProjectStore) floor(project, bucket string) time.Time {
	dir, err := s.deliveries(project, bucket)
	if err != nil {
		return time.Time{}
	}
	var at time.Time
	if data, err := os.ReadFile(filepath.Join(dir, "floor")); err == nil {
		_ = json.Unmarshal(data, &at)
	}
	return at
}

func (s *ProjectStore) delivery(ctx context.Context, project, bucket, key string, replace bool, build func() ([]byte, error)) ([]byte, error) {
	if key == "" {
		return nil, errors.New("delivery key is empty")
	}
	dir, err := s.deliveries(project, bucket)
	if err != nil {
		return nil, err
	}
	var out []byte
	err = withLock(ctx, dir, ".lock", func() error {
		path := filepath.Join(dir, id(key)+".json")
		if body, ok := s.readDelivery(path, key); ok && !replace {
			out = body
			return nil
		}
		body, err := build()
		if err != nil {
			return err
		}
		if s.duePrune(dir) {
			if err := s.pruneDeliveries(dir, path); err != nil {
				return err
			}
		}
		data, err := json.Marshal(delivery{Schema: 1, Key: key, At: s.clock().UTC(), Body: string(body)})
		if err != nil {
			return err
		}
		out = body
		return writeAtomic(dir, path, data, nil)
	})
	return out, err
}

func (s *ProjectStore) duePrune(dir string) bool {
	s.pruneMu.Lock()
	defer s.pruneMu.Unlock()
	n := s.writes[dir]
	s.writes[dir] = n + 1
	return n%max(1, s.pruneEvery) == 0
}

// pruneDeliveries goes by each file's modification time, so a file that can't be
// read is aged out like any other. keep is about to be written. The latest time
// of anything dropped (other than keep) raises the bucket's floor first.
func (s *ProjectStore) pruneDeliveries(dir, keep string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type file struct {
		path string
		at   time.Time
	}
	var live, drop []file
	now := s.clock()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		f := file{path, info.ModTime()}
		switch {
		case path == keep:
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		case now.Sub(f.at) > s.deliveryTTL:
			drop = append(drop, f)
		default:
			live = append(live, f)
		}
	}
	if over := len(live) - (s.deliveryLimit - 1); over > 0 {
		slices.SortFunc(live, func(a, b file) int { return a.at.Compare(b.at) })
		drop = append(drop, live[:over]...)
	}
	if len(drop) == 0 {
		return nil
	}
	floor := time.Time{}
	if data, err := os.ReadFile(filepath.Join(dir, "floor")); err == nil {
		_ = json.Unmarshal(data, &floor)
	}
	raised := floor
	for _, f := range drop {
		if f.at.After(raised) {
			raised = f.at
		}
	}
	if raised.After(floor) {
		data, err := json.Marshal(raised.UTC())
		if err != nil {
			return err
		}
		if err := writeAtomic(dir, filepath.Join(dir, "floor"), data, nil); err != nil {
			return err
		}
	}
	for _, f := range drop {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
