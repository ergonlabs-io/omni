package provider

import (
	"context"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOpenRouterListsItsOwnNamesForModelsThatUseTools(t *testing.T) {
	t.Parallel()
	const list = `{"data":[
		{"id":"a/tools","supported_parameters":["max_tokens","tools"]},
		{"id":"a/pictures","supported_parameters":["max_tokens"]},
		{"id":"a/unsaid"}]}`
	for base, want := range map[string]struct {
		version string
		models  []string
	}{
		"https://openrouter.ai/api": {"", []string{"a/tools", "a/unsaid"}},
		"https://gw.example.com":    {anthropicVersion, []string{"a/tools", "a/pictures", "a/unsaid"}},
	} {
		var version string
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			version = r.Header.Get("anthropic-version")
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(list))}, nil
		})}
		p, err := NewAnthropic(Options{BaseURL: base, APIKey: probeKey, HTTPClient: client})
		if err != nil {
			t.Fatal(err)
		}
		got := List(context.Background(), p)
		if version != want.version || !slices.Equal(got.Models, want.models) {
			t.Errorf("%s: sent version %q and kept %q", base, version, got.Models)
		}
	}
}

// OpenRouter's list says what one token costs, and nobody else's list is read for that.
func TestOpenRouterPricesAreKeptPerMillionTokens(t *testing.T) {
	t.Parallel()
	const list = `{"data":[
		{"id":"a/cheap","pricing":{"prompt":"0.00000005","completion":"0.00000048"}},
		{"id":"a/free","pricing":{"prompt":"0","completion":"0"}},
		{"id":"a/varies","pricing":{"prompt":"-1","completion":"-1"}},
		{"id":"a/unpriced"}]}`
	for base, want := range map[string]map[string]ModelPrice{
		"https://openrouter.ai/api": {"a/cheap": {Input: 0.05, Output: 0.48}, "a/free": {}},
		"https://gw.example.com":    nil,
	} {
		client := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(list))}, nil
		})}
		p, err := NewAnthropic(Options{BaseURL: base, APIKey: probeKey, HTTPClient: client})
		if err != nil {
			t.Fatal(err)
		}
		got := List(context.Background(), p).Prices
		near := func(a, b ModelPrice) bool {
			return math.Abs(a.Input-b.Input) < 1e-9 && math.Abs(a.Output-b.Output) < 1e-9
		}
		if !maps.EqualFunc(got, want, near) {
			t.Errorf("%s: %v", base, got)
		}
	}
}
