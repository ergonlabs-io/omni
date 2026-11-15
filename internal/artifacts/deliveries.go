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
// with no artifact yet was invalidated. They have no
// topic, so no notify reads them, and they are bounded: each expires after
// DeliveryTTL, and a project keeps at most DeliveryLimit, dropping the oldest.
const (
	DeliveryLimit = 4096
	DeliveryTTL   = 7 * 24 * time.Hour
)

type delivery struct {
	Schema int       `json:"schema"`
	Key    string    `json:"key"`
	At     time.Time `json:"at"`
	Body   string    `json:"body"`
}

func (s *ProjectStore) deliveries(project string) (string, error) {
	dir, err := s.dir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(dir), "deliveries"), nil
}

// LookupDelivery returns the record for key, if there is a current one. A record
// that can't be read, or has expired, is not there.
func (s *ProjectStore) LookupDelivery(project, key string) ([]byte, bool, error) {
	dir, err := s.deliveries(project)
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

// Delivery returns key's current record, or makes, keeps and returns one. Making
// one first drops expired records, and the oldest past the limit. A record that
// can't be read is replaced.
func (s *ProjectStore) Delivery(ctx context.Context, project, key string, build func() ([]byte, error)) ([]byte, error) {
	return s.delivery(ctx, project, key, false, build)
}

// setDelivery replaces key's record with body.
func (s *ProjectStore) setDelivery(ctx context.Context, project, key string, body []byte) error {
	_, err := s.delivery(ctx, project, key, true, func() ([]byte, error) { return body, nil })
	return err
}

func (s *ProjectStore) delivery(ctx context.Context, project, key string, replace bool, build func() ([]byte, error)) ([]byte, error) {
	if key == "" {
		return nil, errors.New("delivery key is empty")
	}
	dir, err := s.deliveries(project)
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
		if err := s.pruneDeliveries(dir, path); err != nil {
			return err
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

// pruneDeliveries goes by each file's modification time, so a file that can't be
// read is aged out like any other. keep is about to be written.
func (s *ProjectStore) pruneDeliveries(dir, keep string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type file struct {
		path string
		at   time.Time
	}
	var live []file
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
		if path == keep || now.Sub(info.ModTime()) > s.deliveryTTL {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		live = append(live, file{path, info.ModTime()})
	}
	if over := len(live) - (s.deliveryLimit - 1); over > 0 {
		slices.SortFunc(live, func(a, b file) int { return a.at.Compare(b.at) })
		for _, f := range live[:over] {
			if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
