package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBreakpointModels(t *testing.T) {
	for model, want := range map[string]bool{
		"o3": false, "gpt-5": false, "gpt-5.4-nano": false, "openai/gpt-5-nano": false, "openai/o3": false,
		"gpt-6": true, "gpt-6-luna": true, "gpt-6.1-sol": true, "openai/gpt-6-luna": true, "OpenAI/GPT-6.1-sol": true,
		"gpt-60-x": true, "gpt-6x": false,
	} {
		if got := TakesCacheBreakpoint(model); got != want {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}

// A refusal says which model refused which parameter.
func TestRefusalNamesModelAndParameter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"code":"invalid_request_error","message":"prompt_cache_breakpoint is not supported on this model"}}`))
	}))
	defer srv.Close()
	p := newProvider(t, families[1], srv.URL)
	_, err := p.Stream(context.Background(), Request{Model: "gpt-6.1-sol", Body: []byte(openaiBody)})
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{`"gpt-6.1-sol"`, `"prompt_cache_breakpoint"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%v lacks %s", err, want)
		}
	}
}
