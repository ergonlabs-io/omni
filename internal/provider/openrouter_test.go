package provider

import (
	"context"
	"io"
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
