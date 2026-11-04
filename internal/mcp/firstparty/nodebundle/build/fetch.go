package build

import (
	"context"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// maxDocument bounds a JSON document from a registry or index.
const maxDocument = 256 << 20

// fetcher downloads what a build needs. A file is kept under the hash it must have,
// and checked again each time it is used, so a cache can't hand back anything else.
type fetcher struct {
	client *http.Client
	cache  string
}

func (f fetcher) get(ctx context.Context, url string) ([]byte, error) {
	resp, err := f.fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, maxDocument))
}

func (f fetcher) fetch(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return resp, nil
}

// file returns a local copy of url that hashes to want, in hex.
func (f fetcher) file(ctx context.Context, url string, newHash func() hash.Hash, want string) (string, error) {
	if err := os.MkdirAll(f.cache, 0o755); err != nil {
		return "", err
	}
	kept := filepath.Join(f.cache, want)
	if in, err := os.Open(kept); err == nil {
		h := newHash()
		_, err := io.Copy(h, in)
		in.Close()
		if err == nil && hex.EncodeToString(h.Sum(nil)) == want {
			return kept, nil
		}
		os.Remove(kept)
	}
	resp, err := f.fetch(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	tmp, err := os.CreateTemp(f.cache, ".download-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := newHash()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		tmp.Close()
		return "", fmt.Errorf("%s: %w", url, err)
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return "", fmt.Errorf("%s isn't what was pinned: it hashes to %s, not %s", url, got, want)
	}
	return kept, os.Rename(tmp.Name(), kept)
}
