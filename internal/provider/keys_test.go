package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/keyhelper"
)

// fakeKeys hands out keys in turn and remembers which were refused.
type fakeKeys struct {
	mu      sync.Mutex
	keys    []string
	err     error
	wait    time.Duration
	refused []string
}

func (f *fakeKeys) Key(ctx context.Context) (string, error) {
	select {
	case <-time.After(f.wait):
	case <-ctx.Done():
		return "", ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	key := f.keys[0]
	if len(f.keys) > 1 {
		f.keys = f.keys[1:]
	}
	return key, nil
}

func (f *fakeKeys) Reject(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused = append(f.refused, key)
}

func keyIn(h http.Header) string {
	if k := h.Get("x-api-key"); k != "" {
		return k
	}
	return strings.TrimPrefix(h.Get("Authorization"), "Bearer ")
}

func keyedProvider(t *testing.T, f family, url string, keys KeySource) Provider {
	t.Helper()
	p, err := f.make(Options{BaseURL: url, Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEachRequestAsksForItsKey(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, keyIn(r.Header))
				mu.Unlock()
				serveSSE(fixture(t, f.fixture))(w, r)
			})
			p := keyedProvider(t, f, u.URL, &fakeKeys{keys: []string{"key-one", "key-two"}})
			for range 2 {
				s, err := p.Stream(context.Background(), Request{Body: []byte(f.body)})
				if err != nil {
					t.Fatal(err)
				}
				s.Close()
			}
			if len(seen) != 2 || seen[0] != "key-one" || seen[1] != "key-two" {
				t.Fatalf("%q", seen)
			}
		})
	}
}

func TestAKeysHeaderCantBeSetFromConfig(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			var got http.Header
			u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Clone()
				serveSSE(fixture(t, f.fixture))(w, r)
			})
			p, err := f.make(Options{BaseURL: u.URL, Keys: &fakeKeys{keys: []string{"the-key"}},
				Headers: map[string]string{"Authorization": "Bearer other", "X-Api-Key": "other"}})
			if err != nil {
				t.Fatal(err)
			}
			s, err := p.Stream(context.Background(), Request{Body: []byte(f.body)})
			if err != nil {
				t.Fatal(err)
			}
			s.Close()
			if keyIn(got) != "the-key" {
				t.Fatalf("%v", got)
			}
		})
	}
}

// A 401 gets the key dropped and the call sent again by the loop, which logs each try.
// The server's message can quote the key, and that one is the key to take out of it.
func TestARefusedKeyIsReportedAndRedacted(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"error":{"type":"authentication_error","code":"invalid_api_key","message":"bad key `+keyIn(r.Header)+`"}}`)
			})
			keys := &fakeKeys{keys: []string{"short-lived-one"}}
			_, err := keyedProvider(t, f, u.URL, keys).Stream(context.Background(), Request{Body: []byte(f.body)})
			var e *Error
			if !errors.As(err, &e) || e.Kind != KindAuth || !e.NewKey || !e.Retryable() {
				t.Fatalf("%#v", err)
			}
			if strings.Contains(err.Error(), "short-lived-one") {
				t.Fatalf("the key is in the error: %v", err)
			}
			if len(keys.refused) != 1 || keys.refused[0] != "short-lived-one" {
				t.Fatalf("%q", keys.refused)
			}
		})
	}
}

func TestOnlyA401AsksForANewKey(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	keys := &fakeKeys{keys: []string{"k"}}
	_, err := keyedProvider(t, families[0], u.URL, keys).Stream(context.Background(), Request{Body: []byte(families[0].body)})
	var e *Error
	if !errors.As(err, &e) || e.NewKey || e.Retryable() || len(keys.refused) != 0 {
		t.Fatalf("%#v %q", err, keys.refused)
	}
}

// With a fixed key a 401 stays what it always was.
func TestAFixedKeyIsntRetriedOnA401(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	_, err := newProvider(t, families[0], u.URL).Stream(context.Background(), Request{Body: []byte(families[0].body)})
	var e *Error
	if !errors.As(err, &e) || e.Retryable() {
		t.Fatalf("%#v", err)
	}
}

func TestNoKeyMeansNoRequest(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("a request went out with no key")
	})
	keys := &fakeKeys{err: errors.New("backend b: api_key_helper failed: exit status 1")}
	_, err := keyedProvider(t, families[0], u.URL, keys).Stream(context.Background(), Request{Body: []byte(families[0].body)})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindAuth || e.Retryable() || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("%#v", err)
	}
}

func TestGivingUpOnAKeyIsACancel(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("a request went out with no key")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	keys := &fakeKeys{keys: []string{"k"}, wait: time.Hour}
	_, err := keyedProvider(t, families[0], u.URL, keys).Stream(ctx, Request{Body: []byte(families[0].body)})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindCanceled {
		t.Fatalf("%#v", err)
	}
}

// A slow helper isn't a silent model. The idle limit is short and the wait isn't.
func TestWaitingForAKeyIsntIdling(t *testing.T) {
	f := families[0]
	u := newUpstream(t, serveSSE(fixture(t, f.fixture)))
	keys := &fakeKeys{keys: []string{"k"}, wait: 200 * time.Millisecond}
	p, err := NewAnthropic(Options{BaseURL: u.URL, Keys: keys, IdleTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.Stream(context.Background(), Request{Body: []byte(f.body)})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestABackendsIdleTimeoutReachesTheStream(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) { <-release })
	eff := effective(t, "")
	p, err := NewBackend(eff, config.Backend{
		Name: "local", BaseURL: u.URL, APIStyle: FamilyAnthropic,
		StreamIdleTimeout: config.Value[time.Duration]{V: 30 * time.Millisecond, Source: "test"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Stream(context.Background(), Request{Body: []byte(anthropicBody)})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindIdleTimeout {
		t.Fatalf("%#v", err)
	}
}

// Building one runs nothing: this is what daemon.status does to every backend.
func TestABackendWithAHelperIsBuiltWithoutRunningIt(t *testing.T) {
	set := keyhelper.New(keyhelper.Options{})
	defer set.Close()
	b := config.Backend{Name: "gw", BaseURL: "https://gateway.example.com", APIStyle: FamilyOpenAI,
		APIKeyHelper: config.Value[[]string]{V: []string{"/nonexistent/helper"}, Source: "test"}}
	if _, err := NewBackend(effective(t, ""), b, set); err != nil {
		t.Fatal(err)
	}
	if _, err := NewBackend(effective(t, ""), b, nil); err == nil || !strings.Contains(err.Error(), "only the daemon") {
		t.Fatalf("%v", err)
	}
}
